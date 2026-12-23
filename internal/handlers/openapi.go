package handlers

import (
	"net/http"
	"reflect"

	"cmd-api/internal/cid"
	"cmd-api/internal/openapi"
)

// DocsRoutes are the documentation routes (the Swagger UI on the root
// routes included), left out of the spec.
var DocsRoutes = map[string]bool{"/": true, "/v1": true, "/v1/": true, "/openapi.json": true, "/favicon.ico": true, "/favicon.png": true}

// CIDParam / CIDHeader document the correlation id handled by the cid middleware.
var (
	CIDParam  = openapi.Param{Name: cid.Header, Description: "Optional correlation id, generated when absent and echoed in the response"}
	CIDHeader = map[string]openapi.Header{cid.Header: {Description: "Correlation id of the request (also in the logs, traces and Discord notices)", Schema: &openapi.Schema{Type: "string"}}}
)

// PromText documents the Prometheus text exposition.
type PromText string

// WithV1 returns the routes followed by the same routes prefixed with /v1:
// every endpoint answers with or without the /v1 prefix.
func WithV1(routes ...string) []string {
	all := append([]string{}, routes...)
	for _, r := range routes {
		all = append(all, "/v1"+r)
	}
	return all
}

// Route groups, the same as the Flask resources, with and without /v1.
var (
	RootRoutes     = []string{"/", "/v1", "/v1/"} // the Swagger UI, like storage-bridge (the healthcheck is /health)
	HealthRoutes   = WithV1("/health", "/health/")
	CmdRoutes      = WithV1("/cmd", "/cmd-api", "/cmd/", "/cmd-api/")
	AsyncCmdRoutes = WithV1("/cmd/async", "/cmd-api/async", "/cmd/async/", "/cmd-api/async/")
	ManifestRoutes = WithV1("/manifest", "/manifest/")
	MetricsRoutes  = WithV1("/metrics")
	MCPRoutes      = WithV1("/ai/mcp")
)

var (
	refusal      = openapi.ErrorDoc{Status: "403", Description: "API_CMD isn't defined, ENABLE_ARGV isn't \"enabled\" or argv doesn't match REGEXP_ARGV (or contains a forbidden character: ' \" & ; | \\ $)", Body: reflect.TypeFor[Failure]()}
	badArgv      = openapi.ErrorDoc{Status: "400", Description: "argv is missing or empty (bad_request)", Body: reflect.TypeFor[Failure]()}
	unauthorized = openapi.ErrorDoc{Status: "401", Description: "CMD_API_KEY is set and the X-Api-Key header is missing or wrong", Body: reflect.TypeFor[Failure]()}
	apiKeyParam  = openapi.Param{Name: APIKeyHeader, Description: "The API key, required when the instance sets CMD_API_KEY"}
	failed       = openapi.ErrorDoc{Status: "500", Description: "The command exited with a non zero status (generic reason + cid, the output is in the logs)", Body: reflect.TypeFor[Failure]()}
)

// EndpointDocs maps "METHOD /route" to its tag and bodies; every route is
// listed (a test checks it).
func EndpointDocs() map[string]openapi.EndpointDoc {
	health := openapi.EndpointDoc{Tag: "Health", Summary: "Healthcheck", Answer: reflect.TypeFor[Health](), AnswerDescription: "The API is alive"}
	manifest := openapi.EndpointDoc{
		Tag:                "Manifest",
		Summary:            "Version of the deployed image",
		Answer:             reflect.TypeFor[ManifestDoc](),
		AnswerDescription:  "The manifest.json content (version, sha, arch)",
		Failure:            reflect.TypeFor[Failure](),
		FailureDescription: "The manifest file can't be read (generic reason + cid)",
		FailureStatus:      "500",
	}
	prom := openapi.EndpointDoc{
		Tag:               "Metrics",
		Summary:           "Prometheus metrics",
		Answer:            reflect.TypeFor[PromText](),
		AnswerDescription: "Prometheus text exposition: HTTP requests, command invocations and durations, running async commands, Go runtime",
		AnswerContentType: "text/plain",
	}
	getCmd := openapi.EndpointDoc{
		Tag: "Command", Summary: "Run API_CMD and get its output",
		Answer: reflect.TypeFor[CmdResult](), AnswerDescription: "The command ran, details is its standard output",
		Header: []openapi.Param{apiKeyParam}, Errors: []openapi.ErrorDoc{unauthorized, refusal, failed},
	}
	postCmd := openapi.EndpointDoc{
		Tag: "Command", Summary: "Run API_CMD followed by argv and get its output",
		Body:   reflect.TypeFor[CmdRequest](),
		Answer: reflect.TypeFor[CmdResult](), AnswerDescription: "The command ran, details is its standard output",
		Header: []openapi.Param{apiKeyParam}, Errors: []openapi.ErrorDoc{badArgv, unauthorized, refusal, failed},
	}
	getAsync := openapi.EndpointDoc{
		Tag: "Async command", Summary: "Run API_CMD in the background",
		Answer: reflect.TypeFor[AsyncResult](), AnswerDescription: "The command was started, its output goes to the logs",
		Header: []openapi.Param{apiKeyParam}, Errors: []openapi.ErrorDoc{unauthorized, refusal},
	}
	postAsync := openapi.EndpointDoc{
		Tag: "Async command", Summary: "Run API_CMD followed by argv in the background",
		Body:   reflect.TypeFor[CmdRequest](),
		Answer: reflect.TypeFor[AsyncResult](), AnswerDescription: "The command was started, its output goes to the logs",
		Header: []openapi.Param{apiKeyParam}, Errors: []openapi.ErrorDoc{badArgv, unauthorized, refusal},
	}

	mcp := openapi.EndpointDoc{
		Tag: "MCP", Summary: "MCP server (JSON-RPC 2.0, streamable HTTP without session): the cmd_api_run tool (sync by default, async=true) and the skills",
		Body:   reflect.TypeFor[MCPRequestDoc](),
		Header: []openapi.Param{apiKeyParam, {Name: "Authorization", Description: "Bearer <API key>, an alternative to X-Api-Key for the MCP clients"}},
		Answer: reflect.TypeFor[MCPResponseDoc](), AnswerDescription: "The JSON-RPC answer (202 without body for a notification)",
		Errors: []openapi.ErrorDoc{unauthorized},
	}
	mcpNoStream := openapi.EndpointDoc{Tag: "MCP", Summary: "No server stream nor session: answers 405, use POST", Failure: reflect.TypeFor[MCPResponseDoc](), FailureStatus: "405"}

	docs := map[string]openapi.EndpointDoc{}
	for _, p := range MCPRoutes {
		docs["POST "+p] = mcp
		docs["GET "+p] = mcpNoStream
		docs["DELETE "+p] = mcpNoStream
	}
	for _, p := range HealthRoutes {
		docs["GET "+p] = health
	}
	for _, p := range ManifestRoutes {
		docs["GET "+p] = manifest
	}
	for _, p := range MetricsRoutes {
		docs["GET "+p] = prom
	}
	for _, p := range CmdRoutes {
		docs["GET "+p] = getCmd
		docs["POST "+p] = postCmd
	}
	for _, p := range AsyncCmdRoutes {
		docs["GET "+p] = getAsync
		docs["POST "+p] = postAsync
	}
	return docs
}

// NewOpenAPIHandler serves the spec, generated once at startup.
func NewOpenAPIHandler(spec openapi.Spec) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { WriteJSON(w, http.StatusOK, spec) }
}

const swaggerUIPage = `<!doctype html>
<html>
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <title>CMD API - Swagger UI</title>
  <link rel="icon" type="image/png" href="/favicon.png" />
  <link rel="stylesheet" href="https://unpkg.com/swagger-ui-dist@5/swagger-ui.css" />
  <style>
    /* Swagger UI limits every field to 175px on a narrow window. */
    .swagger-ui .filter .operation-filter-input { max-width: none }
  </style>
</head>
<body>
  <div id="swagger-ui"></div>
  <script src="https://unpkg.com/swagger-ui-dist@5/swagger-ui-bundle.js"></script>
  <script>
    // Keeps the endpoints whose section, method, path or summary has every word, whatever
    // the case. A word of one or two letters is only looked for at the beginning of the
    // others: "ai" finds the AI section, not the emails.
    const opsFilter = (sections, phrase) => {
      const words = phrase.toLowerCase().split(/\s+/).filter(Boolean);
      const has = (text, word) => word.length > 2
        ? text.includes(word)
        : text.split(/[^\p{L}\p{N}]+/u).some((w) => w.startsWith(word));
      return sections
        .map((section, name) => section.update("operations", (operations) => operations.filter((o) => {
          const text = [name, o.get("method"), o.get("path"), o.getIn(["operation", "summary"])].join(" ").toLowerCase();
          return words.every((word) => has(text, word));
        })))
        .filter((section) => section.get("operations").size > 0);
    };
    window.onload = () => {
      window.ui = SwaggerUIBundle({
        url: "/openapi.json",
        dom_id: "#swagger-ui",
        filter: true,
        plugins: [{ fn: { opsFilter } }],
        onComplete: () => {
          const search = document.querySelector(".operation-filter-input");
          if (search) search.placeholder = "Filter by section or endpoint";
        },
      });
    };
  </script>
</body>
</html>
`

// SwaggerUI serves the Swagger UI page (GET /, /v1, /v1/) pointed at /openapi.json.
func SwaggerUI(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(swaggerUIPage))
}
