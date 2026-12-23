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

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/jobs"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/providerapi"
	"github.com/Se-Gu/campaignify/backend/internal/store"
)

// Wave 1 is the happy path only (implementation plan, W1-send-path). Not yet
// here, all owned by Wave 5: the deadline check, the rate limit and channel
// pause, the consent re-check, outcome classification (retrying, failed,
// dropped), Retry-After and our NextRetry. A non-2xx response or a transport
// error is returned as an error, so River retries the job with the same
// idempotency key and the message stays "sending".

// maxResponseBody bounds what we read from the provider.
const maxResponseBody = 64 << 10

// notFinal guards every message update (D3); a trigger enforces it too.
const notFinal = `status NOT IN ('sent', 'failed', 'dropped')`

type sendWorker struct {
	river.WorkerDefaults[jobs.SendMessage]
	d Deps
}

func newSendWorker(d Deps) *sendWorker { return &sendWorker{d: d} }

// message is one messages row with what rendering needs.
type message struct {
	ID         uuid.UUID
	CampaignID uuid.UUID
	Channel    channel.Channel
	Recipient  string
	Status     string

	SMSTemplate  string
	EmailSubject string
	EmailBody    string
	Vars         content.Vars
}

func (m message) final() bool {
	return m.Status == "sent" || m.Status == "failed" || m.Status == "dropped"
}

// Work implements river.Worker. Every step is safe to repeat: River runs a
// job at least once (§6.2).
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

	// 3. Display state: sending, with River's attempt number.
	marked, err := w.markSending(ctx, m.ID, job.Attempt)
	if err != nil {
		return err
	}
	if !marked {
		return nil // became final since the load
	}
	w.d.Metrics.Messages.WithLabelValues(string(m.Channel), "sending").Inc()

	// 6. Render, 7. POST with Idempotency-Key = message ID.
	path, payload, err := w.render(m)
	if err != nil {
		return river.JobCancel(err)
	}
	accepted, status, err := w.post(ctx, path, m.ID, payload)
	if err != nil {
		log.Warn("send attempt failed", slog.Int("attempt", job.Attempt), slog.Int("http_status", status), slog.Any("err", err))
		return err
	}

	// 8. Accepted: sent and job completion in one transaction.
	var changed bool
	err = store.WithTx(ctx, w.d.Pool, func(tx pgx.Tx) error {
		now := w.d.Clock.Now()
		tag, err := tx.Exec(ctx, `
			UPDATE messages
			   SET status = 'sent', sent_at = $2, updated_at = $2,
			       provider_message_id = $3, last_http_status = $4, last_error = NULL
			 WHERE id = $1 AND `+notFinal, m.ID, now, accepted.ID, status)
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

func loadMessage(ctx context.Context, q store.Querier, id uuid.UUID) (message, error) {
	var (
		m                  message
		ch                 string
		sms, subject, body *string
		first, last, city  string
	)
	err := q.QueryRow(ctx, `
		SELECT m.id, m.campaign_id, m.channel, m.recipient, m.status,
		       c.sms_template, c.email_subject, c.email_body,
		       u.first_name, u.last_name, u.city
		  FROM messages m
		  JOIN campaigns c ON c.id = m.campaign_id
		  JOIN users u ON u.id = m.user_id
		 WHERE m.id = $1`, id).Scan(
		&m.ID, &m.CampaignID, &ch, &m.Recipient, &m.Status,
		&sms, &subject, &body,
		&first, &last, &city)
	if err != nil {
		return message{}, err
	}
	m.Channel = channel.Channel(ch)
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

func (w *sendWorker) markSending(ctx context.Context, id uuid.UUID, attempt int) (bool, error) {
	tag, err := w.d.Pool.Exec(ctx, `
		UPDATE messages SET status = 'sending', attempts = $2, updated_at = $3
		 WHERE id = $1 AND `+notFinal, id, attempt, w.d.Clock.Now())
	if err != nil {
		return false, fmt.Errorf("mark sending: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// render returns the provider path and the JSON request body.
func (w *sendWorker) render(m message) (string, []byte, error) {
	var (
		path string
		req  any
	)
	switch m.Channel {
	case channel.SMS:
		path = providerapi.PathSMS
		req = providerapi.SMSRequest{CampaignID: m.CampaignID.String(), To: m.Recipient, Body: w.d.Content.Render(m.SMSTemplate, m.Vars)}
	case channel.Email:
		path = providerapi.PathEmail
		req = providerapi.EmailRequest{
			CampaignID: m.CampaignID.String(),
			To:         m.Recipient,
			Subject:    w.d.Content.Render(m.EmailSubject, m.Vars),
			Body:       w.d.Content.RenderEmailHTML(m.EmailSubject, m.EmailBody, m.Vars),
		}
	default:
		return "", nil, fmt.Errorf("message %s: unknown channel %q", m.ID, m.Channel)
	}
	b, err := json.Marshal(req)
	if err != nil {
		return "", nil, err
	}
	return path, b, nil
}

// post sends one request. It returns the accepted body and HTTP status on
// 2xx, and an error otherwise (status 0 when no response arrived).
func (w *sendWorker) post(ctx context.Context, path string, key uuid.UUID, payload []byte) (providerapi.Accepted, int, error) {
	url := strings.TrimRight(w.d.ProviderURL, "/") + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return providerapi.Accepted{}, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(providerapi.HeaderIdempotencyKey, key.String())

	resp, err := w.d.HTTP.Do(req)
	if err != nil {
		w.d.Metrics.ProviderResponses.WithLabelValues(transportCode(err)).Inc()
		return providerapi.Accepted{}, 0, fmt.Errorf("provider request: %w", err)
	}
	defer resp.Body.Close()
	w.d.Metrics.ProviderResponses.WithLabelValues(strconv.Itoa(resp.StatusCode)).Inc()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))
	if err != nil {
		return providerapi.Accepted{}, resp.StatusCode, fmt.Errorf("read provider response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e providerapi.Error
		_ = json.Unmarshal(body, &e)
		return providerapi.Accepted{}, resp.StatusCode, fmt.Errorf("provider returned %d %s", resp.StatusCode, e.Error.Code)
	}
	var a providerapi.Accepted
	if err := json.Unmarshal(body, &a); err != nil {
		// Accepted, but the body is unreadable: keep the 2xx, lose the ID.
		w.d.Log.Warn("unreadable provider response", slog.Int("http_status", resp.StatusCode), slog.Any("err", err))
	}
	return a, resp.StatusCode, nil
}

func transportCode(err error) string {
	var t interface{ Timeout() bool }
	if errors.As(err, &t) && t.Timeout() {
		return platform.ProviderCodeTimeout
	}
	return platform.ProviderCodeConnection
}
