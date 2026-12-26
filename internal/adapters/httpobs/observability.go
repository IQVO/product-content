package httpobs

import (
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/riandyrn/otelchi"
	otelchimetric "github.com/riandyrn/otelchi/metric"
)

// UseObservability installs the fleet's standard HTTP chain on r, in this
// order: RequestID, otelchi span, request-duration and active-request metrics,
// request log, panic recovery. The probe paths are kept out of spans, metrics
// and logs. Call it before registering routes; telemetry.Setup must have run
// (otelchimetric binds the global MeterProvider at construction).
func UseObservability(r chi.Router, routes chi.Routes, serviceName string, logger *slog.Logger) {
	metricCfg := otelchimetric.NewBaseConfig(serviceName)
	r.Use(
		middleware.RequestID,
		otelchi.Middleware(serviceName, otelchi.WithChiRoutes(routes),
			otelchi.WithFilter(func(r *http.Request) bool { return !isProbe(r) })),
		skipProbes(otelchimetric.NewServerRequestDuration(metricCfg)),
		skipProbes(otelchimetric.NewServerActiveRequests(metricCfg)),
		RequestLogger(logger),
		middleware.Recoverer,
	)
}

// isProbe reports whether r is a kubelet probe.
func isProbe(r *http.Request) bool { return quietPaths[r.URL.Path] }

// skipProbes applies mw to every request except the probe paths.
func skipProbes(mw func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		wrapped := mw(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isProbe(r) {
				next.ServeHTTP(w, r)
				return
			}
			wrapped.ServeHTTP(w, r)
		})
	}
}
