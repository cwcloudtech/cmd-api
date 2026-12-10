// Package cid handles the correlation id (X-Cid header, like goocommerce,
// uprodit and sf-api): read from the inbound request or generated, stored on
// the context, echoed on the response and attached to every log line, span
// and Discord alert. An async command keeps the cid of the request that
// started it.
package cid

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strings"
)

// Header is the correlation id header.
const Header = "X-Cid"

type ctxKey struct{}

// Middleware settles the correlation id before anything logs it. It must be
// registered outermost.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.Header.Get(Header))
		if id == "" || len(id) > 128 {
			id = New()
		}
		w.Header().Set(Header, id)
		next.ServeHTTP(w, r.WithContext(With(r.Context(), id)))
	})
}

// New returns a fresh correlation id (32 hex chars).
func New() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "none"
	}
	return hex.EncodeToString(b)
}

// With stores id on the context.
func With(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, ctxKey{}, id)
}

// Get returns the context's correlation id, "" when absent.
func Get(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(ctxKey{}).(string)
	return id
}
