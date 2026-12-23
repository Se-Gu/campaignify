package reliability

import (
	"bufio"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/mockprovider"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/providerapi"
)

// workerHeader tags every request with the worker instance that sent it. Only
// this suite's transport sets it; the mock provider ignores it.
const workerHeader = "X-Test-Worker"

// provider is the real mock provider behind a recording wrapper. The wrapper
// is the suite's independent witness: it timestamps every send request when it
// arrives, remembers the answer, and can force deterministic faults (a 429
// with a chosen Retry-After, a lost response) on top of the mock's own seeded
// ones. Admin requests pass straight through.
type provider struct {
	mock http.Handler
	srv  *httptest.Server

	mu       sync.Mutex
	recs     []record
	seen     map[string]int // requests seen per idempotency key
	inflight map[string]int // requests being handled, per worker
	behave   func(arrival) action
}

type actionKind int

const (
	// pass forwards the request to the mock provider.
	pass actionKind = iota
	// respond answers with status (and Retry-After) without involving the
	// mock: the provider never saw the message.
	respond
	// dropAfterAccept forwards the request to the mock, which accepts and
	// records it, then closes the connection without sending the response.
	dropAfterAccept
)

type action struct {
	kind       actionKind
	status     int
	retryAfter string
}

// arrival is what the wrapper knows when a send request arrives.
type arrival struct {
	Key     string
	Channel channel.Channel
	Worker  string
	Seq     int // 1 for the first request with this key
	At      time.Time
}

// record is one send request as the provider saw it.
type record struct {
	arrival
	Idx        int
	Done       bool
	Status     int // what the provider answered (the mock's answer, for a dropped response)
	RetryAfter string
	Replayed   bool
	// Dropped: the response never reached the client.
	Dropped bool
}

func newProvider(t *testing.T, faults providerapi.FaultConfig) *provider {
	t.Helper()
	p := &provider{
		mock:     mockprovider.New(faults, platform.RealClock()),
		seen:     map[string]int{},
		inflight: map[string]int{},
	}
	p.srv = httptest.NewServer(p)
	t.Cleanup(p.srv.Close)
	return p
}

// setBehaviour replaces the fault hook. It runs under the provider's lock for
// every send request, so it may keep plain state and must not block. nil
// forwards everything to the mock.
func (p *provider) setBehaviour(f func(arrival) action) {
	p.mu.Lock()
	p.behave = f
	p.mu.Unlock()
}

func sendChannel(r *http.Request) (channel.Channel, bool) {
	if r.Method != http.MethodPost {
		return "", false
	}
	switch r.URL.Path {
	case providerapi.PathSMS:
		return channel.SMS, true
	case providerapi.PathEmail:
		return channel.Email, true
	}
	return "", false
}

func (p *provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ch, ok := sendChannel(r)
	if !ok {
		p.mock.ServeHTTP(w, r)
		return
	}
	key := r.Header.Get(providerapi.HeaderIdempotencyKey)
	worker := r.Header.Get(workerHeader)

	p.mu.Lock()
	p.seen[key]++
	a := arrival{Key: key, Channel: ch, Worker: worker, Seq: p.seen[key], At: time.Now()}
	idx := len(p.recs)
	p.recs = append(p.recs, record{arrival: a, Idx: idx})
	p.inflight[worker]++
	var act action
	if p.behave != nil {
		act = p.behave(a)
	}
	p.mu.Unlock()

	defer func() {
		p.mu.Lock()
		p.inflight[worker]--
		p.mu.Unlock()
	}()
	finish := func(update func(*record)) {
		p.mu.Lock()
		update(&p.recs[idx])
		p.recs[idx].Done = true
		p.mu.Unlock()
	}

	switch act.kind {
	case respond:
		finish(func(rc *record) { rc.Status, rc.RetryAfter = act.status, act.retryAfter })
		if act.retryAfter != "" {
			w.Header().Set(providerapi.HeaderRetryAfter, act.retryAfter)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(act.status)
		code := "internal"
		if act.status == http.StatusTooManyRequests {
			code = "throttled"
		}
		_ = json.NewEncoder(w).Encode(providerapi.Error{Error: providerapi.ErrorDetail{Code: code, Message: "injected by the test"}})

	case dropAfterAccept:
		rec := httptest.NewRecorder()
		p.mock.ServeHTTP(rec, r)
		finish(func(rc *record) { rc.Status, rc.Dropped = rec.Code, true })
		closeWithoutResponse(w)

	default:
		rw := &recordingWriter{ResponseWriter: w}
		p.mock.ServeHTTP(rw, r)
		finish(func(rc *record) {
			rc.Status, rc.RetryAfter, rc.Replayed, rc.Dropped = rw.status, rw.retryAfter, rw.replayed, rw.hijacked
		})
	}
}

// closeWithoutResponse ends the connection with no response, as a provider
// does when it accepts a message and then loses the connection.
func closeWithoutResponse(w http.ResponseWriter) {
	conn, _, err := http.NewResponseController(w).Hijack()
	if err == nil {
		_ = conn.Close()
	}
}

// recordingWriter notes the status, Retry-After and replay marker of what the
// mock writes, and whether the mock hijacked the connection (its own drop
// fault).
type recordingWriter struct {
	http.ResponseWriter
	status     int
	retryAfter string
	replayed   bool
	hijacked   bool
}

func (w *recordingWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
		w.retryAfter = w.Header().Get(providerapi.HeaderRetryAfter)
		w.replayed = w.Header().Get(providerapi.HeaderReplayed) == "true"
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *recordingWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}

func (w *recordingWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *recordingWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("response writer cannot hijack")
	}
	w.hijacked = true
	return h.Hijack()
}

func (w *recordingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// records returns a copy of the send requests seen so far that match keep
// (nil keeps all), in arrival order.
func (p *provider) records(keep func(record) bool) []record {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []record
	for _, r := range p.recs {
		if keep == nil || keep(r) {
			out = append(out, r)
		}
	}
	return out
}

// inflightOf is the number of requests from worker the provider is handling.
func (p *provider) inflightOf(worker string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.inflight[worker]
}

func (p *provider) inflightTotal() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, v := range p.inflight {
		n += v
	}
	return n
}

// arrivals lists the arrival times of every send request on ch.
func (p *provider) arrivals(ch channel.Channel) []time.Time {
	var out []time.Time
	for _, r := range p.records(func(r record) bool { return r.Channel == ch }) {
		out = append(out, r.At)
	}
	return out
}

// peakPerSecond is the largest number of timestamps in any window of one
// second, the same sliding window the mock provider measures.
func peakPerSecond(ts []time.Time) int {
	sorted := append([]time.Time(nil), ts...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Before(sorted[j]) })
	peak, lo := 0, 0
	for hi := range sorted {
		for sorted[hi].Sub(sorted[lo]) >= time.Second {
			lo++
		}
		peak = max(peak, hi-lo+1)
	}
	return peak
}
