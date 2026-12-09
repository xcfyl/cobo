package agent

import (
	"context"
	"strings"
)

type sessionCacheKeyContextKey struct{}

// WithSessionCacheKey attaches a stable prompt cache key (such as a session ID)
// to the model request context.
func WithSessionCacheKey(ctx context.Context, sessionID string) context.Context {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" && SessionCacheKey(ctx) == "" {
		return ctx
	}
	return context.WithValue(ctx, sessionCacheKeyContextKey{}, sessionID)
}

// SessionCacheKey reads the prompt cache identity for a provider request.
func SessionCacheKey(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(sessionCacheKeyContextKey{}).(string)
	return v
}
