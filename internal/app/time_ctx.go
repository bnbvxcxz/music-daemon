package app

import (
	"context"
	"time"
)

type ctxLocationKey struct{}

// WithRequestLocation attaches the user's preferred time.Location to ctx.
func WithRequestLocation(ctx context.Context, loc *time.Location) context.Context {
	if loc == nil {
		loc = time.UTC
	}
	return context.WithValue(ctx, ctxLocationKey{}, loc)
}

// LocationFromContext returns the time.Location attached to ctx, or time.UTC.
func LocationFromContext(ctx context.Context) *time.Location {
	if ctx != nil {
		if loc, ok := ctx.Value(ctxLocationKey{}).(*time.Location); ok && loc != nil {
			return loc
		}
	}
	return time.UTC
}

// FormatTimeInCtx formats t in the context's time.Location.
func FormatTimeInCtx(ctx context.Context, t time.Time, layout string) string {
	if t.IsZero() {
		return ""
	}
	return t.In(LocationFromContext(ctx)).Format(layout)
}
