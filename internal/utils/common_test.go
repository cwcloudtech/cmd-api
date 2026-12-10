package utils

import "testing"

func TestGetCmdAPIEnv(t *testing.T) {
	t.Setenv("CMD_API_RUN_PORT", "")
	t.Setenv("FLASK_RUN_PORT", "")
	if v := GetCmdAPIEnv("RUN_PORT", "8080"); v != "8080" {
		t.Errorf("default: %q", v)
	}
	t.Setenv("FLASK_RUN_PORT", "5000")
	if v := GetCmdAPIEnv("RUN_PORT", "8080"); v != "5000" {
		t.Errorf("FLASK_ fallback: %q", v)
	}
	t.Setenv("CMD_API_RUN_PORT", "9000")
	if v := GetCmdAPIEnv("RUN_PORT", "8080"); v != "9000" {
		t.Errorf("CMD_API_ precedence: %q", v)
	}
}
