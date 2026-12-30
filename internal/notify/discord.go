// Package notify is the Discord alert transport of goocommerce/cwmerch (itself
// ported from uprodit / sf-api): Slack-format webhook POSTs to
// https://discord.com/api/webhooks/{token}/slack. The same payload works for a
// Slack incoming webhook (https://hooks.slack.com/services/{token}), which the
// former Python version also supported (SLACK_* variables).
//
// It is disabled (every call a no-op) when the token is blank or contains the
// "changeit" sentinel, so a deployment without a real webhook sends nothing.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	disableSentinel = "changeit"
	discordTpl      = "https://discord.com/api/webhooks/%s/slack"
	slackTpl        = "https://hooks.slack.com/services/%s"
	// limitSize is the Discord message length cap; longer notices are truncated.
	limitSize = 2000
	// InfoBlue is the default attachment colour, the "info" blue the comwork
	// tooling uses so the alerts read as one family.
	InfoBlue = "#95C8F3"
)

// slackEscape keeps the text of a user from being read as a mention or a link:
// "<!channel>" would ping everyone.
var slackEscape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// Discord posts Slack-format messages to a Discord (or Slack) webhook.
type Discord struct {
	url      string
	disabled bool
	http     *http.Client
	username string
	// extra top-level payload fields (Slack channel / icon_emoji).
	extra map[string]string
	// escape is nil for Discord, which shows the text as it is.
	escape *strings.Replacer
}

func newWebhook(tpl, token, username string, extra map[string]string) *Discord {
	return &Discord{
		url:      fmt.Sprintf(tpl, strings.TrimSpace(token)),
		disabled: strings.TrimSpace(token) == "" || strings.Contains(token, disableSentinel),
		http:     &http.Client{Timeout: 15 * time.Second},
		username: username,
		extra:    extra,
	}
}

// NewDiscord builds the transport from the webhook token (DISCORD_TOKEN).
func NewDiscord(token, username string) *Discord {
	return newWebhook(discordTpl, token, username, nil)
}

// NewSlack builds the Slack transport from the webhook token (SLACK_TOKEN),
// with the SLACK_CHANNEL / SLACK_EMOJI settings.
func NewSlack(token, username, channel, emoji string) *Discord {
	extra := map[string]string{}
	if strings.TrimSpace(channel) != "" {
		extra["channel"] = channel
	}
	if strings.TrimSpace(emoji) != "" {
		extra["icon_emoji"] = emoji
	}
	d := newWebhook(slackTpl, token, username, extra)
	d.escape = slackEscape
	return d
}

// Enabled reports whether the transport will actually call the webhook.
func (d *Discord) Enabled() bool { return d != nil && !d.disabled }

// SendText posts a notice as an InfoBlue attachment (see SendColored).
func (d *Discord) SendText(ctx context.Context, text string) error {
	return d.SendColored(ctx, InfoBlue, text)
}

// SendColored posts a notice as a coloured attachment: the "[TAG] :emoji:"
// prefix becomes the attachment title and the rest becomes the body.
// Truncated to the Discord limit. A no-op when disabled, and safe on a nil
// receiver; callers treat alerting as best-effort.
func (d *Discord) SendColored(ctx context.Context, color, text string) error {
	if !d.Enabled() {
		return nil
	}
	if len(text) > limitSize {
		text = text[:limitSize]
	}
	title, bodyText := SplitNotice(text)
	if d.escape != nil {
		title, bodyText = d.escape.Replace(title), d.escape.Replace(bodyText)
	}
	payload := map[string]any{
		"attachments": []map[string]any{{
			"color": color,
			"title": title,
			"text":  bodyText,
		}},
	}
	if d.username != "" {
		payload["username"] = d.username
	}
	for k, v := range d.extra {
		payload[k] = v
	}
	body, _ := json.Marshal(payload)
	return d.post(ctx, body)
}

// SplitNotice turns a "[TAG] :emoji: rest" line into an attachment title
// ("TAG :emoji:") and body ("rest"). A line that doesn't open with a [tag] has
// no title and becomes the body as-is.
func SplitNotice(text string) (title, body string) {
	s := strings.TrimSpace(text)
	if !strings.HasPrefix(s, "[") {
		return "", s
	}
	closeIdx := strings.IndexByte(s, ']')
	if closeIdx < 0 {
		return "", s
	}
	tag := strings.TrimSpace(s[1:closeIdx])
	rest := strings.TrimSpace(s[closeIdx+1:])
	// An optional :emoji: right after the tag joins it in the title.
	if strings.HasPrefix(rest, ":") {
		if end := strings.IndexByte(rest[1:], ':'); end >= 0 {
			tag += " " + rest[:end+2]
			rest = strings.TrimSpace(rest[end+2:])
		}
	}
	return tag, rest
}

func (d *Discord) post(ctx context.Context, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.url, bytes.NewReader(body))
	if err != nil {
		return errors.New("invalid webhook token")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := d.http.Do(req)
	if err != nil {
		err = withoutURL(err)
		slog.Default().Error("webhook transport error", "err", err)
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	// The webhook URL carries the secret token, so it is deliberately NOT logged.
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		slog.Default().Error("webhook response", "status", resp.StatusCode, "body", string(b))
		return fmt.Errorf("webhook responded %d: %s", resp.StatusCode, string(b))
	}
	return nil
}

// withoutURL keeps the cause of an error of net/http: its message quotes the
// URL of the webhook, which carries the secret token.
func withoutURL(err error) error {
	var u *url.Error
	if errors.As(err, &u) {
		return u.Err
	}
	return err
}
