// Package command is the core of cmd-api, ported line by line from the
// former Flask api.py: it checks that API_CMD is defined, validates the argv
// sent in a POST body (ENABLE_ARGV, REGEXP_ARGV and the forbidden
// characters) and runs the command with /bin/sh -c, like Python's
// check_output(cmd, shell=True).
package command

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
)

// emptyValues are the Python is_empty values (compared lower-cased, not trimmed).
var emptyValues = []string{"", "null", "nil", "false", "none"}

// forbiddenChars can't appear in an argv checked against REGEXP_ARGV.
var forbiddenChars = []string{"'", "\"", "&", ";", "|", "\\", "$"}

// IsEmpty is the Python is_empty on a string: "", "null", "nil", "false"
// and "none" (any case) are empty.
func IsEmpty(v string) bool {
	l := strings.ToLower(v)
	for _, e := range emptyValues {
		if l == e {
			return true
		}
	}
	return false
}

// IsForbidden tells whether argv contains a shell metacharacter.
func IsForbidden(argv string) bool {
	for _, c := range forbiddenChars {
		if strings.Contains(argv, c) {
			return true
		}
	}
	return false
}

// APICmd is the API_CMD environment variable, "" when it's not defined (or
// "empty" in the Python sense).
func APICmd() string {
	v, ok := os.LookupEnv("API_CMD")
	if !ok || IsEmpty(v) {
		return ""
	}
	return v
}

// Refusal is a request which can't be executed: the HTTP status and the
// {"status", "reason"} payload of the Flask version.
type Refusal struct {
	Code   int
	Status string
	Reason string
}

func forbidden(reason string) *Refusal {
	return &Refusal{Code: 403, Status: "forbidden", Reason: reason}
}

// CheckDefined refuses when API_CMD isn't defined.
func CheckDefined() *Refusal {
	if APICmd() == "" {
		return forbidden("API_CMD is not defined for this instance")
	}
	return nil
}

// ParseArgv extracts the argv field of a POST body like Flask's
// request.get_json(force=True)["argv"] formatted with "{}": strings as they
// are, numbers as written, true as "True". A missing, null or "empty" argv
// (and false) is a 400 "missing argv argument".
func ParseArgv(body []byte) (string, *Refusal) {
	missing := &Refusal{Code: 400, Status: "bad_request", Reason: "missing argv argument"}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var payload map[string]any
	if err := dec.Decode(&payload); err != nil {
		return "", &Refusal{Code: 400, Status: "bad_request", Reason: "the body must be a JSON object"}
	}
	switch v := payload["argv"].(type) {
	case string:
		if IsEmpty(v) {
			return "", missing
		}
		return v, nil
	case json.Number:
		return v.String(), nil
	case bool:
		if v {
			return "True", nil
		}
		return "", missing
	case nil:
		return "", missing
	default:
		return "", &Refusal{Code: 400, Status: "bad_request", Reason: "argv must be a string"}
	}
}

var (
	regexpsMu sync.Mutex
	regexps   = map[string]*regexp.Regexp{}
)

// compile anchors the pattern at the start like Python's re.match (the
// compiled expressions are cached, REGEXP_ARGV doesn't change at runtime).
func compile(pattern string) (*regexp.Regexp, error) {
	regexpsMu.Lock()
	defer regexpsMu.Unlock()
	if re, ok := regexps[pattern]; ok {
		return re, nil
	}
	re, err := regexp.Compile(`^(?:` + pattern + `)`)
	if err != nil {
		return nil, err
	}
	regexps[pattern] = re
	return re, nil
}

// CheckArgv is check_argv_is_enabled: ENABLE_ARGV must be "enabled", and
// when REGEXP_ARGV is set argv must match it and contain no forbidden
// character. An invalid REGEXP_ARGV is returned as an error (a 500: it's a
// configuration mistake, not the caller's).
func CheckArgv(argv string) (*Refusal, error) {
	enable, ok := os.LookupEnv("ENABLE_ARGV")
	if !ok || IsEmpty(enable) || enable != "enabled" {
		shown := enable
		if !ok {
			shown = "None"
		}
		return forbidden(fmt.Sprintf("ENABLE_ARGV is not enabled : value = %s", shown)), nil
	}
	pattern, ok := os.LookupEnv("REGEXP_ARGV")
	if !ok || IsEmpty(pattern) {
		return nil, nil
	}
	re, err := compile(pattern)
	if err != nil {
		return nil, fmt.Errorf("invalid REGEXP_ARGV %q: %w", pattern, err)
	}
	if re.MatchString(argv) && !IsForbidden(argv) {
		return nil, nil
	}
	return forbidden(fmt.Sprintf("Args %s are not matching %s", argv, pattern)), nil
}

// Line is the command line: API_CMD, followed by argv when there's one.
func Line(argv string) string {
	if argv == "" {
		return APICmd()
	}
	return APICmd() + " " + argv
}

// Error is a command which exited with a non zero status (or couldn't start).
type Error struct {
	Line   string
	Output string
	Err    error
}

func (e *Error) Error() string {
	return fmt.Sprintf("command %q failed: %v, output = %q", e.Line, e.Err, e.Output)
}

func (e *Error) Unwrap() error { return e.Err }

// Run executes the line with /bin/sh -c and returns its stdout (stderr goes
// to the container's stderr, like check_output). The command isn't bound to
// the request: like the Flask version it keeps running if the client leaves.
func Run(ctx context.Context, line string) (string, error) {
	cmd := exec.CommandContext(context.WithoutCancel(ctx), "/bin/sh", "-c", line)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return out.String(), &Error{Line: line, Output: out.String(), Err: err}
	}
	return out.String(), nil
}

var running sync.WaitGroup

// Async runs fn in the background; Wait waits for every one of them (used
// on shutdown).
func Async(fn func()) {
	running.Go(fn)
}

// Wait blocks until every async command finished or ctx is done.
func Wait(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		running.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}
