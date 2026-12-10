package handlers

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"

	"cmd-api/internal/cid"
	"cmd-api/internal/logger"
	"cmd-api/internal/utils"
)

// APIKeyHeader carries the API key when CMD_API_KEY is set.
const APIKeyHeader = "X-Api-Key"

// APIKey is CMD_API_KEY: optional, "" means no authentication.
func APIKey() string { return utils.GetEnv("CMD_API_KEY", "") }

// validKey compares in constant time (hashing first, so the length of the
// key doesn't leak either).
func validKey(given, expected string) bool {
	g, e := sha256.Sum256([]byte(given)), sha256.Sum256([]byte(expected))
	return subtle.ConstantTimeCompare(g[:], e[:]) == 1
}

// RequireAPIKey protects the command endpoints (and the MCP server) when
// CMD_API_KEY is set: the X-Api-Key header must match it, otherwise 401.
// Without CMD_API_KEY, everything stays open like the former versions.
func RequireAPIKey(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := APIKey()
		if key == "" {
			next.ServeHTTP(w, r)
			return
		}
		given := strings.TrimSpace(r.Header.Get(APIKeyHeader))
		if given == "" || !validKey(given, key) {
			reason := "invalid X-Api-Key header"
			if given == "" {
				reason = "missing X-Api-Key header"
			}
			logger.Quiet(r.Context(), "WARN", "[cmd-api] unauthorized "+r.Method+" "+r.URL.Path+": "+reason)
			w.Header().Set("WWW-Authenticate", `ApiKey header="X-Api-Key"`)
			WriteJSON(w, http.StatusUnauthorized, Failure{Status: "unauthorized", Reason: reason, Cid: cid.Get(r.Context())})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// MCPBearerKey lets the MCP clients which only send "Authorization: Bearer"
// use the API key there (like cwmerch): it's moved to X-Api-Key.
func MCPBearerKey(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && r.Header.Get(APIKeyHeader) == "" {
			if token = strings.TrimSpace(token); token != "" {
				r.Header.Set(APIKeyHeader, token)
				r.Header.Del("Authorization")
			}
		}
		next.ServeHTTP(w, r)
	})
}
