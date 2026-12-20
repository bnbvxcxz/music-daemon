package web

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/app"
)

const (
	sessionCookieName = "md_session"
	sessionTTL        = 7 * 24 * time.Hour
)

// AuthRecord aliases app.AuthRecord.
type AuthRecord = app.AuthRecord

// AuthManager represents AuthManager data.
type AuthManager struct {
	mu       sync.RWMutex
	enabled  bool
	record   AuthRecord
	attempts map[string][]time.Time
}

// NewAuthManager performs NewAuthManager.
func NewAuthManager(enabled bool) *AuthManager {
	return &AuthManager{
		enabled:  enabled,
		attempts: make(map[string][]time.Time),
	}
}

// Enabled implements Enabled.
func (a *AuthManager) Enabled() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.enabled
}

// IsSetupComplete implements IsSetupComplete.
func (a *AuthManager) IsSetupComplete() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.record.SetupDone && a.record.Username != "" && a.record.PasswordHash != ""
}

// Load implements Load.
func (a *AuthManager) Load(rec AuthRecord) {
	a.mu.Lock()
	a.record = rec
	a.mu.Unlock()
}

// Record implements Record.
func (a *AuthManager) Record() AuthRecord {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.record
}

// CompleteSetup implements CompleteSetup.
func (a *AuthManager) CompleteSetup(username, password string) (AuthRecord, error) {
	u := strings.TrimSpace(username)
	if u == "" || len(password) < 8 {
		return AuthRecord{}, fmt.Errorf("username required and password must be at least 8 characters")
	}
	hash, err := app.HashPasswordScrypt(password)
	if err != nil {
		return AuthRecord{}, err
	}
	sec := make([]byte, 32)
	if _, err := rand.Read(sec); err != nil {
		return AuthRecord{}, fmt.Errorf("generate session secret: %w", err)
	}
	rec := AuthRecord{
		Username:     u,
		PasswordHash: hash,
		SecretHex:    hex.EncodeToString(sec),
		SetupDone:    true,
	}
	a.mu.Lock()
	a.record = rec
	a.mu.Unlock()
	return rec, nil
}

func loginRateLimitKey(remoteAddr string) string {
	ip := strings.TrimSpace(remoteAddr)
	if host, _, err := net.SplitHostPort(ip); err == nil {
		ip = host
	}
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	addr = addr.Unmap()
	if addr.Is6() {
		return netip.PrefixFrom(addr, 56).Masked().String()
	}
	return addr.String()
}

// AllowLoginAttempt implements AllowLoginAttempt.
func (a *AuthManager) AllowLoginAttempt(remoteAddr string, now time.Time) bool {
	ip := loginRateLimitKey(remoteAddr)
	a.mu.Lock()
	defer a.mu.Unlock()
	cutoff := now.Add(-time.Minute)
	var kept []time.Time
	for _, t := range a.attempts[ip] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(a.attempts) > 1000 {
		for k, ts := range a.attempts {
			if len(ts) == 0 || !ts[len(ts)-1].After(cutoff) {
				delete(a.attempts, k)
			}
		}
	}
	if len(kept) >= 10 {
		a.attempts[ip] = kept
		return false
	}
	a.attempts[ip] = append(kept, now)
	return true
}

// VerifyCredentials implements VerifyCredentials.
func (a *AuthManager) VerifyCredentials(username, password string) bool {
	a.mu.RLock()
	rec := a.record
	a.mu.RUnlock()
	if !rec.SetupDone || subtle.ConstantTimeCompare([]byte(strings.TrimSpace(username)), []byte(rec.Username)) != 1 {
		return false
	}
	if !app.VerifyUserPasswordHash(rec.PasswordHash, password) {
		return false
	}
	if !strings.HasPrefix(rec.PasswordHash, "scrypt$") {
		if upgraded, err := app.HashPasswordScrypt(password); err == nil {
			a.mu.Lock()
			if a.record.Username == rec.Username && a.record.PasswordHash == rec.PasswordHash {
				a.record.PasswordHash = upgraded
			}
			a.mu.Unlock()
		}
	}
	return true
}

// IssueSessionCookie implements IssueSessionCookie.
func (a *AuthManager) IssueSessionCookie(w http.ResponseWriter, r *http.Request) error {
	a.mu.RLock()
	username := a.record.Username
	a.mu.RUnlock()
	return a.IssueSessionCookieForUser(w, r, username, "admin")
}

// IssueSessionCookieForUser implements IssueSessionCookieForUser.
func (a *AuthManager) IssueSessionCookieForUser(w http.ResponseWriter, r *http.Request, username, role string) error {
	return a.issueSessionCookieForUser(w, r, username, role, false)
}

func (a *AuthManager) issueSessionCookieForUser(w http.ResponseWriter, r *http.Request, username, role string, trustedProxy bool) error {
	if a == nil {
		return errors.New("auth manager nil")
	}
	a.mu.RLock()
	rec := a.record
	a.mu.RUnlock()
	sec, err := hex.DecodeString(rec.SecretHex)
	if err != nil || len(sec) == 0 {
		return errors.New("auth secret not initialized")
	}
	username = strings.TrimSpace(username)
	if username == "" {
		return errors.New("username required")
	}
	role = strings.ToLower(strings.TrimSpace(role))
	if role != "admin" {
		role = "member"
	}
	exp := time.Now().UTC().Add(sessionTTL).Unix()
	encodedUser := "v2:" + base64.RawURLEncoding.EncodeToString([]byte(username))
	payload := base64.RawURLEncoding.EncodeToString([]byte(encodedUser + "|" + role + "|" + strconv.FormatInt(exp, 10)))
	sig := signToken(payload, sec)
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    payload + "." + sig,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   r.TLS != nil || (trustedProxy && strings.EqualFold(firstForwardedValue(r.Header.Get("X-Forwarded-Proto")), "https")),
		MaxAge:   int(sessionTTL.Seconds()),
	})
	return nil
}

// ClearSessionCookie implements ClearSessionCookie.
func (a *AuthManager) ClearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}

func (a *AuthManager) verifySessionCookie(r *http.Request) (username, role string, ok bool) {
	if r == nil || a == nil {
		return "", "", false
	}
	a.mu.RLock()
	rec := a.record
	a.mu.RUnlock()
	if !rec.SetupDone {
		return "", "", false
	}
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return "", "", false
	}
	payload, sig, cutOK := strings.Cut(c.Value, ".")
	if !cutOK {
		return "", "", false
	}
	sec, err := hex.DecodeString(rec.SecretHex)
	if err != nil || len(sec) == 0 {
		return "", "", false
	}
	if !hmac.Equal([]byte(sig), []byte(signToken(payload, sec))) {
		return "", "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return "", "", false
	}
	parts := strings.Split(string(raw), "|")
	var user, tokRole, expStr string
	switch len(parts) {
	case 2:
		user, expStr = parts[0], parts[1]
		if subtle.ConstantTimeCompare([]byte(user), []byte(rec.Username)) == 1 {
			tokRole = "admin"
		} else {
			tokRole = "member"
		}
	case 3:
		user, tokRole, expStr = parts[0], parts[1], parts[2]
		if strings.HasPrefix(user, "v2:") {
			decUser, decErr := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(user, "v2:"))
			if decErr != nil {
				return "", "", false
			}
			user = string(decUser)
		}
	default:
		return "", "", false
	}
	if strings.TrimSpace(user) == "" {
		return "", "", false
	}
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil || time.Now().UTC().Unix() >= exp {
		return "", "", false
	}
	if tokRole != "admin" {
		tokRole = "member"
	}
	return user, tokRole, true
}

// IsAuthenticated implements IsAuthenticated.
func (a *AuthManager) IsAuthenticated(r *http.Request) bool {
	a.mu.RLock()
	enabled := a.enabled
	a.mu.RUnlock()
	if !enabled {
		return true
	}
	_, _, ok := a.verifySessionCookie(r)
	return ok
}

func signToken(payload string, secret []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// IsBootstrapAdmin reports whether username matches the configured bootstrap admin.
func (a *AuthManager) IsBootstrapAdmin(username string) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.record.Username != "" && strings.EqualFold(strings.TrimSpace(username), a.record.Username)
}
