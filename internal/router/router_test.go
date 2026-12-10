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
	for _, p := range append(append([]string{}, handlers.RootRoutes...), handlers.HealthRoutes...) {
		resp, body := call(t, http.MethodGet, srv.URL+p, "")
		if resp.StatusCode != 200 || strings.TrimSpace(body) != `{"status":"ok","alive":true}` || resp.Header.Get("X-Cid") == "" {
			t.Errorf("%s: %d %s", p, resp.StatusCode, body)
		}
	}
}

func TestRootServesSwaggerToBrowsers(t *testing.T) {
	srv := newServer(t)
	for _, p := range handlers.RootRoutes {
		resp, body := call(t, http.MethodGet, srv.URL+p, "", "Accept", "text/html,application/xhtml+xml")
		if resp.StatusCode != 200 || !strings.Contains(body, "swagger-ui") {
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
		if method == "POST" {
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
