package store

import "testing"

func TestSecretEncryptionRoundTripAndLegacyPlaintext(t *testing.T) {
	key, err := ParseMasterKey("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil || len(key) != 32 {
		t.Fatalf("ParseMasterKey hex failed: len=%d err=%v", len(key), err)
	}

	enc, err := EncryptSecret(key, "super-secret-token")
	if err != nil {
		t.Fatalf("EncryptSecret: %v", err)
	}
	if enc == "super-secret-token" || len(enc) < 10 {
		t.Fatalf("expected encrypted payload, got %q", enc)
	}

	dec, err := DecryptSecret(key, enc)
	if err != nil {
		t.Fatalf("DecryptSecret: %v", err)
	}
	if dec != "super-secret-token" {
		t.Fatalf("DecryptSecret = %q, want %q", dec, "super-secret-token")
	}

	// Legacy plaintext values without prefix pass through unchanged.
	plain, err := DecryptSecret(key, "legacy-plaintext-key")
	if err != nil || plain != "legacy-plaintext-key" {
		t.Fatalf("DecryptSecret legacy = (%q, %v)", plain, err)
	}

	// Wrong key fails decryption.
	wrongKey, _ := ParseMasterKey("another-passphrase")
	if _, err := DecryptSecret(wrongKey, enc); err == nil {
		t.Fatalf("expected wrong key to fail decryption")
	}
}
