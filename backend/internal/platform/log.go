package platform

import (
	"io"
	"log/slog"
)

// NewLogger returns a JSON logger tagged with the service name. Conventions:
// attach campaign_id, message_id and worker IDs as attributes; never log a
// recipient address, a brief's full text or the API key.
func NewLogger(w io.Writer, level slog.Level, service string) *slog.Logger {
	h := slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level})
	return slog.New(h).With(slog.String("service", service))
}
