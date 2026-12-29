package router

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// What a client chooses (path, method, Host header) must neither break
// GET /metrics nor add a series each.
func TestMetricsSurviveBots(t *testing.T) {
	h := newServer(t).Config.Handler
	call := func(method, path string) *http.Response {
		req := httptest.NewRequest(method, path, nil)
		req.Host = "bot-host.example"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Result()
	}
	call("GET", "/%c0")
	call("GET", "/wp-config.php")
	call("BREW", "/v1/health")
	call("GET", "/v1/health")
	resp := call("GET", "/metrics")
	b, _ := io.ReadAll(resp.Body)
	body := string(b)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /metrics = %d: %s", resp.StatusCode, body)
	}
	for _, want := range []string{`route="/v1/health"`, `route="none"`, `method="OTHER"`} {
		if !strings.Contains(body, want) {
			t.Errorf("%s is missing", want)
		}
	}
	for _, no := range []string{"wp-config", "BREW", "bot-host"} {
		if strings.Contains(body, no) {
			t.Errorf("%q must not be a label", no)
		}
	}
}
