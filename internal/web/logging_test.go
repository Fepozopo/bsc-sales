package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestRequestLogging verifies event selection and that only safe fields are
// recorded, including for preview reports and rejected Access assertions.
func TestRequestLogging(t *testing.T) {
	reports := NewPreviewHandler(testDB(t))
	auth, _ := testAccess(t, reports, nil)
	const private = "DO-NOT-LOG"
	failureMux := http.NewServeMux()
	failureMux.HandleFunc("GET /customers/{customer}", func(w http.ResponseWriter, r *http.Request) {
		serverError(w, "get_customer", errors.New("private database error: "+private))
	})

	for _, tc := range []struct {
		name, target, route, level string
		handler                    http.Handler
		slowAfter                  time.Duration
		status                     int
		details                    string
	}{
		{"quiet page", "/", "", "", reports, time.Hour, 200, ""},
		{"slow report", "/customers/" + private + "?address_q=" + private, "GET /customers/{customer}", "INFO",
			reports, 0, 404, `"slow":true`},
		{"server error", "/customers/" + private, "GET /customers/{customer}", "ERROR",
			failureMux, time.Hour, 500, `"operation":"get_customer"`},
		{"sign-in failure", "/invoices/" + private, "unmatched", "WARN",
			auth, time.Hour, 401, `"sign_in_failure":"invalid_access_assertion"`},
		{"download rejection", "/hot-sheet/download?product_line=" + private, "GET /hot-sheet/download", "INFO",
			reports, time.Hour, 404, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&output, nil))
			r := httptest.NewRequest(http.MethodGet, tc.target, nil)
			r.Header.Set(accessAssertion, private)
			r.AddCookie(&http.Cookie{Name: "CF_Authorization", Value: private})
			w := httptest.NewRecorder()
			WithRequestLogging(tc.handler, logger, tc.slowAfter).ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("HTTP status = %d, want %d: %s", w.Code, tc.status, w.Body)
			}
			if tc.level == "" {
				if output.Len() != 0 {
					t.Fatalf("unexpected request event: %s", &output)
				}
				return
			}
			if strings.Contains(output.String(), private) {
				t.Fatalf("private data in event: %s", &output)
			}
			if tc.details != "" && !strings.Contains(output.String(), tc.details) {
				t.Fatalf("event missing %s: %s", tc.details, &output)
			}
			verifyRequestEvent(t, &output, w, tc.route, tc.level)
		})
	}
}

// TestRequestLoggingConnectRedirect checks that the router's CONNECT redirect
// cannot turn the original path into a logged route.
func TestRequestLoggingConnectRedirect(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("CONNECT /customers/{customer}/{$}", func(w http.ResponseWriter, r *http.Request) {
		t.Error("expected the mux to redirect before calling the handler")
	})
	const private = "DO-NOT-LOG"
	r := httptest.NewRequest(http.MethodGet, "/customers/"+private, nil)
	r.Method = http.MethodConnect
	w := httptest.NewRecorder()
	var logs bytes.Buffer
	WithRequestLogging(mux, slog.New(slog.NewJSONHandler(&logs, nil)), 0).ServeHTTP(w, r)
	if w.Code != http.StatusTemporaryRedirect {
		t.Fatalf("CONNECT status = %d, want redirect", w.Code)
	}
	excludeText(t, logs.String(), private)
	verifyRequestEvent(t, &logs, w, "unmatched", "INFO")
}

// verifyRequestEvent checks that one JSON event describes the routed response
// and can be found by the request ID returned to the caller.
func verifyRequestEvent(t *testing.T, output *bytes.Buffer, w *httptest.ResponseRecorder, route, level string) {
	t.Helper()
	var event struct {
		Message   string `json:"msg"`
		RequestID string `json:"request_id"`
		Route     string `json:"route"`
		Status    int    `json:"status"`
		Level     string `json:"level"`
		Duration  *int64 `json:"duration_ms"`
	}
	if err := json.Unmarshal(output.Bytes(), &event); err != nil {
		t.Fatalf("decode single request event: %v; output %q", err, output)
	}
	if event.Message != "http_request" || event.RequestID == "" || event.RequestID != w.Header().Get("X-Request-ID") ||
		event.Route != route || event.Level != level || event.Status != w.Code || event.Duration == nil || *event.Duration < 0 {
		t.Fatalf("event = %s; want route %q, level %q, status %d, request ID %q and nonnegative duration",
			output, route, level, w.Code, w.Header().Get("X-Request-ID"))
	}
}
