package app

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

const pbkdf2Iterations = 100000

// AuthRecord represents AuthRecord data.
type AuthRecord struct {
	Username     string `json:"username"`
	PasswordHash string `json:"password_hash"` // pbkdf2_sha256$<salt_hex>$<hash_hex>
	SecretHex    string `json:"secret_hex"`
	SetupDone    bool   `json:"setup_done"`
}

// HashPasswordPBKDF2 hashes a password using PBKDF2-HMAC-SHA256.
func HashPasswordPBKDF2(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate password salt: %w", err)
	}
	dk := pbkdf2SHA256([]byte(password), salt, pbkdf2Iterations, 32)
	return fmt.Sprintf("pbkdf2_sha256$%s$%s", hex.EncodeToString(salt), hex.EncodeToString(dk)), nil
}

// VerifyPasswordPBKDF2 verifies a password against a PBKDF2-HMAC-SHA256 hash.
func VerifyPasswordPBKDF2(password, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 3 || parts[0] != "pbkdf2_sha256" {
		return false
	}
	salt, err := hex.DecodeString(parts[1])
	if err != nil {
		return false
	}
	want, err := hex.DecodeString(parts[2])
	if err != nil {
		return false
	}
	got := pbkdf2SHA256([]byte(password), salt, pbkdf2Iterations, len(want))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// VerifyUserPasswordHash verifies a password against PBKDF2 or legacy SHA-256 hashes.
func VerifyUserPasswordHash(encoded, password string) bool {
	if strings.HasPrefix(encoded, "pbkdf2_sha256$") {
		return VerifyPasswordPBKDF2(password, encoded)
	}
	parts := strings.Split(encoded, "$")
	if len(parts) != 3 || parts[0] != "sha256" {
		return false
	}
	salt, err := hex.DecodeString(parts[1])
	if err != nil {
		return false
	}
	expected, err := hex.DecodeString(parts[2])
	if err != nil {
		return false
	}
	sum := sha256.Sum256(append(append([]byte(nil), salt...), []byte(password)...))
	return subtle.ConstantTimeCompare(sum[:], expected) == 1
}

func pbkdf2SHA256(password, salt []byte, iter, keyLen int) []byte {
	prf := func(key, data []byte) []byte {
		h := hmac.New(sha256.New, key)
		h.Write(data)
		return h.Sum(nil)
	}
	numBlocks := (keyLen + sha256.Size - 1) / sha256.Size
	var dk []byte
	for block := 1; block <= numBlocks; block++ {
		var buf [4]byte
		buf[0] = byte(block >> 24)
		buf[1] = byte(block >> 16)
		buf[2] = byte(block >> 8)
		buf[3] = byte(block)
		u := prf(password, append(append([]byte(nil), salt...), buf[:]...))
		t := append([]byte(nil), u...)
		for i := 2; i <= iter; i++ {
			u = prf(password, u)
			for j := range t {
				t[j] ^= u[j]
			}
		}
		dk = append(dk, t...)
	}
	return dk[:keyLen]
}

// ListUsers returns all configured user accounts.
func (b *StoreBackend) ListUsers(ctx context.Context) ([]UserRow, error) {
	if !b.st.HasDB() {
		return nil, nil
	}
	recs, err := b.st.Users().List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]UserRow, 0, len(recs))
	for _, r := range recs {
		out = append(out, UserRow{
			ID:        r.ID,
			Username:  r.Username,
			Role:      r.Role,
			CreatedAt: r.CreatedAt,
		})
	}
	return out, nil
}

// CreateUser implements CreateUser.
func (b *StoreBackend) CreateUser(ctx context.Context, username, password, role string) error {
	if !b.st.HasDB() {
		return fmt.Errorf("store unavailable")
	}
	username = strings.TrimSpace(username)
	role = strings.ToLower(strings.TrimSpace(role))
	if role != "admin" {
		role = "member"
	}
	if username == "" || len(password) < 4 {
		return fmt.Errorf("username required and password must be at least 4 characters")
	}
	hash, err := HashPasswordPBKDF2(password)
	if err != nil {
		return err
	}
	b.invalidateSettingsCache()
	return b.st.Users().Create(ctx, username, hash, role)
}

// DeleteUser implements DeleteUser.
func (b *StoreBackend) DeleteUser(ctx context.Context, id int64) error {
	if !b.st.HasDB() {
		return fmt.Errorf("store unavailable")
	}
	b.invalidateSettingsCache()
	return b.st.Users().Delete(ctx, id)
}

// VerifyUserPassword implements VerifyUserPassword.
func (b *StoreBackend) VerifyUserPassword(ctx context.Context, username, password string) (string, bool) {
	if !b.st.HasDB() {
		return "", false
	}
	cleanUser := strings.TrimSpace(username)
	u, ok, err := b.st.Users().GetByUsername(ctx, cleanUser)
	if err != nil || !ok {
		return "", false
	}
	if !VerifyUserPasswordHash(u.PasswordHash, password) {
		return "", false
	}
	// Transparently upgrade legacy single-round SHA-256 hashes to PBKDF2 on login.
	if strings.HasPrefix(u.PasswordHash, "sha256$") {
		if upgraded, herr := HashPasswordPBKDF2(password); herr == nil {
			_ = b.st.Users().UpdatePasswordHash(ctx, cleanUser, upgraded)
		}
	}
	return u.Role, true
}

// IsAdminUser implements IsAdminUser.
func (b *StoreBackend) IsAdminUser(ctx context.Context, username string) bool {
	if !b.st.HasDB() {
		return false
	}
	u, ok, err := b.st.Users().GetByUsername(ctx, strings.TrimSpace(username))
	return err == nil && ok && strings.EqualFold(u.Role, "admin")
}

// GetUserPreferences returns saved UI preferences for username, or zero value if none/unavailable.
func (b *StoreBackend) GetUserPreferences(ctx context.Context, username string) (UserPreferences, error) {
	if !b.st.HasDB() || strings.TrimSpace(username) == "" {
		return UserPreferences{}, nil
	}
	raw, err := b.st.Users().GetPreferences(ctx, username)
	if err != nil || len(raw) == 0 {
		return UserPreferences{}, err
	}
	var prefs UserPreferences
	if err := json.Unmarshal(raw, &prefs); err != nil {
		return UserPreferences{}, fmt.Errorf("unmarshal user preferences: %w", err)
	}
	return prefs, nil
}

// SaveUserPreferences persists UI preferences for username in Postgres.
func (b *StoreBackend) SaveUserPreferences(ctx context.Context, username string, prefs UserPreferences) error {
	if !b.st.HasDB() || strings.TrimSpace(username) == "" {
		return nil
	}
	raw, err := json.Marshal(prefs)
	if err != nil {
		return fmt.Errorf("marshal user preferences: %w", err)
	}
	return b.st.Users().SavePreferences(ctx, username, raw)
}
