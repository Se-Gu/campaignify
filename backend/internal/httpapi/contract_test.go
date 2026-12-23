package httpapi

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The fixtures in contracts/fixtures are the contract the web builds
// against. These tests keep them and the Go wire types identical.

const fixtures = "../../../contracts/fixtures"

// strictRoundTrip decodes data into a new T, rejecting unknown fields, then
// re-encodes it and requires the same JSON, so a fixture can neither carry a
// field the type lacks nor omit one the server sends.
func strictRoundTrip[T any](t *testing.T, name string, data []byte) {
	t.Helper()
	var v T
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		t.Errorf("%s: does not decode into %T: %v", name, v, err)
		return
	}
	again, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var a, b any
	if err := json.Unmarshal(data, &a); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if err := json.Unmarshal(again, &b); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Errorf("%s: fixture and %T differ after a round trip\nfixture: %s\nencoded: %s", name, v, compact(data), again)
	}
}

func compact(b []byte) string {
	var buf bytes.Buffer
	_ = json.Compact(&buf, b)
	return buf.String()
}

func TestHTTPFixturesMatchWireTypes(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(fixtures, "http", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no fixtures found (err %v)", err)
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Base(f)
		switch {
		case name == "campaign-list.json":
			strictRoundTrip[CampaignListResponse](t, name, data)
		case strings.HasPrefix(name, "campaign-"):
			strictRoundTrip[CampaignResponse](t, name, data)
		case name == "preview.json":
			strictRoundTrip[PreviewResponse](t, name, data)
		case name == "approve.json":
			strictRoundTrip[ApproveResponse](t, name, data)
		case name == "consent.json":
			strictRoundTrip[ConsentResponse](t, name, data)
		case name == "segment-schema.json":
			strictRoundTrip[SegmentSchemaResponse](t, name, data)
		case strings.HasPrefix(name, "error-"):
			strictRoundTrip[ErrorResponse](t, name, data)
		default:
			t.Errorf("%s: no wire type is mapped to this fixture; add it to this test", name)
		}
	}
}

type sseEvent struct{ name, data string }

func readSSE(t *testing.T, path string) []sseEvent {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var events []sseEvent
	var cur sseEvent
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if cur.name != "" || cur.data != "" {
				events = append(events, cur)
			}
			cur = sseEvent{}
		case strings.HasPrefix(line, ":"):
			// comment (keepalive)
		case strings.HasPrefix(line, "event: "):
			cur.name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			if cur.data != "" {
				t.Fatalf("%s: multi-line data; the contract is one line of JSON per event", path)
			}
			cur.data = strings.TrimPrefix(line, "data: ")
		default:
			t.Fatalf("%s: unexpected line %q", path, line)
		}
	}
	if cur.name != "" {
		t.Fatalf("%s: the last event is not followed by a blank line", path)
	}
	return events
}

func TestContentStreamFixtures(t *testing.T) {
	for _, file := range []string{"content-generate.sse", "content-generate-error.sse"} {
		events := readSSE(t, filepath.Join(fixtures, "sse", file))
		if len(events) < 2 {
			t.Fatalf("%s: too few events", file)
		}
		attempt := 1
		for i, e := range events {
			last := i == len(events)-1
			switch e.name {
			case EventContentDelta:
				strictRoundTrip[ContentDeltaEvent](t, file, []byte(e.data))
				var d ContentDeltaEvent
				_ = json.Unmarshal([]byte(e.data), &d)
				if d.Attempt != attempt {
					t.Errorf("%s event %d: delta for attempt %d during attempt %d", file, i, d.Attempt, attempt)
				}
			case EventContentReset:
				strictRoundTrip[ContentResetEvent](t, file, []byte(e.data))
				var r ContentResetEvent
				_ = json.Unmarshal([]byte(e.data), &r)
				if r.Attempt != attempt+1 || len(r.Errors) == 0 {
					t.Errorf("%s event %d: reset to attempt %d after attempt %d, %d errors", file, i, r.Attempt, attempt, len(r.Errors))
				}
				attempt = r.Attempt
			case EventContentDone:
				strictRoundTrip[ContentDoneEvent](t, file, []byte(e.data))
			case EventContentError:
				strictRoundTrip[ErrorBody](t, file, []byte(e.data))
			default:
				t.Errorf("%s event %d: unknown event %q", file, i, e.name)
			}
			terminal := e.name == EventContentDone || e.name == EventContentError
			if terminal != last {
				t.Errorf("%s event %d: done/error must be the last event and only the last", file, i)
			}
		}
	}
}

func TestProgressStreamFixture(t *testing.T) {
	events := readSSE(t, filepath.Join(fixtures, "sse", "progress.sse"))
	for i, e := range events {
		last := i == len(events)-1
		switch e.name {
		case EventProgress:
			strictRoundTrip[ProgressResponse](t, "progress.sse", []byte(e.data))
			var p ProgressResponse
			_ = json.Unmarshal([]byte(e.data), &p)
			for _, c := range p.Channels {
				if c.Queued+c.Sending+c.Retrying+c.Sent+c.Failed+c.Dropped != c.Total {
					t.Errorf("event %d %s: statuses do not add up to total", i, c.Channel)
				}
			}
			if p.Status == "completed" && events[i+1].name != EventProgressEnd {
				t.Errorf("event %d: completed must be followed by %s", i, EventProgressEnd)
			}
		case EventProgressEnd:
			if !last || e.data != "{}" {
				t.Errorf("event %d: %s must be last with data {}", i, EventProgressEnd)
			}
		default:
			t.Errorf("event %d: unknown event %q", i, e.name)
		}
	}
}

func TestRoutesManifestReferencesExistingFiles(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(fixtures, "routes.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Routes []struct {
			Method, Path, JSON, SSE string
			Status                  int
			EventDelayMS            int `json:"event_delay_ms"`
		} `json:"routes"`
	}
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	for _, r := range m.Routes {
		file := r.JSON + r.SSE
		if (r.JSON == "") == (r.SSE == "") {
			t.Errorf("%s %s: exactly one of json and sse", r.Method, r.Path)
		}
		if _, err := os.Stat(filepath.Join(fixtures, file)); err != nil {
			t.Errorf("%s %s: %v", r.Method, r.Path, err)
		}
	}
}
