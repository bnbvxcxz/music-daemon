// Package domain provides context actor attribution helpers shared across
// web handlers and background workers without creating package cycles.
package domain

import (
	"context"
	"strings"
)

type actorContextKey struct{}

// WithActor attaches a non-empty actor/username to ctx.
func WithActor(ctx context.Context, actor string) context.Context {
	actor = strings.TrimSpace(actor)
	if actor == "" {
		return ctx
	}
	return context.WithValue(ctx, actorContextKey{}, actor)
}

// ActorFromContext returns the actor/username attached to ctx, if any.
func ActorFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(actorContextKey{}).(string); ok {
		return v
	}
	return ""
}
