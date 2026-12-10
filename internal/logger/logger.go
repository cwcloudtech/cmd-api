// Package logger logs on top of slog (stdout / stderr + OTLP, see
// internal/telemetry) and, when DISCORD_TOKEN is set (it's optional), also
// sends the message to a Discord webhook (internal/notify). Quiet only logs,
// Msg logs and notifies. The correlation id of the context is appended to the
// Discord notice so it can be found back in the logs and traces.
package logger

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"cmd-api/internal/cid"
	"cmd-api/internal/notify"
	"cmd-api/internal/telemetry"
	"cmd-api/internal/utils"
)

var (
	once    sync.Once
	discord *notify.Discord
)

// Discord is the webhook transport, built once from DISCORD_TOKEN and
// DISCORD_USERNAME (default "cmd-api"). Disabled when the token is blank or
// "changeit".
func Discord() *notify.Discord {
	once.Do(func() {
		discord = notify.NewDiscord(utils.GetEnv("DISCORD_TOKEN", ""), utils.GetEnv("DISCORD_USERNAME", "cmd-api"))
	})
	return discord
}

func isLevelPartOf(level string, levels ...string) bool {
	l := strings.ToLower(strings.TrimSpace(level))
	for _, v := range levels {
		if v == l {
			return true
		}
	}
	return false
}

func isDebug(level string) bool { return isLevelPartOf(level, "debug", "notice") }
func isWarn(level string) bool  { return isLevelPartOf(level, "warning", "warn") }
func isError(level string) bool { return isLevelPartOf(level, "error", "fatal", "crit") }

// ColorLevel is the Discord attachment colour of a level.
func ColorLevel(level string) string {
	switch {
	case isDebug(level):
		return "#D4D5D7"
	case isWarn(level):
		return "#FDCB94"
	case isError(level):
		return "#D80020"
	}
	return notify.InfoBlue
}

// isStart is the START level: the notice sent when the API is up (logged
// as info).
func isStart(level string) bool { return strings.EqualFold(level, "start") }

func emojiLevel(level string) string {
	switch {
	case isStart(level):
		return ":rocket:"
	case isDebug(level):
		return ":mag:"
	case isWarn(level):
		return ":warning:"
	case isError(level):
		return ":fire:"
	}
	return ":zap:"
}

func slogLevel(level string) slog.Level {
	switch {
	case isDebug(level):
		return slog.LevelDebug
	case isWarn(level):
		return slog.LevelWarn
	case isError(level):
		return slog.LevelError
	}
	return slog.LevelInfo
}

// Quiet logs the message without notifying anyone.
func Quiet(ctx context.Context, level, message string, attrs ...any) {
	slog.Default().Log(ctx, slogLevel(level), message, attrs...)
}

// Notice is the Discord text of a message: "[LEVEL] :emoji: message (cid = …)",
// prefixed by the instance name ("[LEVEL] :emoji: <API_CMD_NAME>: message")
// when API_CMD_NAME is set.
func Notice(ctx context.Context, level, message string) string {
	if name := telemetry.InstanceName(); name != "" {
		message = name + ": " + message
	}
	text := fmt.Sprintf("[%s] %s %s", strings.ToUpper(level), emojiLevel(level), message)
	if id := cid.Get(ctx); id != "" {
		text += fmt.Sprintf(" (cid = %s)", id)
	}
	return text
}

// Msg logs the message and posts it to Discord when DISCORD_TOKEN is set
// (best-effort, in the background so a slow webhook never delays a request).
func Msg(ctx context.Context, level, message string, attrs ...any) {
	Quiet(ctx, level, message, attrs...)
	d := Discord()
	if !d.Enabled() {
		return
	}
	text, color := Notice(ctx, level, message), ColorLevel(level)
	go func() {
		// a failure is already logged by the transport
		_ = d.SendColored(context.WithoutCancel(ctx), color, text)
	}()
}
