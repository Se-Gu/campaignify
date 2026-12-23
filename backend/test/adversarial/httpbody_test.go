package adversarial

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/Se-Gu/campaignify/backend/internal/httpapi"
)

// Malformed HTTP bodies at the real httpapi + campaign service + Postgres.
// docs/api.md: JSON bodies, UTF-8; strict decoding; 400 invalid_request for
// malformed JSON, bad path or query, and unknown fields outside a rule or
// copy; 422 validation_failed for an invalid rule, copy or brief; every error
// has the shape {error:{code,message,fields?}}; 500 only for our own failure.

// leaks lists text that must never appear in an error message: driver, SQL,
// stack and panic details. docs/api.md: "Details go to the log, never the
// response".
var leaks = []string{"pgx", "pq:", "SQLSTATE", "goroutine", "runtime error", "panic", ".go:", "SELECT ", "INSERT ", "invalid input syntax"}

func requireCleanError(t *testing.T, r resp) httpapi.ErrorBody {
	t.Helper()
	e := r.errBody(t)
	for _, l := range leaks {
		if strings.Contains(e.Message, l) {
			t.Errorf("error message leaks internals (%q): %q", l, e.Message)
		}
	}
	return e
}

func (s *stack) campaignCount() int {
	s.t.Helper()
	var n int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM campaigns`).Scan(&n); err != nil {
		s.t.Fatal(err)
	}
	return n
}

// want describes an acceptable client error.
type want struct {
	statuses []int
	codes    []string
}

func (w want) ok(status int, code string) bool {
	okS, okC := false, false
	for _, s := range w.statuses {
		okS = okS || s == status
	}
	for _, c := range w.codes {
		okC = okC || c == code
	}
	return okS && okC
}

var (
	bad400     = want{[]int{400}, []string{httpapi.CodeInvalidRequest}}
	bad422     = want{[]int{422}, []string{httpapi.CodeValidationFailed}}
	bad400or22 = want{[]int{400, 422}, []string{httpapi.CodeInvalidRequest, httpapi.CodeValidationFailed}}
)

type bodyCase struct {
	name        string
	contentType string
	body        []byte
	want        want
	// note names the ambiguity resolved when the docs do not decide.
	note string
}

const jsonCT = "application/json"

func pad(prefix, suffix string, total int) []byte {
	n := total - len(prefix) - len(suffix)
	return []byte(prefix + strings.Repeat("a", n) + suffix)
}

// POST /api/campaigns: every malformed body is a clean 4xx with the error
// shape, never a 5xx, and never creates a campaign.
func TestMalformedCreateBodies(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	cases := []bodyCase{
		{"truncated_json", jsonCT, []byte(`{"brief":`), bad400, ""},
		{"not_json", jsonCT, []byte(`hello`), bad400, ""},
		{"empty_body", jsonCT, nil, bad400, ""},
		{"whitespace_only", jsonCT, []byte("  \n\t "), bad400, ""},
		{"array_instead_of_object", jsonCT, []byte(`[]`), bad400, ""},
		{"string_instead_of_object", jsonCT, []byte(`"brief"`), bad400, ""},
		{"number_instead_of_object", jsonCT, []byte(`42`), bad400, ""},
		{"null_document", jsonCT, []byte(`null`), bad400or22, "a null document is no brief: 400, or 422 on brief"},
		{"brief_is_a_number", jsonCT, []byte(`{"brief":123}`), bad400, ""},
		{"brief_is_a_bool", jsonCT, []byte(`{"brief":true}`), bad400, ""},
		{"brief_is_an_array", jsonCT, []byte(`{"brief":["a"]}`), bad400, ""},
		{"brief_is_an_object", jsonCT, []byte(`{"brief":{"a":1}}`), bad400, ""},
		{"brief_is_null", jsonCT, []byte(`{"brief":null}`), bad400or22, "null is no brief: 400, or 422 on brief"},
		{"missing_brief", jsonCT, []byte(`{}`), bad400or22, "no brief: 400, or 422 on brief"},
		{"unknown_field", jsonCT, []byte(`{"brief":"x","status":"sending"}`), bad400, "docs/api.md: unknown field in any other body is 400 invalid_request"},
		{"unknown_field_only", jsonCT, []byte(`{"brief":"x","approved_version":1,"id":"7c9e6679-7425-40de-944b-e07fc1f90ae7"}`), bad400, ""},
		{"field_name_wrong_case", jsonCT, []byte(`{"Brief":"x"}`), bad400, "strict reading: encoding/json matches names case-insensitively; the API is documented as strict (the rule decoder rejects case variants)"},
		{"duplicate_keys", jsonCT, []byte(`{"brief":"first","brief":"second"}`), bad400, "strict reading: a duplicate key is ambiguous and must be rejected, as the rule decoder does"},
		{"trailing_second_document", jsonCT, []byte(`{"brief":"a"}{"brief":"b"}`), bad400, ""},
		{"trailing_garbage", jsonCT, []byte(`{"brief":"a"} trailing`), bad400, ""},
		{"byte_order_mark", jsonCT, []byte("\ufeff" + `{"brief":"a"}`), bad400, ""},
		{"invalid_utf8_in_brief", jsonCT, []byte("{\"brief\":\"a\xffb\"}"), bad400, "docs/api.md: bodies are UTF-8. Strict reading: invalid UTF-8 is malformed, not silently replaced by U+FFFD"},
		{"invalid_utf8_continuation", jsonCT, []byte("{\"brief\":\"\xc3\x28\"}"), bad400, "same"},
		{"single_quotes", jsonCT, []byte(`{'brief':'x'}`), bad400, ""},
		{"trailing_comma", jsonCT, []byte(`{"brief":"x",}`), bad400, ""},
		{"comment", jsonCT, []byte(`{"brief":"x"} // hi`), bad400, ""},
		{"nan_literal", jsonCT, []byte(`{"brief":NaN}`), bad400, ""},
		{"over_64kib_declared_length", jsonCT, pad(`{"brief":"`, `"}`, 64<<10+1), bad400, "docs/api.md names no limit; the handler's documented cap is 64 KiB"},
		{"over_64kib_by_a_lot", jsonCT, pad(`{"brief":"`, `"}`, 200<<10), bad400, ""},
		{"exactly_64kib_is_read_then_brief_too_long", jsonCT, pad(`{"brief":"`, `"}`, 64<<10), bad422, "the cap is on bytes over 64 KiB; at exactly 64 KiB the body is read and the brief (over 2000 code points) is a 422"},
		{"wrong_content_type_text_plain", "text/plain", []byte(`{"brief":"x"}`), bad400, "strict reading: docs/api.md says JSON bodies; a body labelled text/plain is rejected with 400 invalid_request (the web client always sends application/json)"},
		{"wrong_content_type_form", "application/x-www-form-urlencoded", []byte(`{"brief":"x"}`), bad400, "same"},
		{"wrong_content_type_xml", "application/xml", []byte(`{"brief":"x"}`), bad400, "same"},
		{"form_encoded_body", "application/x-www-form-urlencoded", []byte(`brief=x`), bad400, ""},
		{"no_content_type", "", []byte(`{"brief":"x"}`), bad400, "same: strict reading"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := st.campaignCount()
			r := st.do("POST", "/api/campaigns", tc.contentType, tc.body)
			if r.Status >= 500 {
				t.Fatalf("status %d: a malformed body must never be a server error: %.300s", r.Status, r.Body)
			}
			e := requireCleanError(t, r)
			if !tc.want.ok(r.Status, e.Code) {
				t.Errorf("status %d code %q, want one of statuses %v and codes %v. %s", r.Status, e.Code, tc.want.statuses, tc.want.codes, tc.note)
			}
			if n := st.campaignCount(); n != before {
				t.Errorf("a rejected request created a campaign (%d -> %d)", before, n)
			}
		})
	}

	t.Run("control_characters_in_a_valid_json_brief_are_stripped_not_an_error", func(t *testing.T) {
		r := st.do("POST", "/api/campaigns", jsonCT, []byte(`{"brief":"a\u0000b\u0001c"}`))
		if r.Status != http.StatusCreated {
			t.Fatalf("status %d: %s", r.Status, r.Body)
		}
		if got := r.campaign(t).Brief; strings.ContainsAny(got, "\u0000\u0001") {
			t.Errorf("brief = %q still has control characters", got)
		}
	})
}

// An oversized body with no Content-Length (chunked) is cut off at the cap and
// answered with 400, on every endpoint that reads a body.
func TestOversizedChunkedBodiesAreRejected(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	c := st.create("brief")
	big := func(prefix string) io.Reader {
		return io.MultiReader(strings.NewReader(prefix), bytes.NewReader(bytes.Repeat([]byte("a"), 200<<10)), strings.NewReader(`"}`))
	}
	paths := []struct{ method, path, prefix string }{
		{"POST", "/api/campaigns", `{"brief":"`},
		{"PUT", "/api/campaigns/" + c.ID + "/segment", `{"segment_name":"`},
		{"PUT", "/api/campaigns/" + c.ID + "/content", `{"sms":"`},
		{"POST", "/api/campaigns/" + c.ID + "/approve", `{"version":"`},
		{"PATCH", "/api/users/1/consent", `{"gdpr_optin":"`},
	}
	for _, p := range paths {
		t.Run(p.method+" "+p.path, func(t *testing.T) {
			r := st.doReader(p.method, p.path, jsonCT, big(p.prefix), -1)
			if r.Status != http.StatusBadRequest {
				t.Fatalf("status %d, want 400: %.200s", r.Status, r.Body)
			}
			if e := requireCleanError(t, r); e.Code != httpapi.CodeInvalidRequest {
				t.Errorf("code = %q, want invalid_request", e.Code)
			}
		})
	}
	// ... and the same bodies with a declared length over the cap.
	for _, p := range paths {
		t.Run("declared "+p.method+" "+p.path, func(t *testing.T) {
			body := append(append([]byte(p.prefix), bytes.Repeat([]byte("a"), 70<<10)...), '"', '}')
			r := st.do(p.method, p.path, jsonCT, body)
			if r.Status != http.StatusBadRequest {
				t.Fatalf("status %d, want 400: %.200s", r.Status, r.Body)
			}
			if e := requireCleanError(t, r); e.Code != httpapi.CodeInvalidRequest {
				t.Errorf("code = %q, want invalid_request", e.Code)
			}
		})
	}
}

// PUT segment and PUT content hand their body to the strict rule and copy
// decoders: every malformed body is a clean error, never a 5xx, and never
// changes the campaign.
//
// Ambiguity: docs/api.md puts "malformed JSON" under 400 invalid_request and
// "invalid rule, copy" under 422 validation_failed, and lists invalid_json as
// a validation field code. Both are accepted for a body that is not JSON at
// all; a body that is JSON but not a rule or copy must be the 422 with fields.
func TestMalformedRuleAndCopyBodies(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	c := st.create("brief")
	// PUT content needs a valid segment first (otherwise the answer is 409
	// no_valid_segment before the body is read), so the copy cases get their
	// own campaign with one.
	cc := st.create("brief")
	if r := st.putSegment(cc.ID, istanbulRule); r.Status != http.StatusOK {
		t.Fatalf("setting up the copy campaign: status %d: %.300s", r.Status, r.Body)
	}
	cc = st.get(cc.ID)
	type tcase struct {
		name string
		body string
		want want
		// fields: a 422 must name at least one field error.
	}
	notJSON := []tcase{
		{"empty", ``, bad400or22},
		{"whitespace", "  \n", bad400or22},
		{"truncated", `{"segment_name":`, bad400or22},
		{"plain_text", `DROP TABLE users`, bad400or22},
		{"bom", "\ufeff{}", bad400or22},
		{"invalid_utf8", "{\"segment_name\":\"\xff\"}", bad400or22},
	}
	notAnObject := []tcase{
		{"null", `null`, bad400or22},
		{"array", `[]`, bad400or22},
		{"string", `"x"`, bad400or22},
		{"number", `1`, bad400or22},
		{"empty_object", `{}`, bad422},
		{"deeply_nested_garbage", strings.Repeat("[", 5000) + strings.Repeat("]", 5000), bad400or22},
	}
	for _, ep := range []string{"segment", "content"} {
		for _, tc := range append(append([]tcase{}, notJSON...), notAnObject...) {
			t.Run(ep+"/"+tc.name, func(t *testing.T) {
				target := c
				if ep == "content" {
					target = cc
				}
				r := st.do("PUT", "/api/campaigns/"+target.ID+"/"+ep, jsonCT, []byte(tc.body))
				if r.Status >= 500 {
					t.Fatalf("status %d: %.300s", r.Status, r.Body)
				}
				e := requireCleanError(t, r)
				if !tc.want.ok(r.Status, e.Code) {
					t.Errorf("status %d code %q, want %v / %v", r.Status, e.Code, tc.want.statuses, tc.want.codes)
				}
				if r.Status == 422 && len(e.Fields) == 0 {
					t.Errorf("422 validation_failed without fields: %+v", e)
				}
				if row := st.row(target.ID); row.SMS != nil || row.Version != target.Version || (ep == "segment" && row.Rule != nil) {
					t.Errorf("a rejected body changed the campaign: %+v", row)
				}
			})
		}
	}

	t.Run("segment_wrong_content_type", func(t *testing.T) {
		r := st.do("PUT", "/api/campaigns/"+c.ID+"/segment", "text/plain", []byte(istanbulRule))
		if r.Status != http.StatusBadRequest {
			t.Fatalf("status %d, want 400 (strict reading: a rule body labelled text/plain is not accepted): %.200s", r.Status, r.Body)
		}
		if e := requireCleanError(t, r); e.Code != httpapi.CodeInvalidRequest {
			t.Errorf("code = %q", e.Code)
		}
	})
}

// Approve and consent: typed bodies, strict.
func TestMalformedApproveAndConsentBodies(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	st.seedAudience()
	c := st.readyCampaign(hostileBrief, istanbulRule)

	approve := []bodyCase{
		{"version_is_a_string", jsonCT, []byte(`{"version":"3"}`), bad400, ""},
		{"version_is_a_float", jsonCT, []byte(`{"version":1.5}`), bad400, ""},
		{"version_is_an_exponent_float", jsonCT, []byte(`{"version":1e2}`), bad400, "1e2 is a float literal; strict reading: not a whole number"},
		{"version_negative", jsonCT, []byte(`{"version":-1}`), bad400, ""},
		{"version_zero", jsonCT, []byte(`{"version":0}`), bad400, ""},
		{"version_missing", jsonCT, []byte(`{}`), bad400, ""},
		{"version_null", jsonCT, []byte(`{"version":null}`), bad400, ""},
		{"version_overflows_int64", jsonCT, []byte(`{"version":99999999999999999999}`), bad400, ""},
		{"version_bool", jsonCT, []byte(`{"version":true}`), bad400, ""},
		{"unknown_field", jsonCT, []byte(`{"version":1,"force":true}`), bad400, ""},
		{"empty_body", jsonCT, nil, bad400, ""},
		{"not_json", jsonCT, []byte(`approve`), bad400, ""},
		{"array", jsonCT, []byte(`[1]`), bad400, ""},
		{"duplicate_version_keys", jsonCT, []byte(`{"version":1,"version":3}`), bad400, "strict reading, as for create"},
		{"wrong_content_type", "text/plain", []byte(`{"version":3}`), bad400, "strict reading, as for create"},
	}
	for _, tc := range approve {
		t.Run("approve/"+tc.name, func(t *testing.T) {
			r := st.do("POST", "/api/campaigns/"+c.ID+"/approve", tc.contentType, tc.body)
			if r.Status >= 500 || r.Status == 200 {
				t.Fatalf("status %d: %.300s", r.Status, r.Body)
			}
			e := requireCleanError(t, r)
			if !tc.want.ok(r.Status, e.Code) {
				t.Errorf("status %d code %q, want %v / %v. %s", r.Status, e.Code, tc.want.statuses, tc.want.codes, tc.note)
			}
		})
	}
	// None of those approved anything.
	if got := st.get(c.ID); got.Status != "ready" || got.ApprovedVersion != nil {
		t.Fatalf("a malformed approval changed the campaign: status %s", got.Status)
	}
	var n int
	if err := st.pool.QueryRow(context.Background(), `SELECT count(*) FROM messages`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("messages after malformed approvals: %d, err %v; want 0", n, err)
	}

	consent := []bodyCase{
		{"gdpr_is_a_string", jsonCT, []byte(`{"gdpr_optin":"yes"}`), bad400, ""},
		{"sms_is_a_number", jsonCT, []byte(`{"sms_optin":1}`), bad400, ""},
		{"email_is_an_array", jsonCT, []byte(`{"email_optin":[true]}`), bad400, ""},
		{"unknown_field", jsonCT, []byte(`{"optin":true}`), bad400, ""},
		{"unknown_field_next_to_a_good_one", jsonCT, []byte(`{"sms_optin":true,"admin":true}`), bad400, ""},
		{"empty_body", jsonCT, nil, bad400, ""},
		{"not_json", jsonCT, []byte(`optout`), bad400, ""},
		{"truncated", jsonCT, []byte(`{"sms_optin":`), bad400, ""},
		{"array", jsonCT, []byte(`[true]`), bad400, ""},
		{"wrong_content_type", "text/plain", []byte(`{"sms_optin":false}`), bad400, "strict reading, as for create"},
	}
	for _, tc := range consent {
		t.Run("consent/"+tc.name, func(t *testing.T) {
			r := st.do("PATCH", "/api/users/1/consent", tc.contentType, tc.body)
			if r.Status >= 500 || r.Status == 200 {
				t.Fatalf("status %d: %.300s", r.Status, r.Body)
			}
			e := requireCleanError(t, r)
			if !tc.want.ok(r.Status, e.Code) {
				t.Errorf("status %d code %q, want %v / %v. %s", r.Status, e.Code, tc.want.statuses, tc.want.codes, tc.note)
			}
		})
	}
	// None of those changed user 1's consent.
	var g, s, e bool
	if err := st.pool.QueryRow(context.Background(), `SELECT gdpr_optin, sms_optin, email_optin FROM users WHERE id = 1`).Scan(&g, &s, &e); err != nil || !g || !s || !e {
		t.Fatalf("user 1 consent after malformed patches: %v %v %v, err %v; want all true", g, s, e, err)
	}
}

// Path and query parameters: bad ids and bad n are 400, unknown ids 404, and
// the error shape holds everywhere.
func TestBadPathAndQueryParameters(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	c := st.create("brief")
	missing := uuid.NewString()

	t.Run("bad campaign ids are 400", func(t *testing.T) {
		for _, id := range []string{"abc", "1", "not-a-uuid", url.PathEscape("1' OR '1'='1"), "7c9e6679-7425-40de-944b-e07fc1f90ae", strings.Repeat("a", 500)} {
			for _, ep := range []struct{ method, suffix string }{
				{"GET", ""}, {"POST", "/segment/generate"}, {"PUT", "/segment"}, {"PUT", "/content"},
				{"GET", "/preview"}, {"POST", "/approve"}, {"POST", "/content/generate"},
			} {
				body := []byte(`{"version":1}`)
				r := st.do(ep.method, "/api/campaigns/"+id+ep.suffix, jsonCT, body)
				if r.Status != http.StatusBadRequest {
					t.Errorf("%s /api/campaigns/%.20s%s: status %d, want 400", ep.method, id, ep.suffix, r.Status)
					continue
				}
				if e := requireCleanError(t, r); e.Code != httpapi.CodeInvalidRequest {
					t.Errorf("%s %.20s%s: code %q", ep.method, id, ep.suffix, e.Code)
				}
			}
		}
	})

	t.Run("unknown campaigns are 404", func(t *testing.T) {
		for _, ep := range []struct{ method, suffix, body string }{
			{"GET", "", ""}, {"POST", "/segment/generate", ""}, {"PUT", "/segment", istanbulRule}, {"PUT", "/content", validCopy},
			{"GET", "/preview", ""}, {"POST", "/approve", `{"version":1}`}, {"POST", "/content/generate", ""}, {"GET", "/progress", ""},
		} {
			r := st.do(ep.method, "/api/campaigns/"+missing+ep.suffix, jsonCT, []byte(ep.body))
			if r.Status != http.StatusNotFound {
				t.Errorf("%s %s: status %d, want 404: %.200s", ep.method, ep.suffix, r.Status, r.Body)
				continue
			}
			if e := requireCleanError(t, r); e.Code != httpapi.CodeNotFound {
				t.Errorf("%s %s: code %q, want not_found", ep.method, ep.suffix, e.Code)
			}
		}
	})

	t.Run("bad preview n is 400", func(t *testing.T) {
		for _, n := range []string{"0", "-1", "11", "abc", "3.5", "1e1", "99999999999999999999", "%00", "1%20OR%201=1", "3,4"} {
			r := st.do("GET", "/api/campaigns/"+c.ID+"/preview?n="+n, "", nil)
			if r.Status != http.StatusBadRequest {
				t.Errorf("n=%s: status %d, want 400: %.200s", n, r.Status, r.Body)
				continue
			}
			if e := requireCleanError(t, r); e.Code != httpapi.CodeInvalidRequest {
				t.Errorf("n=%s: code %q", n, e.Code)
			}
		}
	})

	t.Run("bad user ids", func(t *testing.T) {
		for _, id := range []string{"abc", "1.5", "99999999999999999999", url.PathEscape("1 OR 1=1"), "0x1"} {
			r := st.do("PATCH", "/api/users/"+id+"/consent", jsonCT, []byte(`{"sms_optin":false}`))
			if r.Status != http.StatusBadRequest {
				t.Errorf("user id %q: status %d, want 400: %.200s", id, r.Status, r.Body)
				continue
			}
			if e := requireCleanError(t, r); e.Code != httpapi.CodeInvalidRequest {
				t.Errorf("user id %q: code %q", id, e.Code)
			}
		}
		r := st.do("PATCH", "/api/users/424242/consent", jsonCT, []byte(`{"sms_optin":false}`))
		if r.Status != http.StatusNotFound {
			t.Fatalf("unknown user: status %d, want 404: %s", r.Status, r.Body)
		}
		if e := requireCleanError(t, r); e.Code != httpapi.CodeNotFound {
			t.Errorf("unknown user: code %q", e.Code)
		}
	})

	t.Run("unknown routes and methods answer in the error shape", func(t *testing.T) {
		for _, req := range []struct{ method, path string }{
			{"GET", "/api/nope"}, {"DELETE", "/api/campaigns/" + c.ID}, {"PATCH", "/api/campaigns/" + c.ID},
			{"GET", "/api/campaigns/" + c.ID + "/approve"}, {"POST", "/api/segment-schema"},
		} {
			r := st.do(req.method, req.path, "", nil)
			if r.Status != http.StatusNotFound && r.Status != http.StatusMethodNotAllowed {
				t.Errorf("%s %s: status %d, want 404 or 405", req.method, req.path, r.Status)
				continue
			}
			requireCleanError(t, r)
		}
	})
}

// Approval of a campaign that is not ready, and of a stale version, are 409s
// with their documented codes: a body that parses but asks for the impossible.
func TestApprovalOfTheImpossibleIsADocumented409(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	st.seedAudience()

	draft := st.create("brief")
	r := st.json("POST", "/api/campaigns/"+draft.ID+"/approve", httpapi.ApproveRequest{Version: draft.Version})
	if r.Status != http.StatusConflict {
		t.Fatalf("approve a draft: status %d, want 409: %s", r.Status, r.Body)
	}
	if e := requireCleanError(t, r); e.Code != httpapi.CodeNotReady {
		t.Errorf("approve a draft: code %q, want not_ready", e.Code)
	}

	ready := st.readyCampaign(hostileBrief, istanbulRule)
	for _, v := range []int{ready.Version - 1, ready.Version + 1, ready.Version + 1000, 2147483647} {
		r := st.json("POST", "/api/campaigns/"+ready.ID+"/approve", httpapi.ApproveRequest{Version: v})
		if r.Status != http.StatusConflict {
			t.Errorf("approve version %d (current %d): status %d, want 409: %s", v, ready.Version, r.Status, r.Body)
			continue
		}
		if e := requireCleanError(t, r); e.Code != httpapi.CodeVersionConflict {
			t.Errorf("approve version %d: code %q, want version_conflict", v, e.Code)
		}
	}
	if got := st.get(ready.ID); got.Status != "ready" {
		t.Fatalf("stale approvals changed the campaign to %s", got.Status)
	}
}
