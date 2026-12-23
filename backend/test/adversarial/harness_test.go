package adversarial

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/Se-Gu/campaignify/backend/internal/campaign"
	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/generation"
	"github.com/Se-Gu/campaignify/backend/internal/httpapi"
	"github.com/Se-Gu/campaignify/backend/internal/llm"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/progress"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/testenv"
)

// stack is the real api in process: the HTTP layer, campaign service,
// generation (with the scriptable mock LLM), the real segment and content
// engines, and a real Postgres database. Only the model is scripted.
type stack struct {
	t    *testing.T
	pool *pgxpool.Pool
	mock *llm.Mock
	srv  *httptest.Server
}

func newStack(t *testing.T, urlAllowlist ...string) *stack {
	t.Helper()
	return wire(t, testenv.DB(t), urlAllowlist)
}

// fresh returns a new api over the same database with a new, empty mock
// script, so one case's leftover steps can never leak into the next. t is
// the subtest that owns the server.
func (s *stack) fresh(t *testing.T, urlAllowlist ...string) *stack {
	t.Helper()
	return wire(t, s.pool, urlAllowlist)
}

func wire(t *testing.T, pool *pgxpool.Pool, urlAllowlist []string) *stack {
	t.Helper()
	clock := platform.RealClock()
	mock := llm.NewMock(clock, 0)
	segments := segment.NewEngine()
	contents := content.NewEngine(urlAllowlist)
	gen := generation.New(generation.Config{
		LLM: mock, Segments: segments, Content: contents, DB: pool, Clock: clock,
	})
	rc, err := river.NewClient(riverpgxv5.New(pool), &river.Config{MaxAttempts: 5})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := campaign.New(campaign.Deps{
		Pool: pool, River: rc, Generation: gen, Segments: segments, Content: contents,
		Progress: progress.New(pool, clock), Clock: clock, SendDeadline: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(httpapi.New(svc, nil, httpapi.Options{}))
	t.Cleanup(srv.Close)
	return &stack{t: t, pool: pool, mock: mock, srv: srv}
}

// resp is one HTTP exchange.
type resp struct {
	Status int
	Header http.Header
	Body   []byte
}

func (r resp) errBody(t testing.TB) httpapi.ErrorBody {
	t.Helper()
	var e httpapi.ErrorResponse
	dec := json.NewDecoder(bytes.NewReader(r.Body))
	if err := dec.Decode(&e); err != nil || e.Error.Code == "" {
		t.Fatalf("status %d: body is not the error shape {error:{code,message}}: %q (%v)", r.Status, r.Body, err)
	}
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("status %d: error Content-Type = %q, want application/json", r.Status, ct)
	}
	if e.Error.Message == "" {
		t.Errorf("status %d: error has no message", r.Status)
	}
	return e.Error
}

func (r resp) campaign(t testing.TB) httpapi.CampaignResponse {
	t.Helper()
	if r.Status/100 != 2 {
		t.Fatalf("status %d: %s", r.Status, r.Body)
	}
	var c httpapi.CampaignResponse
	if err := json.Unmarshal(r.Body, &c); err != nil {
		t.Fatalf("decode campaign: %v: %s", err, r.Body)
	}
	return c
}

// do sends one request. contentType "" sends none.
func (s *stack) do(method, path, contentType string, body []byte) resp {
	s.t.Helper()
	return s.doReader(method, path, contentType, bytes.NewReader(body), int64(len(body)))
}

// doReader sends body with the given length; -1 sends it chunked.
func (s *stack) doReader(method, path, contentType string, body io.Reader, length int64) resp {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, s.srv.URL+path, body)
	if err != nil {
		s.t.Fatal(err)
	}
	req.ContentLength = length
	if length != 0 && body != nil {
		req.Body = io.NopCloser(body)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		s.t.Fatalf("%s %s: read body: %v", method, path, err)
	}
	return resp{Status: res.StatusCode, Header: res.Header, Body: b}
}

func (s *stack) json(method, path string, v any) resp {
	s.t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		s.t.Fatal(err)
	}
	return s.do(method, path, "application/json", b)
}

func (s *stack) rawJSON(method, path string, raw string) resp {
	s.t.Helper()
	return s.do(method, path, "application/json", []byte(raw))
}

// create makes a draft campaign from brief and returns it.
func (s *stack) create(brief string) httpapi.CampaignResponse {
	s.t.Helper()
	r := s.json("POST", "/api/campaigns", httpapi.CreateCampaignRequest{Brief: brief})
	if r.Status != http.StatusCreated {
		s.t.Fatalf("create campaign: status %d: %s", r.Status, r.Body)
	}
	return r.campaign(s.t)
}

func (s *stack) get(id string) httpapi.CampaignResponse {
	s.t.Helper()
	r := s.do("GET", "/api/campaigns/"+id, "", nil)
	return r.campaign(s.t)
}

// putSegment sends a rule (any JSON text) to the group-builder endpoint.
func (s *stack) putSegment(id, rule string) resp {
	s.t.Helper()
	return s.rawJSON("PUT", "/api/campaigns/"+id+"/segment", rule)
}

func (s *stack) putContent(id, body string) resp {
	s.t.Helper()
	return s.rawJSON("PUT", "/api/campaigns/"+id+"/content", body)
}

// sseEvent is one parsed server-sent event.
type sseEvent struct {
	Name string
	Data string
}

func parseSSE(t testing.TB, body []byte) []sseEvent {
	t.Helper()
	var out []sseEvent
	for _, block := range strings.Split(strings.ReplaceAll(string(body), "\r\n", "\n"), "\n\n") {
		var ev sseEvent
		for _, line := range strings.Split(block, "\n") {
			switch {
			case strings.HasPrefix(line, "event: "):
				ev.Name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				ev.Data += strings.TrimPrefix(line, "data: ")
			}
		}
		if ev.Name != "" {
			out = append(out, ev)
		}
	}
	return out
}

// generateContent runs the SSE content generation and returns its terminal
// event: "content.done" with the campaign, or "content.error" with the error.
// A JSON error before the stream (409, 404) is returned as status != 200.
func (s *stack) generateContent(id string) (status int, final sseEvent, all []sseEvent, raw []byte) {
	s.t.Helper()
	r := s.do("POST", "/api/campaigns/"+id+"/content/generate", "", nil)
	if r.Status != http.StatusOK {
		return r.Status, sseEvent{}, nil, r.Body
	}
	evs := parseSSE(s.t, r.Body)
	if len(evs) == 0 {
		s.t.Fatalf("content stream had no events: %q", r.Body)
	}
	last := evs[len(evs)-1]
	terminal := 0
	for _, e := range evs {
		if e.Name == "content.done" || e.Name == "content.error" {
			terminal++
		}
	}
	if terminal != 1 || (last.Name != "content.done" && last.Name != "content.error") {
		s.t.Fatalf("a content stream ends with exactly one content.done or content.error; got %d terminal events, last %q", terminal, last.Name)
	}
	return r.Status, last, evs, r.Body
}

// --- scripting ---------------------------------------------------------------

// requestsSince returns how many model calls happened after n earlier ones.
func (s *stack) callsSince(n int) int { return len(s.mock.Requests()) - n }

func (s *stack) calls() int { return len(s.mock.Requests()) }

// scriptN queues the same step n times.
func (s *stack) scriptN(n int, step llm.Step) {
	for i := 0; i < n; i++ {
		s.mock.Script(step)
	}
}

// attemptsAllowed is generation.MaxRepairs+1: the most model calls one
// generation may make.
const attemptsAllowed = generation.MaxRepairs + 1

// --- data --------------------------------------------------------------------

// seedAudience inserts a small audience with every consent combination. Users
// 1..9 are in İstanbul unless noted. It returns nothing: tests query by ID.
//
//	1  all consent, valid addresses            (reaches sms + email)
//	2  no GDPR consent, both opt-ins true      (reaches nothing)
//	3  consent, sms only; email missing        (sms)
//	4  consent, email only; phone malformed    (email)
//	5  gdpr true, both opt-ins false           (nothing)
//	6  Ankara, all consent                     (sms + email)
//	7  Berlin, all consent                     (sms + email)
//	8  İzmir, sms consent only                 (sms)
//	9  İstanbul, all consent, 25-code-point first name (İ × 25)
//	10 İstanbul, NO consent, 60-code-point first name (must not widen worst case)
func (s *stack) seedAudience() {
	s.t.Helper()
	long := strings.Repeat("İ", 25)
	huge := strings.Repeat("ş", 60)
	_, err := s.pool.Exec(context.Background(), `
		INSERT INTO users (id, first_name, last_name, email, phone_number, city, country, language, gender, birthday,
		                   gdpr_optin, sms_optin, email_optin) VALUES
		(1, 'Ayşe',   'Yılmaz', 'a@example.com', '+905551110001', 'İstanbul', 'TR', 'tr', 'female', '1990-01-01', true,  true,  true),
		(2, 'Mehmet', 'Kaya',   'm@example.com', '+905551110002', 'İstanbul', 'TR', 'tr', 'male',   '1985-05-05', false, true,  true),
		(3, 'Zeynep', 'Demir',  NULL,            '+905551110003', 'İstanbul', 'TR', 'tr', 'female', '2000-03-03', true,  true,  false),
		(4, 'Ali',    'Çelik',  'al@example.com','12345',        'İstanbul', 'TR', 'tr', 'male',   '1975-07-07', true,  false, true),
		(5, 'Elif',   'Şahin',  'e@example.com', '+905551110005', 'İstanbul', 'TR', 'tr', 'female', '1995-09-09', true,  false, false),
		(6, 'Can',    'Aydın',  'c@example.com', '+905551110006', 'Ankara',   'TR', 'tr', 'male',   '1960-11-11', true,  true,  true),
		(7, 'Hans',   'Müller', 'h@example.com', '+491511110007', 'Berlin',   'DE', 'en', 'male',   '1980-02-02', true,  true,  true),
		(8, 'Deniz',  'Arslan', 'd@example.com', '+905551110008', 'İzmir',    'TR', 'tr', 'other',  '1992-04-04', true,  true,  false),
		(9, $1,       'Uzun',   'u@example.com', '+905551110009', 'İstanbul', 'TR', 'tr', 'female', '1991-06-06', true,  true,  true),
		(10, $2,      'Gizli',  'g@example.com', '+905551110010', 'İstanbul', 'TR', 'tr', 'female', '1991-06-06', false, false, false)`,
		long, huge)
	if err != nil {
		s.t.Fatal(err)
	}
}

// ruleJSON builds a rule document from groups. Each group is
// {op, conditions...}. Conditions are raw JSON strings.
func ruleJSON(groupsOp string, groups ...string) string {
	return `{"segment_name":"Adversarial","groups_operator":"` + groupsOp + `","groups":[` + strings.Join(groups, ",") +
		`],"assumptions":[],"unsupported":[]}`
}

func group(op string, conds ...string) string {
	return `{"operator":"` + op + `","conditions":[` + strings.Join(conds, ",") + `]}`
}

func cityIs(values ...string) string {
	b, _ := json.Marshal(values)
	return `{"type":"attribute_text","attribute":"city","operator":"is","values":` + string(b) + `}`
}

func cityIsNot(values ...string) string {
	b, _ := json.Marshal(values)
	return `{"type":"attribute_text","attribute":"city","operator":"is_not","values":` + string(b) + `}`
}

func age(op string, v int) string {
	b, _ := json.Marshal(v)
	return `{"type":"attribute_number","attribute":"age","operator":"` + op + `","value":` + string(b) + `}`
}

func event(name, op string, count, days int) string {
	return `{"type":"event","event":"` + name + `","count_operator":"` + op + `","count":` +
		itoa(count) + `,"in_the_last_days":` + itoa(days) + `}`
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

// istanbulRule is a valid rule that needs no events.
var istanbulRule = ruleJSON("and", group("and", cityIs("İstanbul")))

// validCopy is copy that passes validation with no allowlist.
const validCopy = `{"sms":"Merhaba {{first_name|Müşterimiz}}, bugüne özel %20 indirim!",` +
	`"email_subject":"%20 indirim seni bekliyor",` +
	`"email_body":"Merhaba {{first_name|dostum}},\n\nSepetindeki ürünler seni bekliyor."}`

// readyCampaign takes a campaign to ready (valid segment, valid copy).
func (s *stack) readyCampaign(brief, rule string) httpapi.CampaignResponse {
	s.t.Helper()
	c := s.create(brief)
	if r := s.putSegment(c.ID, rule); r.Status != http.StatusOK {
		s.t.Fatalf("put segment: status %d: %s", r.Status, r.Body)
	}
	r := s.putContent(c.ID, validCopy)
	if r.Status != http.StatusOK {
		s.t.Fatalf("put content: status %d: %s", r.Status, r.Body)
	}
	out := r.campaign(s.t)
	if out.Status != "ready" {
		s.t.Fatalf("campaign status = %q, want ready", out.Status)
	}
	return out
}

// fieldCodes lists every fields[].code of an error body.
func fieldCodes(e httpapi.ErrorBody) []string {
	var out []string
	for _, f := range e.Fields {
		out = append(out, f.Code)
	}
	return out
}

// hasField reports whether the error carries a field error with code (any
// code when empty) at a path that starts with pathPrefix.
func hasField(e httpapi.ErrorBody, code, pathPrefix string) bool {
	for _, f := range e.Fields {
		if (code == "" || f.Code == code) && strings.HasPrefix(f.Path, pathPrefix) {
			return true
		}
	}
	return false
}
