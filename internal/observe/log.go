// Package observe is million-chat's Prometheus metrics and JSON logging
// (design §9.3). Logs and metrics carry internal ids only: no username,
// Instagram user id, token or message text.
package observe

import (
	"io"
	"log/slog"
)

// NewLogger writes JSON log lines to w. Callers add comment_id and run_id
// attributes wherever those ids are in scope.
func NewLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, nil))
}
