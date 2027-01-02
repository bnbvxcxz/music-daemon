package app

import (
	"context"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/store"
)

func TestStoreBackendSharesSingleBudgetedAcoustIDClient(t *testing.T) {
	b := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	pb := &store.ProviderBudget{}
	b.SetProviderBudget(pb)

	c1 := b.acoustIDClient(context.Background())
	c2 := b.acoustIDClient(context.Background())
	if c1 == nil || c1 != c2 {
		t.Fatalf("expected shared AcoustIDClient instance, got %p vs %p", c1, c2)
	}
	if c1.Budget == nil {
		t.Fatal("expected ProviderBudget attached to shared AcoustIDClient")
	}
}
