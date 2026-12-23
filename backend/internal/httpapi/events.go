package httpapi

import (
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// SSE event names. Each event is written as
//
//	event: <name>
//	data: <one line of JSON>
//
// followed by a blank line. Streams also carry ": keepalive" comment lines
// every KeepaliveInterval, because the model can think for a while before
// the first delta and proxies close idle connections.
//
// Content generation: POST /api/campaigns/{id}/content/generate answers with
// a JSON error (404, 409) before the stream starts, or 200 and a stream of
// zero or more content.delta and content.reset events, then exactly one of
// content.done or content.error, then the end of the response.
//
// Progress: GET /api/campaigns/{id}/progress (EventSource) sends a progress
// event at once and then every ProgressInterval when the snapshot changed.
// After the snapshot whose status is completed it sends progress.end and
// closes; the client must close its EventSource on progress.end, or the
// browser reconnects.
const (
	EventContentDelta = "content.delta" // ContentDeltaEvent
	EventContentReset = "content.reset" // ContentResetEvent
	EventContentDone  = "content.done"  // ContentDoneEvent
	EventContentError = "content.error" // ErrorBody
	EventProgress     = "progress"      // ProgressResponse
	EventProgressEnd  = "progress.end"  // {}
)

// Intervals.
const (
	KeepaliveInterval = 15 * time.Second
	ProgressInterval  = 500 * time.Millisecond
)

// ContentDeltaEvent appends Text to Field of the copy being streamed.
type ContentDeltaEvent struct {
	Attempt int    `json:"attempt"`
	Field   string `json:"field"` // sms|email_subject|email_body
	Text    string `json:"text"`
}

// ContentResetEvent discards everything streamed so far: the previous
// attempt was invalid for Errors, and Attempt (a repair) starts now.
type ContentResetEvent struct {
	Attempt int                     `json:"attempt"`
	Errors  []validation.FieldError `json:"errors"`
}

// ContentDoneEvent carries the campaign with its new, validated copy.
type ContentDoneEvent struct {
	Campaign CampaignResponse `json:"campaign"`
}
