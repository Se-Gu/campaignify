package httpapi

import (
	"net/http"
	"testing"

	"github.com/Se-Gu/campaignify/backend/internal/generation"
)

// An internal generation failure maps to the API's internal error, not to a
// model error, for both segment and content generation.
func TestInternalGenerationErrorIsA500(t *testing.T) {
	for _, ec := range []errContext{ctxSegment, ctxContent} {
		status, body := generationError(&generation.Error{Kind: generation.ErrInternal, Attempts: 1}, ec)
		if status != http.StatusInternalServerError || body.Code != CodeInternal {
			t.Errorf("context %v: got %d %q, want 500 %q", ec, status, body.Code, CodeInternal)
		}
	}
}
