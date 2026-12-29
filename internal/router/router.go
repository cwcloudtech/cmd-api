// Package router wires the chi routes, the same as the Flask ones:
//
// Every endpoint also answers with the /v1 prefix (i.e. /v1/health, /v1/cmd).
//
//	GET       /, /v1, /v1/                       Swagger UI for a browser (Accept: text/html), healthcheck otherwise
//	GET       /health, /health/                  healthcheck
//	GET, POST /cmd, /cmd-api (+ trailing slash)  synchronous command
//	GET, POST /cmd/async, /cmd-api/async (+ /)   asynchronous command
//	GET       /manifest, /manifest/              manifest.json
//	GET       /metrics                           Prometheus metrics
//	POST      /ai/mcp                            MCP server (GET, DELETE: 405)
//	GET       /openapi.json                      OpenAPI document (generated from this router)
//	GET       /favicon.ico, /favicon.png         documentation pages icon
//
// Every response carries the X-Cid correlation id.
package router

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/trace"

	"cmd-api/internal/cid"
	"cmd-api/internal/handlers"
	"cmd-api/internal/metrics"
	"cmd-api/internal/openapi"
)

// New builds the HTTP handler. prom serves the Prometheus exposition.
func New(prom http.Handler, version string) http.Handler {
	r := chi.NewRouter()
	r.Use(cid.Middleware, metrics.Middleware, recoverer, spanName)

	for _, p := range handlers.RootRoutes {
		r.Get(p, handlers.SwaggerUI)
	}
	for _, p := range handlers.HealthRoutes {
		r.Get(p, handlers.GetHealth)
	}
	// the command endpoints and the MCP server need X-Api-Key when
	// CMD_API_KEY is set
	r.Group(func(r chi.Router) {
		r.Use(handlers.RequireAPIKey)
		for _, p := range handlers.CmdRoutes {
			r.Get(p, handlers.GetCmd)
			r.Post(p, handlers.PostCmd)
		}
		for _, p := range handlers.AsyncCmdRoutes {
			r.Get(p, handlers.GetAsyncCmd)
			r.Post(p, handlers.PostAsyncCmd)
		}
	})
	mcp := handlers.NewMCPHandler(version)
	for _, p := range handlers.MCPRoutes {
		r.With(handlers.MCPBearerKey, handlers.RequireAPIKey).Post(p, mcp)
		r.Get(p, handlers.MCPNoStream)
		r.Delete(p, handlers.MCPNoStream)
	}
	for _, p := range handlers.ManifestRoutes {
		r.Get(p, handlers.Manifest)
	}
	for _, p := range handlers.MetricsRoutes {
		r.Get(p, prom.ServeHTTP)
	}

	r.NotFound(handlers.NotFound)
	r.MethodNotAllowed(handlers.MethodNotAllowed)

	spec := openapi.Generate(r, openapi.Info{
		Title:       "CMD API",
		Version:     version,
		Description: "Exposes a shell command (API_CMD) as a REST API: GET runs it, POST runs it with the argv of the body (when ENABLE_ARGV=enabled, checked against REGEXP_ARGV), synchronously or in the background.",
	}, handlers.EndpointDocs(), handlers.DocsRoutes, []openapi.Param{handlers.CIDParam}, handlers.CIDHeader)

	r.Get("/openapi.json", handlers.NewOpenAPIHandler(spec))
	r.Get("/favicon.ico", handlers.Favicon)
	r.Get("/favicon.png", handlers.Favicon)

	// otelhttp is applied outermost so the server span wraps the whole request.
	// The server name is fixed: by default it is the Host header, a series of the
	// metrics for each value a client sends.
	return otelhttp.NewHandler(r, "cmd-api", otelhttp.WithServerName("cmd-api"))
}

// recoverer turns a panic into a generic 500 (the cause is logged and
// notified with the cid, never returned).
func recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				if rec == http.ErrAbortHandler {
					panic(rec)
				}
				handlers.WriteError(w, req, http.StatusInternalServerError, "", errors.New(fmt.Sprint(rec)))
			}
		}()
		next.ServeHTTP(w, req)
	})
}

// spanName renames the otelhttp server span "METHOD /route" once chi
// resolved the route.
func spanName(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		next.ServeHTTP(w, req)
		if route := metrics.Route(req); route != "none" {
			trace.SpanFromContext(req.Context()).SetName(req.Method + " " + route)
		}
	})
}
