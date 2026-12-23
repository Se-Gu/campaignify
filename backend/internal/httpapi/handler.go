package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/Se-Gu/campaignify/backend/internal/campaign"
)

// MaxBodyBytes caps every request body: 64 KiB. The largest legitimate body
// is an edited copy (an email body is at most 2000 characters), so this is
// generous, and a client cannot make the server buffer megabytes. An
// oversized body is a 400 invalid_request (docs/api.md lists no 413).
const MaxBodyBytes = 64 << 10

// Options tune the handler. Zero values take the contract's defaults.
type Options struct {
	KeepaliveInterval time.Duration // default KeepaliveInterval
	ProgressInterval  time.Duration // default ProgressInterval
}

type handler struct {
	svc            campaign.Service
	log            *slog.Logger
	keepaliveEvery time.Duration
	poll           time.Duration
}

// New returns the /api handler. Mount it next to platform.MountHealth:
//
//	mux := http.NewServeMux()
//	platform.MountHealth(mux, checks...)
//	mux.Handle("/api/", httpapi.New(svc, log, httpapi.Options{}))
//
// Handlers only decode, call svc and encode; they hold no business logic.
func New(svc campaign.Service, log *slog.Logger, opts Options) http.Handler {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	h := &handler{svc: svc, log: log, keepaliveEvery: opts.KeepaliveInterval, poll: opts.ProgressInterval}
	if h.keepaliveEvery <= 0 {
		h.keepaliveEvery = KeepaliveInterval
	}
	if h.poll <= 0 {
		h.poll = ProgressInterval
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/segment-schema", h.segmentSchema)
	mux.HandleFunc("GET /api/campaigns", h.list)
	mux.HandleFunc("POST /api/campaigns", h.create)
	mux.HandleFunc("GET /api/campaigns/{id}", h.get)
	mux.HandleFunc("POST /api/campaigns/{id}/segment/generate", h.generateSegment)
	mux.HandleFunc("PUT /api/campaigns/{id}/segment", h.updateSegment)
	mux.HandleFunc("POST /api/campaigns/{id}/content/generate", h.generateContent)
	mux.HandleFunc("PUT /api/campaigns/{id}/content", h.updateContent)
	mux.HandleFunc("GET /api/campaigns/{id}/preview", h.preview)
	mux.HandleFunc("POST /api/campaigns/{id}/approve", h.approve)
	mux.HandleFunc("GET /api/campaigns/{id}/progress", h.progress)
	mux.HandleFunc("PATCH /api/users/{id}/consent", h.setConsent)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: ErrorBody{Code: CodeNotFound, Message: "no such endpoint"}})
	})
	return limitBodies(mux)
}

// limitBodies rejects, before any handler runs, a request that declares a
// body over MaxBodyBytes, and a request with a body that is not labelled
// application/json (D26). The second closes cross-site form posts: a page
// on another site can send text/plain or a form without a CORS preflight,
// but not application/json. A body of unknown length (chunked) is capped
// where it is read, by decode and rawBody.
func limitBodies(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > MaxBodyBytes {
			w.Header().Set("Connection", "close") // the unread body is not drained
			writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: ErrorBody{Code: CodeInvalidRequest,
				Message: fmt.Sprintf("the request body is over %d bytes", MaxBodyBytes)}})
			return
		}
		if r.ContentLength != 0 && !isJSON(r.Header.Get("Content-Type")) {
			w.Header().Set("Connection", "close")
			writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: ErrorBody{Code: CodeInvalidRequest,
				Message: "a request body must be sent as Content-Type: application/json"}})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// isJSON reports whether a Content-Type header names application/json,
// with or without parameters such as charset.
func isJSON(contentType string) bool {
	mt, _, err := mime.ParseMediaType(contentType)
	return err == nil && mt == "application/json"
}

func (h *handler) segmentSchema(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, SegmentSchemaResponse(h.svc.SegmentSchema()))
}

func (h *handler) list(w http.ResponseWriter, r *http.Request) {
	sums, err := h.svc.List(r.Context())
	if err != nil {
		h.fail(w, r, err, ctxOther)
		return
	}
	resp := CampaignListResponse{Campaigns: make([]CampaignSummary, 0, len(sums))}
	for _, s := range sums {
		resp.Campaigns = append(resp.Campaigns, summaryDTO(s))
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *handler) create(w http.ResponseWriter, r *http.Request) {
	var req CreateCampaignRequest
	if !h.decode(w, r, &req) {
		return
	}
	c, err := h.svc.Create(r.Context(), req.Brief)
	if err != nil {
		h.fail(w, r, err, ctxBrief)
		return
	}
	writeJSON(w, http.StatusCreated, campaignDTO(c))
}

func (h *handler) get(w http.ResponseWriter, r *http.Request) {
	id, ok := h.campaignID(w, r)
	if !ok {
		return
	}
	c, err := h.svc.Get(r.Context(), id)
	if err != nil {
		h.fail(w, r, err, ctxOther)
		return
	}
	writeJSON(w, http.StatusOK, campaignDTO(c))
}

func (h *handler) generateSegment(w http.ResponseWriter, r *http.Request) {
	id, ok := h.campaignID(w, r)
	if !ok {
		return
	}
	c, err := h.svc.GenerateSegment(r.Context(), id)
	if err != nil {
		h.fail(w, r, err, ctxSegment)
		return
	}
	writeJSON(w, http.StatusOK, campaignDTO(c))
}

// updateSegment hands the body to the service undecoded: the segment's own
// strict decoder reports problems as field errors (422), not as 400.
func (h *handler) updateSegment(w http.ResponseWriter, r *http.Request) {
	id, ok := h.campaignID(w, r)
	if !ok {
		return
	}
	raw, ok := h.rawBody(w, r)
	if !ok {
		return
	}
	c, err := h.svc.UpdateSegment(r.Context(), id, raw)
	if err != nil {
		h.fail(w, r, err, ctxSegment)
		return
	}
	writeJSON(w, http.StatusOK, campaignDTO(c))
}

// updateContent is updateSegment's counterpart for the copy.
func (h *handler) updateContent(w http.ResponseWriter, r *http.Request) {
	id, ok := h.campaignID(w, r)
	if !ok {
		return
	}
	raw, ok := h.rawBody(w, r)
	if !ok {
		return
	}
	c, err := h.svc.UpdateContent(r.Context(), id, raw)
	if err != nil {
		h.fail(w, r, err, ctxContent)
		return
	}
	writeJSON(w, http.StatusOK, campaignDTO(c))
}

// DefaultPreviewSamples is how many recipients a preview renders without ?n=.
const DefaultPreviewSamples = 3

func (h *handler) preview(w http.ResponseWriter, r *http.Request) {
	id, ok := h.campaignID(w, r)
	if !ok {
		return
	}
	n := DefaultPreviewSamples
	if q := r.URL.Query().Get("n"); q != "" {
		v, err := strconv.Atoi(q)
		if err != nil || v < 1 || v > campaign.MaxPreviewSamples {
			writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: ErrorBody{Code: CodeInvalidRequest,
				Message: fmt.Sprintf("n must be a whole number from 1 to %d", campaign.MaxPreviewSamples)}})
			return
		}
		n = v
	}
	p, err := h.svc.Preview(r.Context(), id, n)
	if err != nil {
		h.fail(w, r, err, ctxOther)
		return
	}
	writeJSON(w, http.StatusOK, previewDTO(p))
}

func (h *handler) setConsent(w http.ResponseWriter, r *http.Request) {
	userID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: ErrorBody{
			Code: CodeInvalidRequest, Message: "the user id is not a whole number"}})
		return
	}
	var req ConsentRequest
	if !h.decode(w, r, &req) {
		return
	}
	c, err := h.svc.SetConsent(r.Context(), userID, campaign.ConsentPatch{
		GDPR: req.GDPROptin, SMS: req.SMSOptin, Email: req.EmailOptin,
	})
	if err != nil {
		h.fail(w, r, err, ctxOther)
		return
	}
	writeJSON(w, http.StatusOK, consentDTO(c))
}

func (h *handler) approve(w http.ResponseWriter, r *http.Request) {
	id, ok := h.campaignID(w, r)
	if !ok {
		return
	}
	var req ApproveRequest
	if !h.decode(w, r, &req) {
		return
	}
	if req.Version < 1 {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: ErrorBody{
			Code: CodeInvalidRequest, Message: "version must be the positive campaign version you reviewed"}})
		return
	}
	res, err := h.svc.Approve(r.Context(), id, req.Version)
	if err != nil {
		h.fail(w, r, err, ctxOther)
		return
	}
	writeJSON(w, http.StatusOK, approveDTO(res))
}

// --- request helpers ----------------------------------------------------------

func (h *handler) campaignID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: ErrorBody{
			Code: CodeInvalidRequest, Message: "the campaign id is not a valid UUID"}})
		return uuid.UUID{}, false
	}
	return id, true
}

// rawBody reads a size-capped body for the service to decode itself. JSON
// is UTF-8 (RFC 8259), and encoding/json would silently turn invalid bytes
// into U+FFFD, so a body that is not valid UTF-8 is a 400 here.
func (h *handler) rawBody(w http.ResponseWriter, r *http.Request) (json.RawMessage, bool) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBodyBytes))
	if err == nil {
		if !utf8.Valid(raw) {
			writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: ErrorBody{Code: CodeInvalidRequest,
				Message: "the request body is not valid UTF-8"}})
			return nil, false
		}
		return raw, true
	}
	msg := "the request body could not be read"
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		msg = fmt.Sprintf("the request body is over %d bytes", MaxBodyBytes)
	}
	writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: ErrorBody{Code: CodeInvalidRequest, Message: msg}})
	return nil, false
}

// decode reads a JSON body strictly: unknown fields, trailing data and
// oversized bodies are a 400 invalid_request.
func (h *handler) decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	raw, ok := h.rawBody(w, r) // size cap and UTF-8
	if !ok {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	err := dec.Decode(dst)
	if err == nil {
		if _, terr := dec.Token(); terr != io.EOF {
			err = errors.New("unexpected data after the JSON value")
		}
	}
	if err == nil {
		return true
	}
	msg := "the request body is not valid JSON"
	var (
		syntax  *json.SyntaxError
		maxErr  *http.MaxBytesError
		typeErr *json.UnmarshalTypeError
	)
	switch {
	case errors.As(err, &maxErr):
		msg = fmt.Sprintf("the request body is over %d bytes", MaxBodyBytes)
	case errors.As(err, &typeErr):
		msg = fmt.Sprintf("the request body has the wrong type for %q", typeErr.Field)
	case errors.As(err, &syntax), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		// keep the default message
	default:
		// json reports unknown fields as `json: unknown field "x"`.
		msg = "the request body is invalid: " + err.Error()
	}
	writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: ErrorBody{Code: CodeInvalidRequest, Message: msg}})
	return false
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"code":"internal","message":"internal error"}}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
