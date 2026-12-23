package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/jobs"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/providerapi"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/store"
)

// maxResponseBody bounds what we read from the provider.
const maxResponseBody = 64 << 10

// maxLastError bounds messages.last_error.
const maxLastError = 500

// limiterRetryDelay is how long a job waits when the rate limiter cannot be
// reached (Valkey down). Workers fail closed: they do not send, and the wait
// uses no attempt, so an outage never burns a message's attempts. The
// deadline still bounds it.
const limiterRetryDelay = 2 * time.Second

// bookkeepingTimeout bounds the database writes that follow a send attempt.
// They run on a context detached from the job's, so a job timeout that cut
// the request short does not also stop us recording what happened.
const bookkeepingTimeout = 5 * time.Second

// Drop reasons (messages.drop_reason). The worker re-reads the user before
// every send (§6.5, D7).
const (
	DropConsentRevoked = "consent_revoked"
	DropAddressInvalid = "address_invalid"
)

// notFinal guards every message update (D3); a trigger enforces it too.
const notFinal = `status NOT IN ('sent', 'failed', 'dropped')`

type sendWorker struct {
	river.WorkerDefaults[jobs.SendMessage]
	d      Deps
	policy retryPolicy
	rand   func() float64
}

func newSendWorker(d Deps, p retryPolicy) *sendWorker {
	w := &sendWorker{d: d, policy: p.withDefaults(), rand: d.Rand}
	if w.rand == nil {
		w.rand = randFloat
	}
	return w
}

// message is one messages row with what rendering needs.
type message struct {
	ID         uuid.UUID
	CampaignID uuid.UUID
	UserID     int64
	Channel    channel.Channel
	Recipient  string
	Status     string
	DeadlineAt time.Time
	LastError  string

	SMSTemplate  string
	EmailSubject string
	EmailBody    string
	Vars         content.Vars
}

func (m message) final() bool {
	return m.Status == "sent" || m.Status == "failed" || m.Status == "dropped"
}

// NextRetry implements river.Worker: exponential backoff with full jitter on
// our injected clock and random source (§6.3). River calls it after Work
// returned an error, with job.Attempt already counting the failed attempt.
func (w *sendWorker) NextRetry(job *river.Job[jobs.SendMessage]) time.Time {
	return w.d.Clock.Now().Add(w.policy.backoff(job.Attempt, w.rand))
}

// Work implements river.Worker. Every step is safe to repeat: River runs a
// job at least once (§6.2). The numbers are the steps of §6.2.
func (w *sendWorker) Work(ctx context.Context, job *river.Job[jobs.SendMessage]) error {
	log := w.d.Log.With(slog.String("message_id", job.Args.MessageID.String()), slog.Int64("job_id", job.ID))

	// 1. Load; an already final message means another run finished it.
	m, err := loadMessage(ctx, w.d.Pool, job.Args.MessageID)
	if errors.Is(err, pgx.ErrNoRows) {
		// Cannot happen: approval inserts the message and its job in one
		// transaction. Retrying would not help.
		return river.JobCancel(fmt.Errorf("message %s not found", job.Args.MessageID))
	}
	if err != nil {
		return err
	}
	log = log.With(slog.String("campaign_id", m.CampaignID.String()), slog.String("channel", string(m.Channel)))
	if m.final() {
		log.Debug("message already final; completing the job", slog.String("status", m.Status))
		return nil
	}

	// 2. Past the deadline: failed, and the job is cancelled.
	if !w.d.Clock.Now().Before(m.DeadlineAt) {
		return w.fail(ctx, job, m, w.deadlineNote(m, m.LastError), 0, log)
	}

	// 4a. A paused channel snoozes the job before it takes a token or an
	// attempt; the snooze uses no attempt.
	if wait, paused, err := w.pauseRemaining(ctx, m.Channel); err != nil {
		return w.limiterUnavailable(ctx, job, m, err, log)
	} else if paused {
		log.Debug("channel paused; snoozing", slog.Duration("wait", wait))
		return w.snooze(ctx, job, m, wait, nil, log)
	}

	// 3. Display state: sending, with River's attempt number.
	marked, err := w.markSending(ctx, m.ID, job.Attempt)
	if err != nil {
		return err
	}
	if !marked {
		return nil // became final since the load
	}
	w.d.Metrics.Messages.WithLabelValues(string(m.Channel), "sending").Inc()

	// 4b. A GCRA token. Another worker may have been told to pause while we
	// waited, so look again before sending.
	waitStart := w.d.Clock.Now()
	if err := w.d.Limiter.Wait(ctx, m.Channel); err != nil {
		if ctx.Err() != nil {
			return river.JobSnooze(0) // shutting down or timed out: no attempt used
		}
		return w.limiterUnavailable(ctx, job, m, err, log)
	}
	w.d.Metrics.RateLimitWait.Observe(w.d.Clock.Now().Sub(waitStart).Seconds())
	if wait, paused, err := w.pauseRemaining(ctx, m.Channel); err != nil {
		return w.limiterUnavailable(ctx, job, m, err, log)
	} else if paused {
		log.Debug("channel paused while waiting for a token; snoozing", slog.Duration("wait", wait))
		return w.snooze(ctx, job, m, wait, nil, log)
	}

	// 5. Consent and address again, at the last moment (D7).
	reason, err := w.dropReason(ctx, m)
	if err != nil {
		return err
	}
	if reason != "" {
		return w.drop(ctx, job, m, reason, log)
	}

	// 6. Render and re-check the limits, 7. POST with Idempotency-Key =
	// message ID, the same key on every attempt.
	path, payload, err := w.render(m)
	if err != nil {
		return w.fail(ctx, job, m, "cannot render: "+err.Error(), 0, log)
	}
	oc, accepted := w.post(ctx, path, m.ID, payload)

	// 8. Classify and record. The job's context may be the very thing that
	// ended the request, so the writes use a detached one.
	bctx, cancel := bookkeeping(ctx)
	defer cancel()
	switch oc.Kind {
	case outcomeSuccess:
		return w.sent(bctx, job, m, accepted, oc.HTTPStatus, log)
	case outcomePermanent:
		log.Warn("send rejected", slog.Int("http_status", oc.HTTPStatus), slog.Any("err", oc.Err))
		return w.fail(bctx, job, m, oc.describe(), oc.HTTPStatus, log)
	default:
		return w.retry(bctx, job, m, oc, log)
	}
}

// retry handles a retryable outcome: a throttle pauses the channel and snoozes
// the job; anything else is retried at our backoff, or fails on the last
// attempt.
func (w *sendWorker) retry(ctx context.Context, job *river.Job[jobs.SendMessage], m message, oc outcome, log *slog.Logger) error {
	log.Warn("send attempt failed",
		slog.Int("attempt", job.Attempt), slog.Int("http_status", oc.HTTPStatus),
		slog.String("reason", oc.Reason), slog.Bool("ambiguous", oc.Ambiguous), slog.Any("err", oc.Err))
	rec := &record{Err: oc.describe(), HTTPStatus: oc.HTTPStatus}

	if oc.Throttled {
		if oc.Capped {
			log.Warn("Retry-After above the cap; capped", slog.Duration("cap", w.policy.RetryAfterCap))
		}
		if oc.RetryAfter > 0 {
			// Every worker looks at this key before sending.
			if err := w.d.Limiter.Pause(ctx, m.Channel, w.d.Clock.Now().Add(oc.RetryAfter)); err != nil {
				log.Warn("could not pause the channel", slog.Any("err", err))
			}
		}
		w.d.Metrics.Retries.WithLabelValues(platform.RetryReasonThrottled).Inc()
		return w.snooze(ctx, job, m, oc.RetryAfter, rec, log)
	}

	if job.Attempt >= job.MaxAttempts {
		note := fmt.Sprintf("attempts used up (%d of %d); last error: %s", job.Attempt, job.MaxAttempts, oc.describe())
		return w.fail(ctx, job, m, note, oc.HTTPStatus, log)
	}
	ok, err := w.markRetrying(ctx, m, rec)
	if err != nil {
		return err
	}
	if !ok {
		return nil // became final: another run finished it
	}
	w.d.Metrics.Retries.WithLabelValues(oc.Reason).Inc()
	// River schedules the retry at NextRetry, with the same job and so the
	// same idempotency key.
	return oc.Err
}

// snooze moves the message to retrying and returns River's snooze, which uses
// no attempt. It is bounded by the deadline: a wait that would end after it
// fails the message now.
func (w *sendWorker) snooze(ctx context.Context, job *river.Job[jobs.SendMessage], m message, wait time.Duration, rec *record, log *slog.Logger) error {
	if wait < minSnooze {
		wait = minSnooze
	}
	if !w.d.Clock.Now().Add(wait).Before(m.DeadlineAt) {
		last := m.LastError
		status := 0
		if rec != nil {
			last, status = rec.Err, rec.HTTPStatus
		}
		return w.fail(ctx, job, m, w.deadlineNote(m, last), status, log)
	}
	ok, err := w.markRetrying(ctx, m, rec)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	return river.JobSnooze(wait)
}

// limiterUnavailable is the fail-closed path: nothing is sent while the rate
// limiter cannot be consulted, and nothing is charged to the message.
func (w *sendWorker) limiterUnavailable(ctx context.Context, job *river.Job[jobs.SendMessage], m message, cause error, log *slog.Logger) error {
	if ctx.Err() != nil {
		return river.JobSnooze(0)
	}
	log.Warn("rate limiter unavailable; not sending", slog.Any("err", cause))
	return w.snooze(ctx, job, m, limiterRetryDelay, nil, log)
}

// pauseRemaining reports how long the channel is still paused.
func (w *sendWorker) pauseRemaining(ctx context.Context, ch channel.Channel) (time.Duration, bool, error) {
	until, paused, err := w.d.Limiter.PausedUntil(ctx, ch)
	if err != nil {
		return 0, false, err
	}
	if !paused {
		return 0, false, nil
	}
	wait := until.Sub(w.d.Clock.Now())
	if wait <= 0 {
		return 0, false, nil
	}
	if wait > w.policy.RetryAfterCap {
		wait = w.policy.RetryAfterCap
	}
	return wait, true, nil
}

// dropReason re-reads the user and returns why the message must not be sent,
// or "" when the user is still reachable on the channel. It uses the same
// SQL fragments as the audience compiler, so approval and send agree.
func (w *sendWorker) dropReason(ctx context.Context, m message) (string, error) {
	var consent, valid bool
	err := w.d.Pool.QueryRow(ctx, `
		SELECT `+segment.ConsentSQL(m.Channel)+`, `+segment.ValidAddressSQL(m.Channel)+`
		  FROM users u WHERE u.id = $1`, m.UserID).Scan(&consent, &valid)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return DropConsentRevoked, nil // no user, no consent on record
	case err != nil:
		return "", fmt.Errorf("re-check consent: %w", err)
	case !consent:
		return DropConsentRevoked, nil
	case !valid:
		return DropAddressInvalid, nil
	}
	return "", nil
}

// drop records dropped(reason) and completes the job in one transaction.
func (w *sendWorker) drop(ctx context.Context, job *river.Job[jobs.SendMessage], m message, reason string, log *slog.Logger) error {
	var changed bool
	err := store.WithTx(ctx, w.d.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE messages SET status = 'dropped', drop_reason = $2, attempts = $3, updated_at = $4
			 WHERE id = $1 AND `+notFinal, m.ID, reason, job.Attempt, w.d.Clock.Now())
		if err != nil {
			return fmt.Errorf("mark dropped: %w", err)
		}
		changed = tag.RowsAffected() == 1
		if _, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job); err != nil {
			return fmt.Errorf("complete job: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if changed {
		w.d.Metrics.Messages.WithLabelValues(string(m.Channel), "dropped").Inc()
		log.Info("message dropped", slog.String("reason", reason))
	}
	return nil
}

// sent records sent and completes the job in one transaction.
func (w *sendWorker) sent(ctx context.Context, job *river.Job[jobs.SendMessage], m message, accepted providerapi.Accepted, status int, log *slog.Logger) error {
	var changed bool
	err := store.WithTx(ctx, w.d.Pool, func(tx pgx.Tx) error {
		now := w.d.Clock.Now()
		tag, err := tx.Exec(ctx, `
			UPDATE messages
			   SET status = 'sent', sent_at = $2, updated_at = $2, attempts = $5,
			       provider_message_id = $3, last_http_status = $4, last_error = NULL
			 WHERE id = $1 AND `+notFinal, m.ID, now, accepted.ID, status, job.Attempt)
		if err != nil {
			return fmt.Errorf("mark sent: %w", err)
		}
		changed = tag.RowsAffected() == 1
		if _, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job); err != nil {
			return fmt.Errorf("complete job: %w", err)
		}
		return nil
	})
	if err != nil {
		// The provider has the message under this key; a rerun replays it.
		return err
	}
	if changed {
		w.d.Metrics.Messages.WithLabelValues(string(m.Channel), "sent").Inc()
		log.Info("message sent", slog.String("provider_message_id", accepted.ID))
	}
	return nil
}

// fail records failed(note) and cancels the job. If the message is already
// final, another run finished it and this job simply completes.
func (w *sendWorker) fail(ctx context.Context, job *river.Job[jobs.SendMessage], m message, note string, httpStatus int, log *slog.Logger) error {
	note = truncate(note, maxLastError)
	var status *int
	if httpStatus != 0 {
		status = &httpStatus
	}
	tag, err := w.d.Pool.Exec(ctx, `
		UPDATE messages
		   SET status = 'failed', last_error = $2, last_http_status = $3, attempts = $4, updated_at = $5
		 WHERE id = $1 AND `+notFinal, m.ID, note, status, job.Attempt, w.d.Clock.Now())
	if err != nil {
		return fmt.Errorf("mark failed: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	w.d.Metrics.Messages.WithLabelValues(string(m.Channel), "failed").Inc()
	log.Warn("message failed", slog.String("note", note))
	return river.JobCancel(errors.New(note))
}

// record is what one failed attempt leaves on the message row.
type record struct {
	Err        string
	HTTPStatus int // 0: no response arrived
}

// markRetrying sets retrying, conditional on the message not being final. A
// nil rec only changes the status (a wait that is not an error: a pause).
func (w *sendWorker) markRetrying(ctx context.Context, m message, rec *record) (bool, error) {
	var (
		tag pgconn.CommandTag
		err error
		now = w.d.Clock.Now()
	)
	if rec == nil {
		tag, err = w.d.Pool.Exec(ctx, `
			UPDATE messages SET status = 'retrying', updated_at = $2
			 WHERE id = $1 AND `+notFinal, m.ID, now)
	} else {
		var status *int
		if rec.HTTPStatus != 0 {
			status = &rec.HTTPStatus
		}
		tag, err = w.d.Pool.Exec(ctx, `
			UPDATE messages SET status = 'retrying', last_error = $2, last_http_status = $3, updated_at = $4
			 WHERE id = $1 AND `+notFinal, m.ID, truncate(rec.Err, maxLastError), status, now)
	}
	if err != nil {
		return false, fmt.Errorf("mark retrying: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return false, nil
	}
	w.d.Metrics.Messages.WithLabelValues(string(m.Channel), "retrying").Inc()
	return true, nil
}

func (w *sendWorker) markSending(ctx context.Context, id uuid.UUID, attempt int) (bool, error) {
	tag, err := w.d.Pool.Exec(ctx, `
		UPDATE messages SET status = 'sending', attempts = $2, updated_at = $3
		 WHERE id = $1 AND `+notFinal, id, attempt, w.d.Clock.Now())
	if err != nil {
		return false, fmt.Errorf("mark sending: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// deadlineNote explains a failure at the deadline. lastErr is the last
// attempt's error, which already says when it was ambiguous.
func (w *sendWorker) deadlineNote(m message, lastErr string) string {
	note := fmt.Sprintf("send deadline %s passed before the message was accepted", m.DeadlineAt.UTC().Format(time.RFC3339))
	if lastErr != "" {
		note += "; last error: " + lastErr
	}
	return note
}

func loadMessage(ctx context.Context, q store.Querier, id uuid.UUID) (message, error) {
	var (
		m                  message
		ch                 string
		sms, subject, body *string
		lastErr            *string
		first, last, city  string
	)
	err := q.QueryRow(ctx, `
		SELECT m.id, m.campaign_id, m.user_id, m.channel, m.recipient, m.status, m.deadline_at, m.last_error,
		       c.sms_template, c.email_subject, c.email_body,
		       u.first_name, u.last_name, u.city
		  FROM messages m
		  JOIN campaigns c ON c.id = m.campaign_id
		  JOIN users u ON u.id = m.user_id
		 WHERE m.id = $1`, id).Scan(
		&m.ID, &m.CampaignID, &m.UserID, &ch, &m.Recipient, &m.Status, &m.DeadlineAt, &lastErr,
		&sms, &subject, &body,
		&first, &last, &city)
	if err != nil {
		return message{}, err
	}
	m.Channel = channel.Channel(ch)
	m.LastError = deref(lastErr)
	m.SMSTemplate, m.EmailSubject, m.EmailBody = deref(sms), deref(subject), deref(body)
	m.Vars = content.Vars{"first_name": first, "last_name": last, "city": city}
	return m, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// render returns the provider path and the JSON request body. The campaign
// copy was validated at approval; the limits are checked again on the
// rendered text, as a defence in depth, counting code points.
func (w *sendWorker) render(m message) (string, []byte, error) {
	var (
		path string
		req  any
	)
	switch m.Channel {
	case channel.SMS:
		body := w.d.Content.Render(m.SMSTemplate, m.Vars)
		if strings.TrimSpace(body) == "" {
			return "", nil, errors.New("the SMS text is empty")
		}
		if n := utf8.RuneCountInString(body); n > content.MaxSMS {
			return "", nil, fmt.Errorf("the rendered SMS has %d characters, the limit is %d", n, content.MaxSMS)
		}
		path = providerapi.PathSMS
		req = providerapi.SMSRequest{CampaignID: m.CampaignID.String(), To: m.Recipient, Body: body}
	case channel.Email:
		subject := w.d.Content.Render(m.EmailSubject, m.Vars)
		if strings.TrimSpace(subject) == "" {
			return "", nil, errors.New("the email subject is empty")
		}
		if n := utf8.RuneCountInString(subject); n > content.MaxSubject {
			return "", nil, fmt.Errorf("the rendered subject has %d characters, the limit is %d", n, content.MaxSubject)
		}
		path = providerapi.PathEmail
		req = providerapi.EmailRequest{
			CampaignID: m.CampaignID.String(),
			To:         m.Recipient,
			Subject:    subject,
			Body:       w.d.Content.RenderEmailHTML(m.EmailSubject, m.EmailBody, m.Vars),
		}
	default:
		return "", nil, fmt.Errorf("unknown channel %q", m.Channel)
	}
	b, err := json.Marshal(req)
	if err != nil {
		return "", nil, err
	}
	return path, b, nil
}

// post sends one request and classifies what came back (§6.3). The accepted
// body is only meaningful on success.
func (w *sendWorker) post(ctx context.Context, path string, key uuid.UUID, payload []byte) (outcome, providerapi.Accepted) {
	url := strings.TrimRight(w.d.ProviderURL, "/") + path
	tctx, wrote := traceWrite(ctx)
	req, err := http.NewRequestWithContext(tctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return outcome{Kind: outcomePermanent, Err: fmt.Errorf("build request: %w", err)}, providerapi.Accepted{}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(providerapi.HeaderIdempotencyKey, key.String())
	// net/http silently resends a request that carries an Idempotency-Key
	// when a reused connection dies before any response, if it can rebuild
	// the body. That resend would skip the rate limiter and hide the
	// ambiguous outcome from the classifier. Without GetBody the transport
	// returns the error instead, and River retries with the same key after a
	// fresh token (found at Gate 5).
	req.GetBody = nil

	resp, err := w.d.HTTP.Do(req)
	if err != nil {
		w.d.Metrics.ProviderResponses.WithLabelValues(transportCode(err)).Inc()
		return classifyTransport(fmt.Errorf("provider request: %w", err), wrote.Load()), providerapi.Accepted{}
	}
	defer resp.Body.Close()
	w.d.Metrics.ProviderResponses.WithLabelValues(strconv.Itoa(resp.StatusCode)).Inc()
	// The status line decides the outcome. A body that cannot be read after a
	// 2xx does not undo the acceptance: we only lose the provider's ID.
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))

	var accepted providerapi.Accepted
	var errCode string
	if resp.StatusCode >= 200 && resp.StatusCode <= 299 {
		if readErr != nil || json.Unmarshal(body, &accepted) != nil {
			w.d.Log.Warn("unreadable provider response", slog.Int("http_status", resp.StatusCode), slog.Any("err", readErr))
		}
	} else {
		var e providerapi.Error
		_ = json.Unmarshal(body, &e)
		errCode = e.Error.Code
	}
	return classifyResponse(resp.StatusCode, errCode, resp.Header, w.d.Clock.Now(), w.policy), accepted
}

// describe is the text for last_error and River's error list. An ambiguous
// outcome says so (D6).
func (o outcome) describe() string {
	s := "unknown error"
	if o.Err != nil {
		s = o.Err.Error()
	}
	if o.Ambiguous {
		s += " (" + AmbiguousNote + ")"
	}
	return s
}

func bookkeeping(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), bookkeepingTimeout)
}

func truncate(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max])
}
