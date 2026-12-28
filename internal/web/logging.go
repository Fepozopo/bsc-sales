package web

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"modernc.org/sqlite"
)

// WithRequestLogging records failures, slow requests, and Hot Sheet download
// outcomes at the server boundary. Only registered route patterns and explicit
// diagnostic fields are logged; request URLs and error messages may be private.
func WithRequestLogging(next http.Handler, logger *slog.Logger, slowAfter time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		requestID := rand.Text()
		w.Header().Set("X-Request-ID", requestID)
		response := &loggedResponse{ResponseWriter: w}
		defer func() {
			failure := recover()
			if failure != nil && failure != http.ErrAbortHandler {
				// net/http normally prints the panic value, which can contain
				// private data. Preserve its connection-abort behavior.
				response.operation = "handler_panic"
				response.details = []slog.Attr{slog.String("panic_type", fmt.Sprintf("%T", failure))}
			}
			elapsed := time.Since(start)
			route := "unmatched"
			// ServeMux can put a request path in Pattern for CONNECT redirects.
			// Use patterns only for the methods the application serves.
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodPost:
				if r.Pattern != "" {
					route = r.Pattern
				}
			}
			status := response.status
			if status == 0 && failure == nil {
				status = http.StatusOK
			}
			slow := elapsed >= slowAfter
			level := slog.LevelInfo
			switch {
			case response.operation != "" || status >= http.StatusInternalServerError:
				level = slog.LevelError
			case response.signInFailure != "":
				level = slog.LevelWarn
			}
			if level != slog.LevelInfo || slow || route == hotSheetDownloadRoute {
				attrs := []slog.Attr{
					slog.String("request_id", requestID),
					slog.String("route", route),
					slog.Int64("duration_ms", elapsed.Milliseconds()),
				}
				if status != 0 {
					attrs = append(attrs, slog.Int("status", status))
				}
				if slow {
					attrs = append(attrs, slog.Bool("slow", true))
				}
				if failure != nil {
					attrs = append(attrs, slog.Bool("aborted", true))
				}
				if response.operation != "" {
					attrs = append(attrs, slog.String("operation", response.operation))
					attrs = append(attrs, response.details...)
				}
				if response.signInFailure != "" {
					attrs = append(attrs, slog.String("sign_in_failure", response.signInFailure))
				}
				logger.LogAttrs(r.Context(), level, "http_request", attrs...)
			}
			if failure != nil {
				panic(http.ErrAbortHandler)
			}
		}()
		next.ServeHTTP(response, r)
	})
}

// loggedResponse tracks the final HTTP status and any safe diagnostic fields
// contributed by the handler, including errors writing the response body.
type loggedResponse struct {
	http.ResponseWriter
	status        int
	operation     string
	details       []slog.Attr
	signInFailure string
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *loggedResponse) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// WriteHeader records the first final status and passes all headers through.
func (w *loggedResponse) WriteHeader(status int) {
	if w.status == 0 && (status >= 200 || status == http.StatusSwitchingProtocols) {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

// Write records the implicit success status and detects interrupted body writes.
func (w *loggedResponse) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(body)
	if err != nil {
		recordRequestError(w, "write_response", err)
	}
	return n, err
}

// recordRequestError attaches the first failed operation and safe error codes
// to the eventual request log. Error text can contain data or credentials.
func recordRequestError(w http.ResponseWriter, operation string, err error) {
	response, ok := w.(*loggedResponse)
	if !ok || response.operation != "" {
		return
	}
	response.operation = operation
	response.details = []slog.Attr{slog.String("error_type", fmt.Sprintf("%T", err))}
	var dbError *sqlite.Error
	switch {
	case errors.As(err, &dbError):
		// SQLite's numeric result code is safe even when its message contains data.
		response.details = append(response.details, slog.Int("sqlite_code", dbError.Code()))
	case errors.Is(err, context.Canceled):
		response.details = append(response.details, slog.String("error_kind", "canceled"))
	case errors.Is(err, context.DeadlineExceeded):
		response.details = append(response.details, slog.String("error_kind", "deadline"))
	}
}

// recordSignInFailure labels a rejected sign-in with a code chosen by the
// handler rather than a value supplied by the browser or Cloudflare.
func recordSignInFailure(w http.ResponseWriter, reason string) {
	if response, ok := w.(*loggedResponse); ok {
		response.signInFailure = reason
	}
}
