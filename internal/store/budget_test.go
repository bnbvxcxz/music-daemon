package store

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
)

func TestProviderBudgetNilSafeAndRetryAfter(t *testing.T) {
	pb := NewProviderBudget(nil)
	ctx := context.Background()

	if until, err := pb.CheckCooldown(ctx, "musicbrainz"); err != nil || !until.IsZero() {
		t.Fatalf("expected zero cooldown on nil DB, got err=%v until=%v", err, until)
	}
	if err := pb.Wait(ctx, "musicbrainz"); err != nil {
		t.Fatalf("expected nil Wait on nil DB, got %v", err)
	}
	pb.RecordResponse(ctx, "musicbrainz", http.StatusTooManyRequests, "5", time.Second)

	if got, ok := httpclient.ParseRetryAfter("12", time.Now()); !ok || got != 12*time.Second {
		t.Fatalf("ParseRetryAfter(12) = (%s, %v), want (12s, true)", got, ok)
	}
	if got, ok := httpclient.ParseRetryAfter("", time.Now()); ok || got != 0 {
		t.Fatalf("ParseRetryAfter('') = (%s, %v), want (0, false)", got, ok)
	}
}
