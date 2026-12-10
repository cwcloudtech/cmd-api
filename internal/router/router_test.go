package router

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cmd-api/internal/command"
	"cmd-api/internal/handlers"
	"cmd-api/internal/metrics"
	"cmd-api/internal/telemetry"
)

func newServer(t *testing.T) *httptest.Server {
	t.Helper()
	m, err := metrics.Setup(context.Background(), telemetry.Config{Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(m.Handler, "test"))
	t.Cleanup(srv.Close)
	return srv
}

func call(t *testing.T, method, url, body string, header ...string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	if len(header) == 2 {
		req.Header.Set(header[0], header[1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func decode(t *testing.T, body string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return m
}

func TestHealthPayloadOnEveryRoute(t *testing.T) {
	srv := newServer(t)
	for _, p := range handlers.HealthRoutes {
		resp, body := call(t, http.MethodGet, srv.URL+p, "")
		if resp.StatusCode != 200 || strings.TrimSpace(body) != `{"status":"ok","alive":true}` || resp.Header.Get("X-Cid") == "" {
			t.Errorf("%s: %d %s", p, resp.StatusCode, body)
		}
	}
}

func TestRootServesSwagger(t *testing.T) {
	srv := newServer(t)
	for _, p := range handlers.RootRoutes {
		resp, body := call(t, http.MethodGet, srv.URL+p, "")
		if resp.StatusCode != 200 || !strings.Contains(body, "swagger-ui") || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
			t.Errorf("%s: %d %s", p, resp.StatusCode, body)
		}
	}
}

func TestEveryEndpointAnswersWithV1(t *testing.T) {
	for _, group := range [][]string{handlers.HealthRoutes, handlers.CmdRoutes, handlers.AsyncCmdRoutes, handlers.ManifestRoutes, handlers.MetricsRoutes} {
		var plain, v1 []string
		for _, p := range group {
			if strings.HasPrefix(p, "/v1/") {
				v1 = append(v1, strings.TrimPrefix(p, "/v1"))
			} else {
				plain = append(plain, p)
			}
		}
		if strings.Join(plain, ",") != strings.Join(v1, ",") {
			t.Errorf("missing /v1 variants: %v vs %v", plain, v1)
		}
	}
	t.Setenv("API_CMD", "echo v1")
	srv := newServer(t)
	resp, body := call(t, http.MethodGet, srv.URL+"/v1/cmd", "")
	if resp.StatusCode != 200 || decode(t, body)["details"] != "v1\n" {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}

func TestSyncCommand(t *testing.T) {
	t.Setenv("API_CMD", "echo hello")
	t.Setenv("ENABLE_ARGV", "enabled")
	t.Setenv("REGEXP_ARGV", `^\-a$`)
	srv := newServer(t)
	for _, p := range handlers.CmdRoutes {
		resp, body := call(t, http.MethodGet, srv.URL+p, "")
		if resp.StatusCode != 200 || strings.TrimSpace(body) != `{"status":"ok","executed":true,"details":"hello\n"}` {
			t.Errorf("GET %s: %d %s", p, resp.StatusCode, body)
		}
		resp, body = call(t, http.MethodPost, srv.URL+p, `{"argv": "-a"}`)
		if resp.StatusCode != 200 || decode(t, body)["details"] != "hello -a\n" {
			t.Errorf("POST %s: %d %s", p, resp.StatusCode, body)
		}
	}
}

func TestCommandRefusals(t *testing.T) {
	srv := newServer(t)

	t.Setenv("API_CMD", "")
	resp, body := call(t, http.MethodGet, srv.URL+"/cmd", "")
	if m := decode(t, body); resp.StatusCode != 403 || m["status"] != "forbidden" || m["reason"] != "API_CMD is not defined for this instance" {
		t.Errorf("%d %s", resp.StatusCode, body)
	}

	t.Setenv("API_CMD", "echo")
	os.Unsetenv("ENABLE_ARGV")
	resp, body = call(t, http.MethodPost, srv.URL+"/cmd", `{}`)
	if m := decode(t, body); resp.StatusCode != 400 || m["status"] != "bad_request" || m["reason"] != "missing argv argument" {
		t.Errorf("%d %s", resp.StatusCode, body)
	}
	resp, body = call(t, http.MethodPost, srv.URL+"/cmd/async", `{"argv": "-a"}`)
	if m := decode(t, body); resp.StatusCode != 403 || m["reason"] != "ENABLE_ARGV is not enabled : value = None" {
		t.Errorf("%d %s", resp.StatusCode, body)
	}

	t.Setenv("ENABLE_ARGV", "enabled")
	t.Setenv("REGEXP_ARGV", `^\-a`)
	resp, body = call(t, http.MethodPost, srv.URL+"/cmd", `{"argv": "-a; rm -rf /"}`)
	if m := decode(t, body); resp.StatusCode != 403 || m["reason"] != `Args -a; rm -rf / are not matching ^\-a` {
		t.Errorf("%d %s", resp.StatusCode, body)
	}
}

func TestFailingCommandIsGenericWithCid(t *testing.T) {
	t.Setenv("API_CMD", "echo secret-output; exit 2")
	srv := newServer(t)
	resp, body := call(t, http.MethodGet, srv.URL+"/cmd", "")
	m := decode(t, body)
	if resp.StatusCode != 500 || m["reason"] != "Internal server error" || m["cid"] != resp.Header.Get("X-Cid") || strings.Contains(body, "secret") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}

func TestAsyncCommand(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "done")
	t.Setenv("API_CMD", "touch "+marker)
	srv := newServer(t)
	resp, body := call(t, http.MethodGet, srv.URL+"/cmd-api/async/", "")
	if resp.StatusCode != 200 || strings.TrimSpace(body) != `{"status":"ok","executed":true,"async":true}` {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command.Wait(ctx)
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("the async command didn't run")
	}
}

func TestManifest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "manifest.json")
	_ = os.WriteFile(path, []byte(`{"version":"3.0.0", "sha":"abc1234", "arch":"x86"}`), 0o600)
	t.Setenv("MANIFEST_FILE_PATH", path)
	srv := newServer(t)
	for _, p := range handlers.ManifestRoutes {
		resp, body := call(t, http.MethodGet, srv.URL+p, "")
		if m := decode(t, body); resp.StatusCode != 200 || m["version"] != "3.0.0" || m["sha"] != "abc1234" {
			t.Errorf("%s: %d %s", p, resp.StatusCode, body)
		}
	}
	t.Setenv("MANIFEST_FILE_PATH", filepath.Join(t.TempDir(), "missing.json"))
	resp, body := call(t, http.MethodGet, srv.URL+"/manifest", "")
	if m := decode(t, body); resp.StatusCode != 500 || m["reason"] != "Internal server error" {
		t.Errorf("%d %s", resp.StatusCode, body)
	}
}

func TestMetrics(t *testing.T) {
	t.Setenv("API_CMD", "true")
	srv := newServer(t)
	call(t, http.MethodGet, srv.URL+"/cmd", "")
	for _, p := range handlers.MetricsRoutes {
		resp, body := call(t, http.MethodGet, srv.URL+p, "")
		if resp.StatusCode != 200 || !strings.Contains(body, "cmd_api_commands_total") || !strings.Contains(body, "http_server_requests_total") {
			t.Errorf("%s: %d %s", p, resp.StatusCode, body)
		}
	}
}

func TestOpenAPIDocumentsEveryRouteAndBody(t *testing.T) {
	srv := newServer(t)
	_, body := call(t, http.MethodGet, srv.URL+"/openapi.json", "")
	var spec struct {
		Paths map[string]map[string]struct {
			RequestBody *struct {
				Content map[string]struct {
					Schema struct {
						Properties map[string]any `json:"properties"`
					} `json:"schema"`
				} `json:"content"`
			} `json:"requestBody"`
			Responses map[string]any `json:"responses"`
		} `json:"paths"`
	}
	if err := json.Unmarshal([]byte(body), &spec); err != nil {
		t.Fatal(err)
	}
	docs := handlers.EndpointDocs()
	for key := range docs {
		method, route, _ := strings.Cut(key, " ")
		op, ok := spec.Paths[route][strings.ToLower(method)]
		if !ok {
			t.Errorf("%s missing from the spec", key)
			continue
		}
		if method == "POST" && !strings.HasSuffix(route, "/ai/mcp") {
			if op.RequestBody == nil || op.RequestBody.Content["application/json"].Schema.Properties["argv"] == nil {
				t.Errorf("%s: argv body not documented", key)
			}
			if op.Responses["400"] == nil || op.Responses["403"] == nil {
				t.Errorf("%s: errors not documented", key)
			}
		}
	}
	for route, item := range spec.Paths {
		for method := range item {
			if _, ok := docs[strings.ToUpper(method)+" "+route]; !ok {
				t.Errorf("%s %s isn't in EndpointDocs", method, route)
			}
		}
	}
}

func TestAPIKey(t *testing.T) {
	t.Setenv("API_CMD", "echo hello")
	t.Setenv("CMD_API_KEY", "s3cret")
	srv := newServer(t)
	for _, p := range []string{"/cmd", "/v1/cmd-api/", "/cmd/async", "/v1/cmd-api/async"} {
		resp, body := call(t, http.MethodGet, srv.URL+p, "")
		if m := decode(t, body); resp.StatusCode != 401 || m["status"] != "unauthorized" || m["reason"] != "missing X-Api-Key header" {
			t.Errorf("%s without key: %d %s", p, resp.StatusCode, body)
		}
		resp, body = call(t, http.MethodGet, srv.URL+p, "", "X-Api-Key", "wrong")
		if m := decode(t, body); resp.StatusCode != 401 || m["reason"] != "invalid X-Api-Key header" {
			t.Errorf("%s with a wrong key: %d %s", p, resp.StatusCode, body)
		}
		if resp, body = call(t, http.MethodGet, srv.URL+p, "", "X-Api-Key", "s3cret"); resp.StatusCode != 200 {
			t.Errorf("%s with the key: %d %s", p, resp.StatusCode, body)
		}
	}
	// health, manifest and metrics stay open
	if resp, _ := call(t, http.MethodGet, srv.URL+"/v1/health", ""); resp.StatusCode != 200 {
		t.Errorf("health: %d", resp.StatusCode)
	}
	// MCP: X-Api-Key or Bearer
	init := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	if resp, _ := call(t, http.MethodPost, srv.URL+"/v1/ai/mcp", init); resp.StatusCode != 401 {
		t.Errorf("mcp without key: %d", resp.StatusCode)
	}
	if resp, body := call(t, http.MethodPost, srv.URL+"/v1/ai/mcp", init, "Authorization", "Bearer s3cret"); resp.StatusCode != 200 {
		t.Errorf("mcp with bearer: %d %s", resp.StatusCode, body)
	}
	if resp, body := call(t, http.MethodPost, srv.URL+"/ai/mcp", init, "X-Api-Key", "s3cret"); resp.StatusCode != 200 {
		t.Errorf("mcp with key: %d %s", resp.StatusCode, body)
	}
}

func mcpCall(t *testing.T, url, method, params string) map[string]any {
	t.Helper()
	body := `{"jsonrpc":"2.0","id":7,"method":"` + method + `"`
	if params != "" {
		body += `,"params":` + params
	}
	resp, out := call(t, http.MethodPost, url, body+"}")
	if resp.StatusCode != 200 {
		t.Fatalf("%s: %d %s", method, resp.StatusCode, out)
	}
	return decode(t, out)
}

func toolText(t *testing.T, m map[string]any) (string, bool) {
	t.Helper()
	res, _ := m["result"].(map[string]any)
	content, _ := res["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("no content: %v", m)
	}
	return content[0].(map[string]any)["text"].(string), res["isError"].(bool)
}

func TestMCP(t *testing.T) {
	t.Setenv("API_CMD", "echo hello")
	t.Setenv("ENABLE_ARGV", "enabled")
	t.Setenv("REGEXP_ARGV", `^[a-z]+$`)
	t.Setenv("CMD_API_DESCRIPTION", "says hello")
	srv := newServer(t)
	url := srv.URL + "/v1/ai/mcp"

	m := mcpCall(t, url, "initialize", `{"protocolVersion":"2025-06-18"}`)
	if res := m["result"].(map[string]any); res["protocolVersion"] != "2025-06-18" || res["serverInfo"].(map[string]any)["name"] != "cmd-api" {
		t.Errorf("initialize: %v", m)
	}
	m = mcpCall(t, url, "tools/list", "")
	if tools := m["result"].(map[string]any)["tools"].([]any); len(tools) != 2 {
		t.Errorf("tools: %v", tools)
	}

	text, isErr := toolText(t, mcpCall(t, url, "tools/call", `{"name":"cmd_api_skill"}`))
	if isErr || !strings.Contains(text, "says hello") || !strings.Contains(text, "^[a-z]+$") || !strings.Contains(text, "```\necho hello\n```") || !strings.Contains(text, "Do you want to continue?") {
		t.Errorf("skill (must describe the command, show the command line and ask before running): %s", text)
	}

	text, isErr = toolText(t, mcpCall(t, url, "tools/call", `{"name":"cmd_api_run","arguments":{}}`))
	if isErr || decode(t, text)["details"] != "hello\n" {
		t.Errorf("sync run: %s", text)
	}
	text, isErr = toolText(t, mcpCall(t, url, "tools/call", `{"name":"cmd_api_run","arguments":{"argv":"world"}}`))
	if isErr || decode(t, text)["details"] != "hello world\n" {
		t.Errorf("sync run with argv: %s", text)
	}
	text, isErr = toolText(t, mcpCall(t, url, "tools/call", `{"name":"cmd_api_run","arguments":{"argv":"world; id"}}`))
	if !isErr || decode(t, text)["status"] != "forbidden" {
		t.Errorf("refused argv: %s", text)
	}

	marker := filepath.Join(t.TempDir(), "async")
	t.Setenv("API_CMD", "touch "+marker)
	text, isErr = toolText(t, mcpCall(t, url, "tools/call", `{"name":"cmd_api_run","arguments":{"async":true}}`))
	if isErr || decode(t, text)["async"] != true {
		t.Errorf("async run: %s", text)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command.Wait(ctx)
	if _, err := os.Stat(marker); err != nil {
		t.Error("the async command didn't run")
	}

	t.Setenv("API_CMD", "exit 3")
	text, isErr = toolText(t, mcpCall(t, url, "tools/call", `{"name":"cmd_api_run"}`))
	if !isErr || !strings.Contains(text, "status 3") {
		t.Errorf("failing run: %s", text)
	}

	if m = mcpCall(t, url, "resources/read", `{"uri":"cmd-api://skills/api"}`); m["error"] != nil {
		t.Errorf("resource: %v", m)
	}
	if m = mcpCall(t, url, "prompts/get", `{"name":"cmd_api_assistant"}`); m["error"] != nil {
		t.Errorf("prompt: %v", m)
	}
	if m = mcpCall(t, url, "nope", ""); m["error"].(map[string]any)["code"].(float64) != -32601 {
		t.Errorf("unknown method: %v", m)
	}
	if resp, _ := call(t, http.MethodPost, url, `{"jsonrpc":"2.0","method":"notifications/initialized"}`); resp.StatusCode != 202 {
		t.Errorf("notification: %d", resp.StatusCode)
	}
	if resp, _ := call(t, http.MethodGet, url, ""); resp.StatusCode != 405 {
		t.Errorf("GET: %d", resp.StatusCode)
	}
}

// runArgvParam tells whether tools/list gives cmd_api_run an argv parameter.
func runArgvParam(t *testing.T, url string) (bool, string) {
	t.Helper()
	tools := mcpCall(t, url, "tools/list", "")["result"].(map[string]any)["tools"].([]any)
	for _, tool := range tools {
		tl := tool.(map[string]any)
		if tl["name"] == "cmd_api_run" {
			_, ok := tl["inputSchema"].(map[string]any)["properties"].(map[string]any)["argv"]
			return ok, tl["description"].(string)
		}
	}
	t.Fatal("no cmd_api_run tool")
	return false, ""
}

func TestMCPWithoutArguments(t *testing.T) {
	t.Setenv("API_CMD", "echo hello")
	t.Setenv("ENABLE_ARGV", "disabled")
	srv := newServer(t)
	url := srv.URL + "/v1/ai/mcp"

	if hasArgv, desc := runArgvParam(t, url); hasArgv || !strings.Contains(desc, "without argv") {
		t.Errorf("no arguments configured: cmd_api_run must have no argv parameter (%v, %q)", hasArgv, desc)
	}
	text, _ := toolText(t, mcpCall(t, url, "tools/call", `{"name":"cmd_api_skill"}`))
	if !strings.Contains(text, "without arguments") {
		t.Errorf("skill must say to run without arguments: %s", text)
	}
	text, isErr := toolText(t, mcpCall(t, url, "tools/call", `{"name":"cmd_api_run","arguments":{}}`))
	if isErr || decode(t, text)["details"] != "hello\n" {
		t.Errorf("run without arguments: %s", text)
	}

	t.Setenv("ENABLE_ARGV", "enabled")
	if hasArgv, _ := runArgvParam(t, url); !hasArgv {
		t.Error("arguments enabled: cmd_api_run must have an argv parameter")
	}
}
