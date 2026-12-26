package httpobs_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/IQVO/product-content/internal/adapters/httpobs"
)

func TestUseObservabilityLeavesProbesOutOfSpansAndLogs(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
	t.Cleanup(func() { otel.SetTracerProvider(previous) })

	var logs bytes.Buffer
	r := chi.NewRouter()
	httpobs.UseObservability(r, r, "test", slog.New(slog.NewJSONHandler(&logs, nil)))
	ok := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }
	r.Get("/healthz", ok)
	r.Get("/readyz", ok)
	r.Get("/things/{id}", ok)

	for _, path := range []string{"/healthz", "/readyz", "/things/1"} {
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}

	spans := recorder.Ended()
	if len(spans) != 1 || !strings.Contains(spans[0].Name(), "/things/{id}") {
		t.Fatalf("want one span for the route only, got %d", len(spans))
	}
	if got := strings.Count(logs.String(), `"http request"`); got != 1 {
		t.Fatalf("want one request log line, got %d: %s", got, logs.String())
	}
}
