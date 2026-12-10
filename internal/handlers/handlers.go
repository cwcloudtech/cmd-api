// Package handlers holds the HTTP handlers. The payloads are the same as the
// former Flask version (api.py).
package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"cmd-api/internal/cid"
	"cmd-api/internal/command"
	"cmd-api/internal/logger"
	"cmd-api/internal/metrics"
	"cmd-api/internal/telemetry"
	"cmd-api/internal/utils"
)

// Health is the healthcheck payload.
type Health struct {
	Status string `json:"status" example:"ok"`
	Alive  bool   `json:"alive" example:"true"`
}

// ManifestDoc documents manifest.json, written by ci/docker-deliver.sh; the
// endpoint answers the file as is.
type ManifestDoc struct {
	Version string `json:"version" example:"3.0.0"`
	Sha     string `json:"sha" example:"1c7cb1f"`
	Arch    string `json:"arch" example:"x86"`
}

// CmdRequest is the POST body of /cmd and /cmd/async.
type CmdRequest struct {
	Argv string `json:"argv" doc:"Arguments appended to API_CMD (needs ENABLE_ARGV=enabled; checked against REGEXP_ARGV when set)" example:"-a"`
}

// CmdResult is the answer of a synchronous command.
type CmdResult struct {
	Status   string `json:"status" example:"ok"`
	Executed bool   `json:"executed" example:"true"`
	Details  string `json:"details" doc:"Standard output of the command" example:"total 76\n-rw-r--r-- 1 root root 1067 manifest.json\n"`
}

// AsyncResult is the answer of an asynchronous command (its output only
// goes to the logs).
type AsyncResult struct {
	Status   string `json:"status" example:"ok"`
	Executed bool   `json:"executed" example:"true"`
	Async    bool   `json:"async" example:"true"`
}

// Failure is the error payload. On a 5xx the reason is generic (the real
// cause only goes to the logs and the Discord notice) and the cid allows to
// find it back.
type Failure struct {
	Status string `json:"status" example:"forbidden"`
	Reason string `json:"reason" example:"API_CMD is not defined for this instance"`
	Cid    string `json:"cid,omitempty" doc:"Correlation id of the request"`
}

// WriteJSON writes a JSON body.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		status = http.StatusInternalServerError
		buf.Reset()
		buf.WriteString(`{"status":"error","reason":"Internal server error"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// WriteError answers a failure; on a 5xx the cause is logged and notified
// with the cid, never returned.
func WriteError(w http.ResponseWriter, r *http.Request, status int, reason string, cause error) {
	if status >= 500 {
		logger.Msg(r.Context(), "ERROR", fmt.Sprintf("[api] %d on %s %s: %v", status, r.Method, r.URL.Path, cause))
		reason = "Internal server error"
	}
	WriteJSON(w, status, Failure{Status: "error", Reason: reason, Cid: cid.Get(r.Context())})
}

func writeRefusal(w http.ResponseWriter, r *http.Request, ref *command.Refusal) {
	WriteJSON(w, ref.Code, Failure{Status: ref.Status, Reason: ref.Reason, Cid: cid.Get(r.Context())})
}

func span(r *http.Request, name string) (context.Context, trace.Span) {
	return otel.Tracer(telemetry.ServiceName).Start(r.Context(), name)
}

// WantsHTML is true for a browser (Accept: text/html).
func WantsHTML(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "text/html")
}

// Root is GET /: the Swagger UI for a browser, the healthcheck payload for
// everything else (probes, curl...), so the former healthcheck keeps working.
func Root(w http.ResponseWriter, r *http.Request) {
	if WantsHTML(r) {
		SwaggerUI(w, r)
		return
	}
	GetHealth(w, r)
}

// GetHealth is GET /health and /health/.
func GetHealth(w http.ResponseWriter, r *http.Request) {
	_, s := span(r, "cmd-api-health-route")
	defer s.End()
	WriteJSON(w, http.StatusOK, Health{Status: "ok", Alive: true})
}

// ManifestPath is MANIFEST_FILE_PATH (/manifest.json in the image).
func ManifestPath() string { return utils.GetEnv("MANIFEST_FILE_PATH", "manifest.json") }

// Manifest is GET /manifest and /manifest/.
func Manifest(w http.ResponseWriter, r *http.Request) {
	_, s := span(r, "cmd-api-manifest-route")
	defer s.End()
	data, err := os.ReadFile(ManifestPath())
	if err != nil {
		WriteError(w, r, http.StatusInternalServerError, "", err)
		return
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		WriteError(w, r, http.StatusInternalServerError, "", fmt.Errorf("invalid manifest: %w", err))
		return
	}
	WriteJSON(w, http.StatusOK, m)
}

// invocation is a command call being validated then executed.
type invocation struct {
	mode string // sync or async
	argv string
	post bool
}

func (inv invocation) describe(r *http.Request) string {
	d := fmt.Sprintf("%s command (%s %s", inv.mode, r.Method, r.URL.Path)
	if inv.post {
		d += fmt.Sprintf(", argv = %q", inv.argv)
	}
	return d + ")"
}

// validate runs the same checks, in the same order, as the Flask resources:
// API_CMD defined (403), then with argv: argv present (400), argv enabled
// and matching (403). parse gives the argv (from the POST body, or from the
// MCP tool arguments). An invalid REGEXP_ARGV is an error (a 500).
func validate(inv *invocation, parse func() (string, *command.Refusal)) (*command.Refusal, error) {
	if ref := command.CheckDefined(); ref != nil {
		return ref, nil
	}
	if !inv.post {
		return nil, nil
	}
	argv, ref := parse()
	if ref != nil {
		return ref, nil
	}
	inv.argv = argv
	return command.CheckArgv(argv)
}

// refused records and notifies a refused invocation.
func refused(ctx context.Context, r *http.Request, inv invocation, ref *command.Refusal) {
	metrics.CommandRefused(ctx, inv.mode, inv.post, ref.Status)
	logger.Msg(ctx, "WARN", fmt.Sprintf("[cmd-api] refused %s: %d %s", inv.describe(r), ref.Code, ref.Reason))
}

// prepare validates an HTTP invocation; it answers the refusal itself and
// returns false.
func prepare(w http.ResponseWriter, r *http.Request, inv *invocation) bool {
	ctx := r.Context()
	ref, err := validate(inv, func() (string, *command.Refusal) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			return "", &command.Refusal{Code: 400, Status: "bad_request", Reason: "unreadable body"}
		}
		return command.ParseArgv(body)
	})
	if err != nil {
		metrics.CommandRefused(ctx, inv.mode, inv.post, "error")
		WriteError(w, r, http.StatusInternalServerError, "", err)
		return false
	}
	if ref != nil {
		refused(ctx, r, *inv, ref)
		writeRefusal(w, r, ref)
		return false
	}
	return true
}

// execute runs the command and records its metrics, logs and Discord notice.
func execute(ctx context.Context, r *http.Request, inv invocation) (string, error) {
	ctx, s := otel.Tracer(telemetry.ServiceName).Start(ctx, "cmd-api-"+inv.mode+"-command")
	defer s.End()
	s.SetAttributes(attribute.String("cmd.mode", inv.mode), attribute.Bool("cmd.argv", inv.post))

	start := time.Now()
	out, err := command.Run(ctx, command.Line(inv.argv))
	elapsed := time.Since(start)
	status := "ok"
	if err != nil {
		status = "error"
		s.RecordError(err)
	}
	metrics.CommandDone(ctx, inv.mode, inv.post, status, elapsed)

	desc := inv.describe(r)
	if err != nil {
		var cmdErr *command.Error
		if errors.As(err, &cmdErr) {
			logger.Msg(ctx, "ERROR", fmt.Sprintf("[cmd-api] %s failed after %s: %v", desc, elapsed.Round(time.Millisecond), cmdErr.Err), "output", out)
		} else {
			logger.Msg(ctx, "ERROR", fmt.Sprintf("[cmd-api] %s failed after %s: %v", desc, elapsed.Round(time.Millisecond), err))
		}
		return out, err
	}
	logger.Msg(ctx, "INFO", fmt.Sprintf("[cmd-api] executed %s in %s", desc, elapsed.Round(time.Millisecond)), "output", out)
	return out, nil
}

// startAsync runs the command in the background: it outlives the request but
// keeps its cid and trace.
func startAsync(ctx context.Context, r *http.Request, inv invocation) {
	bg := context.WithoutCancel(ctx)
	req := r.Clone(bg)
	metrics.AsyncStarted()
	command.Async(func() {
		defer metrics.AsyncFinished()
		_, _ = execute(bg, req, inv)
	})
}

func runSync(w http.ResponseWriter, r *http.Request, post bool) {
	ctx, s := span(r, "cmd-api-cmd-route")
	defer s.End()
	r = r.WithContext(ctx)
	inv := invocation{mode: "sync", post: post}
	if !prepare(w, r, &inv) {
		return
	}
	out, err := execute(ctx, r, inv)
	if err != nil {
		// the cause was logged and notified by execute
		WriteJSON(w, http.StatusInternalServerError, Failure{Status: "error", Reason: "Internal server error", Cid: cid.Get(ctx)})
		return
	}
	WriteJSON(w, http.StatusOK, CmdResult{Status: "ok", Executed: true, Details: out})
}

func runAsync(w http.ResponseWriter, r *http.Request, post bool) {
	ctx, s := span(r, "cmd-api-async-cmd-route")
	defer s.End()
	r = r.WithContext(ctx)
	inv := invocation{mode: "async", post: post}
	if !prepare(w, r, &inv) {
		return
	}
	startAsync(ctx, r, inv)
	WriteJSON(w, http.StatusOK, AsyncResult{Status: "ok", Executed: true, Async: true})
}

// GetCmd is GET /cmd, /cmd-api (with or without trailing slash): runs API_CMD
// and answers its output.
func GetCmd(w http.ResponseWriter, r *http.Request) { runSync(w, r, false) }

// PostCmd is POST /cmd, /cmd-api: runs API_CMD followed by the body's argv.
func PostCmd(w http.ResponseWriter, r *http.Request) { runSync(w, r, true) }

// GetAsyncCmd is GET /cmd/async, /cmd-api/async: runs API_CMD in the
// background.
func GetAsyncCmd(w http.ResponseWriter, r *http.Request) { runAsync(w, r, false) }

// PostAsyncCmd is POST /cmd/async, /cmd-api/async: runs API_CMD followed by
// the body's argv in the background.
func PostAsyncCmd(w http.ResponseWriter, r *http.Request) { runAsync(w, r, true) }

// NotFound is the 404 payload.
func NotFound(w http.ResponseWriter, r *http.Request) {
	WriteError(w, r, http.StatusNotFound, "Not Found", nil)
}

// MethodNotAllowed is the 405 payload.
func MethodNotAllowed(w http.ResponseWriter, r *http.Request) {
	WriteError(w, r, http.StatusMethodNotAllowed, "Method Not Allowed", nil)
}
