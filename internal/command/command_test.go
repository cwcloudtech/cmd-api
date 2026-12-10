package command

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestIsEmpty(t *testing.T) {
	for _, v := range []string{"", "null", "NIL", "False", "none"} {
		if !IsEmpty(v) {
			t.Errorf("%q must be empty", v)
		}
	}
	for _, v := range []string{" ", "-a", "0", "true"} {
		if IsEmpty(v) {
			t.Errorf("%q must not be empty", v)
		}
	}
}

func TestParseArgv(t *testing.T) {
	ok := map[string]string{
		`{"argv": "-a"}`: "-a",
		`{"argv": 12}`:   "12",
		`{"argv": true}`: "True",
	}
	for body, want := range ok {
		if got, ref := ParseArgv([]byte(body)); ref != nil || got != want {
			t.Errorf("%s: %q %+v", body, got, ref)
		}
	}
	for _, body := range []string{`{}`, `{"argv": ""}`, `{"argv": null}`, `{"argv": false}`, `{"argv": "None"}`, `not json`, `{"argv": ["-a"]}`} {
		if _, ref := ParseArgv([]byte(body)); ref == nil || ref.Code != 400 || ref.Status != "bad_request" {
			t.Errorf("%s must be a 400: %+v", body, ref)
		}
	}
}

func TestCheckDefined(t *testing.T) {
	t.Setenv("API_CMD", "")
	if ref := CheckDefined(); ref == nil || ref.Code != 403 || ref.Reason != "API_CMD is not defined for this instance" {
		t.Fatalf("%+v", ref)
	}
	t.Setenv("API_CMD", "ls")
	if ref := CheckDefined(); ref != nil {
		t.Fatalf("%+v", ref)
	}
}

func TestCheckArgv(t *testing.T) {
	t.Setenv("ENABLE_ARGV", "disabled")
	if ref, _ := CheckArgv("-a"); ref == nil || ref.Reason != "ENABLE_ARGV is not enabled : value = disabled" {
		t.Fatalf("%+v", ref)
	}

	t.Setenv("ENABLE_ARGV", "enabled")
	t.Setenv("REGEXP_ARGV", "")
	// without regexp every argv is accepted (like the Flask version)
	if ref, err := CheckArgv("-a; rm -rf /"); ref != nil || err != nil {
		t.Fatalf("%+v %v", ref, err)
	}

	t.Setenv("REGEXP_ARGV", `^\-[al]+$`)
	for _, argv := range []string{"-a", "-la"} {
		if ref, err := CheckArgv(argv); ref != nil || err != nil {
			t.Errorf("%q: %+v %v", argv, ref, err)
		}
	}
	for _, argv := range []string{"-x", "a"} {
		if ref, _ := CheckArgv(argv); ref == nil || ref.Code != 403 || !strings.Contains(ref.Reason, "are not matching") {
			t.Errorf("%q: %+v", argv, ref)
		}
	}

	// re.match anchors at the start only, forbidden chars are refused
	t.Setenv("REGEXP_ARGV", `\-a`)
	if ref, _ := CheckArgv("-a whatever"); ref != nil {
		t.Errorf("prefix match must be accepted: %+v", ref)
	}
	for _, argv := range []string{"-a;ls", "-a|ls", "-a $HOME", "-a 'x'", "-a & ls", `-a \n`, `-a "x"`} {
		if ref, _ := CheckArgv(argv); ref == nil {
			t.Errorf("%q must be forbidden", argv)
		}
	}

	t.Setenv("REGEXP_ARGV", `(`)
	if _, err := CheckArgv("-a"); err == nil {
		t.Error("an invalid regexp must be an error")
	}
}

func TestRun(t *testing.T) {
	t.Setenv("API_CMD", "echo hello")
	out, err := Run(context.Background(), Line("world"))
	if err != nil || out != "hello world\n" {
		t.Fatalf("%q %v", out, err)
	}
	out, err = Run(context.Background(), "echo partial; exit 3")
	var cmdErr *Error
	if !errors.As(err, &cmdErr) || out != "partial\n" {
		t.Fatalf("%q %v", out, err)
	}
}
