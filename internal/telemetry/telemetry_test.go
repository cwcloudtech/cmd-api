package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"testing"
)

func TestInstanceNameInLogsAndResource(t *testing.T) {
	t.Setenv("API_CMD_NAME", "tenant2")
	t.Setenv("OTEL_COLLECTOR_ENDPOINT", "")
	r, w, _ := os.Pipe()
	stdout := os.Stdout
	os.Stdout = w
	shutdown, err := Setup(context.Background(), ConfigFromEnv("test"))
	if err != nil {
		t.Fatal(err)
	}
	slog.Info("hello")
	os.Stdout = stdout
	_ = w.Close()
	_ = shutdown(context.Background())
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	var line map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &line); err != nil || line["cmd_name"] != "tenant2" {
		t.Errorf("log line: %s (%v)", buf.String(), err)
	}

	found := false
	for _, kv := range ConfigFromEnv("test").Resource().Attributes() {
		if string(kv.Key) == "cmd_name" && kv.Value.AsString() == "tenant2" {
			found = true
		}
	}
	if !found {
		t.Error("cmd_name missing from the OTEL resource")
	}
}
