package main

import (
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/IQVO/product-content/internal/adapters/httpobs"
)

// newRouter wraps the MCP handler in a small chi router so the binary is
// deployable behind Kubernetes probes:
//
//   - GET /healthz  -> 200 {"status":"ok"} (open; liveness/readiness probes).
//   - /  and /mcp   -> the MCP Streamable HTTP handler. Both paths are served
//     so the fleet's *_MCP_ENDPOINT convention (".../mcp") and a root-mounted
//     endpoint (the gateway route rewrites /api/mcp/product-content to /) both
//     work.
//
// The middleware chain is httpobs.UseObservability, shared with the REST and
// A2A routers. telemetry.Setup must have run before this call.
//
// No auth middleware is ever added here.
func newRouter(mcpHandler http.Handler, logger *slog.Logger, serviceName string) http.Handler {
	r := chi.NewRouter()
	httpobs.UseObservability(r, r, serviceName, logger)
	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	r.Mount("/mcp", mcpHandler)
	r.Mount("/", mcpHandler)
	return r
}
