package logger

import (
	"context"
	"testing"

	"cmd-api/internal/cid"
)

func TestNotice(t *testing.T) {
	ctx := cid.With(context.Background(), "abc")
	t.Setenv("API_CMD_NAME", "")
	if got := Notice(ctx, "INFO", "[cmd-api] executed"); got != "[INFO] :zap: [cmd-api] executed (cid = abc)" {
		t.Errorf("without name: %q", got)
	}
	t.Setenv("API_CMD_NAME", "symfony-console")
	if got := Notice(ctx, "warn", "[cmd-api] refused"); got != "[WARN] :warning: symfony-console: [cmd-api] refused (cid = abc)" {
		t.Errorf("with name: %q", got)
	}
	t.Setenv("API_CMD_NAME", "")
	if got := Notice(context.Background(), "INFO", "[main] cmd-api 3.2.7 listening on 0.0.0.0:8080"); got != "[INFO] :zap: [main] cmd-api 3.2.7 listening on 0.0.0.0:8080" {
		t.Errorf("startup: %q", got)
	}
}
