package logger

import "testing"

// With the two tokens, each notice goes to Discord and to Slack.
func TestWebhooks(t *testing.T) {
	t.Setenv("DISCORD_TOKEN", "1/a")
	t.Setenv("SLACK_TOKEN", "T/B/c")
	if got := len(Webhooks()); got != 2 {
		t.Errorf("%d webhooks, want 2", got)
	}
}
