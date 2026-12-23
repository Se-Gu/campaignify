package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/Se-Gu/campaignify/backend/internal/campaign"
)

// MaxBodyBytes caps every request body.
const MaxBodyBytes = 1 << 20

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
	mux.HandleFunc("POST /api/campaigns/{id}/content/generate", h.generateContent)
	mux.HandleFunc("POST /api/campaigns/{id}/approve", h.approve)
	mux.HandleFunc("GET /api/campaigns/{id}/progress", h.progress)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: ErrorBody{Code: CodeNotFound, Message: "no such endpoint"}})
	})
	return mux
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

// decode reads a JSON body strictly: unknown fields, trailing data and
// oversized bodies are a 400 invalid_request.
func (h *handler) decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxBodyBytes))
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
