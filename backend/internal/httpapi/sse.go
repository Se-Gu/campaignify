package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/campaign"
	"github.com/Se-Gu/campaignify/backend/internal/generation"
)

// sseWriter writes server-sent events. The 200 and the stream headers go
// out with the first event or keepalive, so a handler can still answer with
// a JSON error until then. It is safe for concurrent use: the keepalive
// goroutine and the handler share it.
type sseWriter struct {
	mu      sync.Mutex
	w       http.ResponseWriter
	rc      *http.ResponseController
	started bool
	err     error // the first write error; later writes are skipped
}

func newSSE(w http.ResponseWriter) *sseWriter {
	return &sseWriter{w: w, rc: http.NewResponseController(w)}
}

// Started reports whether the stream's headers were sent.
func (s *sseWriter) Started() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.started
}

// Event writes one event: its name and one line of JSON.
func (s *sseWriter) Event(name string, v any) error {
	data, err := json.Marshal(v) // never contains a raw newline
	if err != nil {
		return err
	}
	return s.write(fmt.Sprintf("event: %s\ndata: %s\n\n", name, data))
}

// Keepalive writes a comment that keeps proxies from closing the stream.
func (s *sseWriter) Keepalive() error { return s.write(": keepalive\n\n") }

func (s *sseWriter) write(chunk string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	if !s.started {
		h := s.w.Header()
		h.Set("Content-Type", "text/event-stream")
		h.Set("Cache-Control", "no-cache")
		h.Set("X-Accel-Buffering", "no") // nginx: do not buffer the stream
		// A stream outlives any server write timeout; not every
		// ResponseWriter supports deadlines, which is fine.
		_ = s.rc.SetWriteDeadline(time.Time{})
		s.w.WriteHeader(http.StatusOK)
		s.started = true
	}
	if _, err := s.w.Write([]byte(chunk)); err != nil {
		s.err = err
		return err
	}
	if err := s.rc.Flush(); err != nil {
		s.err = err
		return err
	}
	return nil
}

// keepalive sends a keepalive comment every interval until stop is called
// or ctx ends. stop waits for the goroutine, so nothing writes after it.
func (h *handler) keepalive(ctx context.Context, st *sseWriter) (stop func()) {
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(h.keepaliveEvery)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				if st.Keepalive() != nil {
					return
				}
			}
		}
	}()
	return func() {
		close(done)
		wg.Wait()
	}
}

// generateContent streams the copy (docs/api.md, Content generation
// stream): zero or more content.delta and content.reset events, then
// exactly one content.done or content.error. Errors that happen before the
// stream starts (404, 409) are plain JSON responses instead.
func (h *handler) generateContent(w http.ResponseWriter, r *http.Request) {
	id, ok := h.campaignID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	st := newSSE(w)
	stop := h.keepalive(ctx, st)
	c, err := h.svc.GenerateContent(ctx, id, func(ev generation.ContentEvent) {
		name, payload := contentEvent(ev)
		_ = st.Event(name, payload) // a gone client cancels ctx, which ends the generation
	})
	stop()

	if err != nil {
		status, body := errorFor(err, ctxContent)
		h.logError(ctx, r, err, status)
		var gerr *generation.Error
		if !st.Started() && !errors.As(err, &gerr) {
			writeJSON(w, status, ErrorResponse{Error: body})
			return
		}
		_ = st.Event(EventContentError, body)
		return
	}
	_ = st.Event(EventContentDone, ContentDoneEvent{Campaign: campaignDTO(c)})
}

// progress streams delivery snapshots (docs/api.md, Progress stream): one
// at once, then one per poll when it changed, and progress.end after the
// snapshot whose status is completed.
func (h *handler) progress(w http.ResponseWriter, r *http.Request) {
	id, ok := h.campaignID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	snap, err := h.svc.Progress(ctx, id)
	if err != nil {
		h.fail(w, r, err, ctxOther)
		return
	}

	st := newSSE(w)
	var last string
	// send writes snap when it differs from the last one sent, and reports
	// whether the stream is finished.
	send := func(snap campaign.ProgressSnapshot) (bool, error) {
		dto := progressDTO(snap)
		if key := changeKey(dto); key != last {
			if err := st.Event(EventProgress, dto); err != nil {
				return true, err
			}
			last = key
		}
		if snap.Status == campaign.StatusCompleted {
			return true, st.Event(EventProgressEnd, struct{}{})
		}
		return false, nil
	}
	if done, _ := send(snap); done {
		return
	}

	poll := time.NewTicker(h.poll)
	defer poll.Stop()
	keep := time.NewTicker(h.keepaliveEvery)
	defer keep.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-keep.C:
			if st.Keepalive() != nil {
				return
			}
		case <-poll.C:
			snap, err := h.svc.Progress(ctx, id)
			if err != nil {
				if ctx.Err() == nil {
					// The client's EventSource reconnects and starts over.
					h.log.ErrorContext(ctx, "progress snapshot failed",
						slog.String("campaign_id", id.String()), slog.Any("err", err))
				}
				return
			}
			if done, _ := send(snap); done {
				return
			}
		}
	}
}

// changeKey identifies a snapshot without its timestamp, so an unchanged
// state is not sent again.
func changeKey(p ProgressResponse) string {
	p.At = time.Time{}
	b, _ := json.Marshal(p)
	return string(b)
}
