package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/Se-Gu/campaignify/backend/internal/campaign"
	"github.com/Se-Gu/campaignify/backend/internal/generation"
	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// errContext says what a request was about, for the wording of validation
// and generation errors.
type errContext int

const (
	ctxOther   errContext = iota
	ctxBrief              // POST /api/campaigns
	ctxSegment            // segment generation or edit
	ctxContent            // copy generation or edit
)

// errorFor maps a service error to its status and body (docs/api.md,
// Errors). Anything unrecognised is a 500 whose details stay in the log.
func errorFor(err error, ec errContext) (int, ErrorBody) {
	var (
		verrs validation.Errors
		gerr  *generation.Error
	)
	switch {
	case errors.Is(err, campaign.ErrNotFound):
		// The service wraps ErrNotFound with the resource ("campaign not found").
		return http.StatusNotFound, ErrorBody{Code: CodeNotFound, Message: err.Error()}
	case errors.Is(err, campaign.ErrNoValidSegment):
		return http.StatusConflict, ErrorBody{Code: CodeNoValidSegment,
			Message: "generate or save a valid segment before generating copy"}
	case errors.Is(err, campaign.ErrNotEditable):
		return http.StatusConflict, ErrorBody{Code: CodeNotEditable, Message: campaign.ErrNotEditable.Error()}
	case errors.Is(err, campaign.ErrNotReady):
		// The service may add why (the validator's errors, or "no copy yet").
		return http.StatusConflict, ErrorBody{Code: CodeNotReady, Message: err.Error()}
	case errors.Is(err, campaign.ErrVersionConflict):
		// The service adds the reviewed and current versions to the message.
		return http.StatusConflict, ErrorBody{Code: CodeVersionConflict, Message: err.Error()}
	case errors.As(err, &verrs) && len(verrs) > 0:
		return http.StatusUnprocessableEntity, ErrorBody{Code: CodeValidationFailed,
			Message: validationMessage(ec), Fields: verrs}
	case errors.As(err, &gerr):
		return generationError(gerr, ec)
	default:
		return http.StatusInternalServerError, ErrorBody{Code: CodeInternal, Message: "internal error"}
	}
}

func validationMessage(ec errContext) string {
	switch ec {
	case ctxBrief:
		return "the brief is invalid"
	case ctxSegment:
		return "the segment rule is invalid"
	case ctxContent:
		return "the copy is invalid"
	default:
		return "the request is invalid"
	}
}

func generationError(g *generation.Error, ec errContext) (int, ErrorBody) {
	b := ErrorBody{Attempts: g.Attempts}
	switch g.Kind {
	case generation.ErrInvalidOutput:
		repairs := g.Attempts - 1
		noun := "attempts"
		if repairs == 1 {
			noun = "attempt"
		}
		b.Code = CodeGenerationFailed
		if ec == ctxContent {
			b.Message = fmt.Sprintf("the copy was still invalid after %d repair %s; edit it below", repairs, noun)
		} else {
			b.Message = fmt.Sprintf("the model's segment was still invalid after %d repair %s; edit it in the builder", repairs, noun)
		}
		b.Fields = g.Errors
		if len(g.LastOutput) > 0 {
			b.LastOutput = g.LastOutput
		}
		return http.StatusUnprocessableEntity, b
	case generation.ErrRefusal:
		b.Code, b.Message = CodeModelRefused, "the model declined this brief; rephrase it and try again"
		return http.StatusUnprocessableEntity, b
	case generation.ErrMaxTokens:
		b.Code, b.Message = CodeModelMaxTokens, "the model's output was cut off; try again"
		return http.StatusBadGateway, b
	case generation.ErrTimeout:
		b.Code, b.Message = CodeModelTimeout, "the model did not answer in time; try again"
		return http.StatusGatewayTimeout, b
	case generation.ErrInternal:
		b.Code, b.Message = CodeInternal, "something went wrong on our side; try again"
		return http.StatusInternalServerError, b
	default:
		b.Code, b.Message = CodeModelUnavailable, "the model is unavailable right now; try again"
		return http.StatusBadGateway, b
	}
}

// logError records what the response leaves out: the cause of a 500, and
// the underlying cause of a generation failure.
func (h *handler) logError(ctx context.Context, r *http.Request, err error, status int) {
	var gerr *generation.Error
	switch {
	case status >= 500 && !errors.As(err, &gerr):
		h.log.ErrorContext(ctx, "request failed", slog.String("method", r.Method),
			slog.String("path", r.URL.Path), slog.Any("err", err))
	case errors.As(err, &gerr):
		h.log.WarnContext(ctx, "generation failed", slog.String("path", r.URL.Path),
			slog.String("kind", string(gerr.Kind)), slog.Int("attempts", gerr.Attempts), slog.Any("err", gerr.Err))
	}
}

// fail writes err as a JSON error response.
func (h *handler) fail(w http.ResponseWriter, r *http.Request, err error, ec errContext) {
	status, body := errorFor(err, ec)
	h.logError(r.Context(), r, err, status)
	writeJSON(w, status, ErrorResponse{Error: body})
}
