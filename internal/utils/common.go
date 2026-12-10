// Package utils holds the small helpers ported from the former Python
// utils/common.py, so the "empty" / "true" / "disabled" semantics of the
// environment variables stay exactly the same.
package utils

import (
	"os"
	"strconv"
	"strings"
)

var (
	emptyValues = []string{"", "null", "nil", "false", "none"}
	falseValues = []string{"false", "ko", "no", "off"}
)

func inLower(v string, values []string) bool {
	l := strings.ToLower(strings.TrimSpace(v))
	for _, c := range values {
		if c == l {
			return true
		}
	}
	return false
}

// IsEmpty is true for "", "null", "nil", "false" and "none" (any case).
func IsEmpty(v string) bool { return inLower(v, emptyValues) }

// IsNotEmpty is the opposite of IsEmpty.
func IsNotEmpty(v string) bool { return !IsEmpty(v) }

// IsTrue is true for a non empty value which isn't "false", "ko", "no" or "off".
func IsTrue(v string) bool { return IsNotEmpty(v) && !inLower(v, falseValues) }

// IsDisabled is true for an empty value or the "changeit" placeholder.
func IsDisabled(v string) bool { return IsEmpty(v) || strings.TrimSpace(v) == "changeit" }

// IsEnabled is the opposite of IsDisabled.
func IsEnabled(v string) bool { return !IsDisabled(v) }

// GetEnv returns the env var, or def when it's unset or blank.
func GetEnv(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// GetCmdAPIEnv resolves a FLASK_<name> variable of the former Flask version
// (i.e. FLASK_RUN_PORT) from CMD_API_<name> first (CMD_API_RUN_PORT), then
// FLASK_<name>, then def.
func GetCmdAPIEnv(name, def string) string {
	return GetEnv("CMD_API_"+name, GetEnv("FLASK_"+name, def))
}

// GetEnvInt returns the env var as an int, or def when unset or not numeric.
func GetEnvInt(key string, def int) int {
	if i, err := strconv.Atoi(GetEnv(key, "")); err == nil {
		return i
	}
	return def
}
