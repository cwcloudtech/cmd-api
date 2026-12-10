package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"

	"cmd-api/internal/cid"
	"cmd-api/internal/command"
	"cmd-api/internal/logger"
	"cmd-api/internal/metrics"
	"cmd-api/internal/utils"
)

// The MCP server (Model Context Protocol, streamable HTTP without sessions),
// like cwmerch's: POST /v1/ai/mcp gives an external LLM (Claude Desktop, an
// IDE, an agent) the tool to run the command, synchronously by default or in
// the background, and the skills describing the command and the API. The
// tool goes through exactly the same checks as the HTTP endpoints (API_CMD,
// ENABLE_ARGV, REGEXP_ARGV, forbidden characters), with the same metrics,
// logs and Discord notices; with CMD_API_KEY set, the MCP client must send
// it (X-Api-Key, or Authorization: Bearer).

var mcpVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

const mcpMaxBody = 4 << 20

const (
	mcpToolSkill  = "cmd_api_skill"
	mcpToolRun    = "cmd_api_run"
	mcpPromptName = "cmd_api_assistant"
)

const mcpInstructions = "cmd-api exposes one shell command as an API. Call cmd_api_skill first: it describes the command, the arguments it accepts " +
	"and the HTTP API (also available as resources and as the cmd_api_assistant prompt). Then use cmd_api_run to run the command, synchronously " +
	"(default, you get its output) or with async=true (it runs in the background, its output goes to the server logs). Running the command can " +
	"change things: before running it, show the user the exact command line given by the skill (with the arguments appended, if any) in a code " +
	"block, i.e. \"This will run the following command:\" then the code block, ask \"Do you want to continue?\" and only run it once they agree. When a run " +
	"is refused, say why and don't retry with other arguments to get around the restriction. When the instance has no arguments configured (the skill " +
	"says so, and cmd_api_run has no argv parameter), always run the command without arguments: never add argv, options, file names or " +
	"subcommands, even if the user asks for them (tell them the instance doesn't take any). Never repeat nor keep an API key or any other credential."

// argvEnabled tells whether the instance accepts arguments (ENABLE_ARGV=enabled).
func argvEnabled() bool {
	enable, _ := envLookup("ENABLE_ARGV")
	return enable == "enabled"
}

// CommandDescription is CMD_API_DESCRIPTION: optional, what the command does,
// in the skill given to the MCP clients.
func CommandDescription() string { return utils.GetEnv("CMD_API_DESCRIPTION", "") }

// commandSkill describes the configured command, read at call time, with
// the exact command line (API_CMD), so the agent shows the user what will
// run before asking for their agreement. Secrets don't belong in API_CMD:
// reference environment variables instead (expanded by the shell at run
// time, so only their name is shown).
func commandSkill() string {
	var b strings.Builder
	b.WriteString("# cmd-api: the command\n\n")
	if d := CommandDescription(); d != "" {
		b.WriteString("What the command does: " + d + "\n\n")
	} else {
		b.WriteString("The administrator didn't describe the command (CMD_API_DESCRIPTION): ask the user what it does before running it.\n\n")
	}
	if cmd := command.APICmd(); cmd == "" {
		b.WriteString("**No command is configured on this instance (API_CMD): every run is refused.**\n\n")
	} else {
		b.WriteString("## The command line\n\nThe command run by this instance is exactly:\n\n" + codeBlock(cmd))
		if argvEnabled() {
			b.WriteString("followed by the `argv` arguments, if any (a space between them).\n")
		}
		b.WriteString("\n**Before every run**, show it to the user (with the arguments appended, if any) and ask for their agreement, i.e.:\n\n" +
			"> This will run the following command:\n>\n" + quoteLines(codeBlock(cmd)) + ">\n> Do you want to continue?\n\n" +
			"Answer in the user's language, and only call cmd_api_run once they agreed. After the run, format the output for them in Markdown (a short summary first, then the relevant details as lists or tables, i.e. the space reclaimed, what was deleted).\n\n")
	}
	b.WriteString("## Running it with the cmd_api_run tool\n\n")
	b.WriteString("* `async` (boolean, default `false`): `false` waits for the command and answers its standard output; `true` starts it in the background and answers right away (the output only goes to the server logs). Use `true` for long commands.\n")
	if !argvEnabled() {
		b.WriteString("* `argv`: **no arguments are configured on this instance** (ENABLE_ARGV isn't `enabled`): always run the command **without arguments**, i.e. `{}` or `{\"async\": true}`. Don't pass `argv` at all, and don't put options, file names or subcommands anywhere, even if the user asks for them: the command runs exactly as configured, any argument is refused. If the user wants other arguments, tell them the administrator must enable them (ENABLE_ARGV, REGEXP_ARGV).\n")
	} else if re, _ := envLookup("REGEXP_ARGV"); re != "" && !command.IsEmpty(re) {
		fmt.Fprintf(&b, "* `argv` (string, optional): arguments appended to the command. They must match the regular expression `%s` (anchored at the start) and can't contain any of `' \" & ; | \\ $`.\n", re)
	} else {
		b.WriteString("* `argv` (string, optional): arguments appended to the command. No regular expression restricts them on this instance: be extra careful, they're passed to a shell.\n")
	}
	b.WriteString("\nThe answer is JSON: `{\"status\":\"ok\",\"executed\":true,\"details\":\"<output>\"}` (synchronous), `{\"status\":\"ok\",\"executed\":true,\"async\":true}` (asynchronous), or `{\"status\":\"forbidden\"|\"bad_request\"|\"error\",\"reason\":\"...\",\"cid\":\"...\"}` when the run was refused or the command failed (its output is then only in the server logs, under this cid).\n")
	return b.String()
}

// apiSkill describes the HTTP API, for the clients which call it directly.
const apiSkill = "# cmd-api: the HTTP API\n\n" +
	"Every endpoint also answers with the `/v1` prefix (i.e. `/v1/cmd` or `/cmd`), with or without trailing slash. When the instance has an API key (CMD_API_KEY), the command endpoints and `/v1/ai/mcp` need the `X-Api-Key` header, otherwise they answer 401.\n\n" +
	"* `GET /v1/cmd` (or `/v1/cmd-api`): runs the command, answers `{\"status\":\"ok\",\"executed\":true,\"details\":\"<output>\"}`\n" +
	"* `POST /v1/cmd` with `{\"argv\": \"<arguments>\"}`: runs the command followed by the arguments (needs ENABLE_ARGV=enabled, checked against REGEXP_ARGV)\n" +
	"* `GET /v1/cmd/async` and `POST /v1/cmd/async`: same in the background, answers `{\"status\":\"ok\",\"executed\":true,\"async\":true}`\n" +
	"* `GET /v1/health`: `{\"status\":\"ok\",\"alive\":true}`; `GET /v1/manifest`: the deployed version; `GET /v1/metrics`: Prometheus metrics; `GET /openapi.json`: the OpenAPI document\n\n" +
	"Errors: 400 `bad_request` (argv missing), 401 `unauthorized` (API key), 403 `forbidden` (no command, arguments disabled or not matching), 500 `error` (the command failed: generic reason and a `cid`, the output is in the logs).\n"

func mcpSkills() []struct{ uri, name, title, description, text string } {
	return []struct{ uri, name, title, description, text string }{
		{"cmd-api://skills/command", "command", "cmd-api command", "What the command does and how to run it with cmd_api_run", commandSkill()},
		{"cmd-api://skills/api", "api", "cmd-api HTTP API", "The HTTP endpoints, their payloads and errors", apiSkill},
	}
}

func allSkills() string {
	var parts []string
	for _, k := range mcpSkills() {
		parts = append(parts, k.text)
	}
	return strings.Join(parts, "\n")
}

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpError       `json:"error,omitempty"`
}

// MCPRequestDoc documents the JSON-RPC body of POST /v1/ai/mcp.
type MCPRequestDoc struct {
	JSONRPC string         `json:"jsonrpc" example:"2.0"`
	ID      int            `json:"id" example:"1"`
	Method  string         `json:"method" doc:"initialize, ping, tools/list, tools/call (cmd_api_skill, cmd_api_run), resources/list, resources/read, prompts/list, prompts/get" example:"tools/call"`
	Params  map[string]any `json:"params" doc:"i.e. {\"name\":\"cmd_api_run\",\"arguments\":{\"argv\":\"-a\",\"async\":false}}"`
}

// MCPResponseDoc documents the JSON-RPC answer.
type MCPResponseDoc struct {
	JSONRPC string         `json:"jsonrpc" example:"2.0"`
	ID      int            `json:"id" example:"1"`
	Result  map[string]any `json:"result,omitempty"`
	Error   *mcpError      `json:"error,omitempty"`
}

func mcpFail(id json.RawMessage, code int, message string) *mcpResponse {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	return &mcpResponse{JSONRPC: "2.0", ID: id, Error: &mcpError{Code: code, Message: message}}
}

// NewMCPHandler is POST /v1/ai/mcp (and /ai/mcp).
func NewMCPHandler(version string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, s := span(r, "cmd-api-mcp-route")
		defer s.End()
		r = r.WithContext(ctx)
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, mcpMaxBody))
		if err != nil {
			WriteJSON(w, http.StatusRequestEntityTooLarge, mcpFail(nil, -32600, "The request is too large"))
			return
		}
		raw = bytes.TrimSpace(raw)
		if len(raw) > 0 && raw[0] == '[' { // a batch (2025-03-26)
			var batch []mcpRequest
			if json.Unmarshal(raw, &batch) != nil || len(batch) == 0 || len(batch) > 20 {
				WriteJSON(w, http.StatusBadRequest, mcpFail(nil, -32600, "Invalid batch"))
				return
			}
			out := []*mcpResponse{}
			for _, req := range batch {
				if resp := mcpHandle(r, version, req); resp != nil {
					out = append(out, resp)
				}
			}
			if len(out) == 0 {
				w.WriteHeader(http.StatusAccepted)
				return
			}
			WriteJSON(w, http.StatusOK, out)
			return
		}
		var req mcpRequest
		if json.Unmarshal(raw, &req) != nil {
			WriteJSON(w, http.StatusBadRequest, mcpFail(nil, -32700, "Parse error"))
			return
		}
		resp := mcpHandle(r, version, req)
		if resp == nil { // a notification
			w.WriteHeader(http.StatusAccepted)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}
}

// MCPNoStream answers GET and DELETE: no server stream, no session.
func MCPNoStream(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Allow", http.MethodPost)
	WriteJSON(w, http.StatusMethodNotAllowed, mcpFail(nil, -32000, "Use POST: this server has no stream nor session"))
}

// mcpHandle answers one message (nil: a notification, nothing to answer).
func mcpHandle(r *http.Request, version string, req mcpRequest) *mcpResponse {
	if len(req.ID) == 0 || string(req.ID) == "null" {
		return nil
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		return mcpFail(req.ID, -32600, "Invalid request")
	}
	ok := func(result any) *mcpResponse { return &mcpResponse{JSONRPC: "2.0", ID: req.ID, Result: result} }
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		v := mcpVersions[0]
		for _, candidate := range mcpVersions {
			if candidate == p.ProtocolVersion {
				v = candidate
			}
		}
		return ok(map[string]any{"protocolVersion": v, "capabilities": map[string]any{"tools": map[string]any{}, "resources": map[string]any{}, "prompts": map[string]any{}},
			"serverInfo": map[string]any{"name": "cmd-api", "title": "cmd-api", "version": version}, "instructions": mcpInstructions})
	case "ping":
		return ok(map[string]any{})
	case "tools/list":
		return ok(map[string]any{"tools": mcpTools()})
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(req.Params, &p) != nil {
			return mcpFail(req.ID, -32602, "Invalid params")
		}
		var (
			text    string
			isError bool
		)
		switch p.Name {
		case mcpToolSkill:
			text = allSkills()
		case mcpToolRun:
			text, isError = mcpRun(r, p.Arguments)
		default:
			return mcpFail(req.ID, -32602, "Unknown tool: "+p.Name)
		}
		return ok(map[string]any{"content": []map[string]any{{"type": "text", "text": text}}, "isError": isError})
	case "resources/list":
		list := []map[string]any{}
		for _, k := range mcpSkills() {
			list = append(list, map[string]any{"uri": k.uri, "name": k.name, "title": k.title, "description": k.description, "mimeType": "text/markdown"})
		}
		return ok(map[string]any{"resources": list})
	case "resources/templates/list":
		return ok(map[string]any{"resourceTemplates": []any{}})
	case "resources/read":
		var p struct {
			URI string `json:"uri"`
		}
		_ = json.Unmarshal(req.Params, &p)
		for _, k := range mcpSkills() {
			if k.uri == p.URI {
				return ok(map[string]any{"contents": []map[string]any{{"uri": k.uri, "mimeType": "text/markdown", "text": k.text}}})
			}
		}
		return mcpFail(req.ID, -32002, "Resource not found")
	case "prompts/list":
		return ok(map[string]any{"prompts": []map[string]any{{"name": mcpPromptName, "title": "cmd-api assistant",
			"description": "Run the command of this cmd-api instance: its skills (the command and the HTTP API)"}}})
	case "prompts/get":
		var p struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(req.Params, &p)
		if p.Name != mcpPromptName {
			return mcpFail(req.ID, -32602, "Unknown prompt: "+p.Name)
		}
		return ok(map[string]any{"description": "Run the command of this cmd-api instance", "messages": []map[string]any{{"role": "user",
			"content": map[string]any{"type": "text", "text": mcpInstructions + "\n\n" + allSkills()}}}})
	}
	return mcpFail(req.ID, -32601, "Method not found: "+req.Method)
}

func mcpTools() []map[string]any {
	// without arguments configured, cmd_api_run has no argv parameter at all,
	// so the agents run the command as it is
	props := map[string]any{
		"async": map[string]any{"type": "boolean", "description": "false (default): wait and get the output; true: run it in the background, the output goes to the server logs", "default": false},
	}
	runDesc := "Runs the command of this cmd-api instance, synchronously (default, answers its output) or in the background (async=true). Tell the user what will run and get their agreement first."
	if argvEnabled() {
		props["argv"] = map[string]any{"type": "string", "description": "Optional arguments appended to the command (they must match the rules given by cmd_api_skill)"}
	} else {
		runDesc += " This instance takes no arguments: call it without argv (i.e. {} or {\"async\": true}), the command runs exactly as configured."
	}
	return []map[string]any{
		{
			"name": mcpToolSkill, "title": "cmd-api skills",
			"annotations": map[string]any{"readOnlyHint": true, "openWorldHint": false},
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
			"description": "The skills of this cmd-api instance: what the command does, the arguments it accepts and the HTTP API. Read it once, before cmd_api_run.",
		},
		{
			"name": mcpToolRun, "title": "Run the command",
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": false, "openWorldHint": true},
			"inputSchema": map[string]any{"type": "object", "properties": props},
			"description": runDesc,
		},
	}
}

// mcpRun is the cmd_api_run tool: the same checks, execution, metrics and
// notices as the HTTP endpoints. The answer is the endpoint's JSON payload.
func mcpRun(r *http.Request, raw json.RawMessage) (string, bool) {
	ctx := r.Context()
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = json.RawMessage("{}")
	}
	var args struct {
		Argv  any  `json:"argv"`
		Async bool `json:"async"`
	}
	asJSON := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	if json.Unmarshal(raw, &args) != nil {
		return asJSON(Failure{Status: "bad_request", Reason: "invalid arguments: expected {\"argv\": string, \"async\": boolean}", Cid: cid.Get(ctx)}), true
	}
	mode := "sync"
	if args.Async {
		mode = "async"
	}
	// an absent, null or empty argv runs the command without arguments (the
	// GET endpoints); anything else goes through the argv checks (POST)
	argvBody, _ := json.Marshal(map[string]any{"argv": args.Argv})
	_, missing := command.ParseArgv(argvBody)
	inv := invocation{mode: mode, post: missing == nil}

	ref, err := validate(&inv, func() (string, *command.Refusal) { return command.ParseArgv(argvBody) })
	if err != nil {
		metrics.CommandRefused(ctx, inv.mode, inv.post, "error")
		WriteErrorLog(r, err)
		return asJSON(Failure{Status: "error", Reason: "Internal server error", Cid: cid.Get(ctx)}), true
	}
	if ref != nil {
		refused(ctx, r, inv, ref)
		return asJSON(Failure{Status: ref.Status, Reason: ref.Reason, Cid: cid.Get(ctx)}), true
	}
	if args.Async {
		startAsync(ctx, r, inv)
		return asJSON(AsyncResult{Status: "ok", Executed: true, Async: true}), false
	}
	out, err := execute(ctx, r, inv)
	if err != nil {
		reason := "the command failed, its output is in the server logs (cid " + cid.Get(ctx) + ")"
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			reason = fmt.Sprintf("the command exited with status %d, its output is in the server logs (cid %s)", exitErr.ExitCode(), cid.Get(ctx))
		}
		return asJSON(Failure{Status: "error", Reason: reason, Cid: cid.Get(ctx)}), true
	}
	return asJSON(CmdResult{Status: "ok", Executed: true, Details: out}), false
}

// envLookup is os.LookupEnv (kept here so the skill reads the same values as
// the checks).
func envLookup(key string) (string, bool) { return os.LookupEnv(key) }

// WriteErrorLog logs and notifies a server error that is answered elsewhere
// (i.e. inside an MCP tool result).
func WriteErrorLog(r *http.Request, err error) {
	logger.Msg(r.Context(), "ERROR", fmt.Sprintf("[api] 500 on %s %s: %v", r.Method, r.URL.Path, err))
}

// codeBlock is a fenced Markdown code block, the fence longer than any
// backtick run of the text.
func codeBlock(text string) string {
	fence := "```"
	for strings.Contains(text, fence) {
		fence += "`"
	}
	return fence + "\n" + text + "\n" + fence + "\n"
}

// quoteLines prefixes every line with "> " (a Markdown quote).
func quoteLines(text string) string {
	var b strings.Builder
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		b.WriteString("> " + line + "\n")
	}
	return b.String()
}
