package app

import (
	"context"
	"testing"
)

func TestImportDefaultsPersistInPostgres(t *testing.T) {
	st := openTestPostgres(t)
	ctx := context.Background()
	be := NewStoreBackend(ctx, st, nil, nil, nil)

	// Unset state returns graceful defaults.
	got := be.GetImportDefaults(ctx)
	wantDefault := ImportDefaults{
		AutoImport: false,
		Duplicates: "skip",
		CoverArt:   "mb",
		TargetRoot: "promote",
	}
	if got != wantDefault {
		t.Fatalf("unset GetImportDefaults = %+v, want %+v", got, wantDefault)
	}

	// Save custom values and verify fresh read returns them.
	custom := ImportDefaults{
		AutoImport: true,
		Duplicates: "edition",
		CoverArt:   "local",
		TargetRoot: "staging",
	}
	if err := be.SaveImportDefaults(ctx, custom); err != nil {
		t.Fatalf("SaveImportDefaults: %v", err)
	}
	got = be.GetImportDefaults(ctx)
	if got != custom {
		t.Fatalf("persisted GetImportDefaults = %+v, want %+v", got, custom)
	}

	// Invalid values normalize to safe defaults.
	if err := be.SaveImportDefaults(ctx, ImportDefaults{
		AutoImport: false,
		Duplicates: "bogus",
		CoverArt:   "unknown",
		TargetRoot: "nowhere",
	}); err != nil {
		t.Fatalf("SaveImportDefaults invalid: %v", err)
	}
	got = be.GetImportDefaults(ctx)
	if got != wantDefault {
		t.Fatalf("normalized GetImportDefaults = %+v, want %+v", got, wantDefault)
	}
}
