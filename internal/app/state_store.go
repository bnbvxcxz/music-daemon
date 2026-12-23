package app

import (
	"context"
	"encoding/json"
	"fmt"
)

// stateGet decodes a typed value from preloaded daemon_state JSON or the database,
// returning explicit (value, exists, err) semantics so callers can distinguish
// a missing key from an explicitly stored empty value (e.g. an empty slice).
func stateGet[T any](ctx context.Context, b *StoreBackend, preloaded map[string]string, key string) (T, bool, error) {
	var out T
	if preloaded != nil {
		raw, ok := preloaded[key]
		if !ok {
			return out, false, nil
		}
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			return out, false, fmt.Errorf("unmarshal state %s: %w", key, err)
		}
		return out, true, nil
	}
	if b == nil || !b.st.HasDB() {
		return out, false, nil
	}
	found, err := b.st.State().GetJSON(ctx, key, &out)
	return out, found, err
}

// stateSet persists val under key in daemon_state and invalidates the settings cache
// so subsequent reads never observe stale cached configuration.
func stateSet(ctx context.Context, b *StoreBackend, key string, val any) error {
	if b == nil {
		return nil
	}
	b.invalidateSettingsCache()
	if !b.st.HasDB() {
		return nil
	}
	return b.st.State().SetJSON(ctx, key, val)
}
