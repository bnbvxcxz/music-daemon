// Package web provides lightweight user account management, trusted proxy-header
// resolution, and context actor attribution for audit logs and wanted items.
package web

import (
	"net"
	"net/http"
	"strings"
)

var defaultTrustedCIDRs = func() []*net.IPNet {
	cidrs := []string{
		"127.0.0.0/8",
		"::1/128",
		"10.0.0.0/8",
		"172.16.0.0/12",
		"192.168.0.0/16",
		"100.64.0.0/10",
	}
	out := make([]*net.IPNet, 0, len(cidrs))
	for _, raw := range cidrs {
		if _, ipNet, err := net.ParseCIDR(raw); err == nil {
			out = append(out, ipNet)
		}
	}
	return out
}()

// SetTrustedProxyHeader implements SetTrustedProxyHeader.
func (s *Server) SetTrustedProxyHeader(header string) {
	s.trustedProxyHeader = strings.TrimSpace(header)
}

// SetTrustedProxyCIDRs implements SetTrustedProxyCIDRs.
func (s *Server) SetTrustedProxyCIDRs(cidrs []string) {
	var parsed []*net.IPNet
	for _, raw := range cidrs {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if !strings.Contains(raw, "/") {
			if ip := net.ParseIP(raw); ip != nil {
				if ip.To4() != nil {
					raw += "/32"
				} else {
					raw += "/128"
				}
			}
		}
		if _, ipNet, err := net.ParseCIDR(raw); err == nil {
			parsed = append(parsed, ipNet)
		}
	}
	s.trustedProxyCIDRs = parsed
}

func (s *Server) isTrustedProxy(remoteAddr string) bool {
	if s == nil {
		return false
	}
	host := parseIPHost(remoteAddr)
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	nets := s.trustedProxyCIDRs
	if len(nets) == 0 {
		nets = defaultTrustedCIDRs
	}
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func parseIPHost(addr string) string {
	host := strings.TrimSpace(addr)
	if h, _, err := net.SplitHostPort(host); err == nil {
		return strings.TrimSpace(h)
	}
	return host
}

func parseValidIP(raw string) string {
	if ip := net.ParseIP(parseIPHost(raw)); ip != nil {
		return ip.String()
	}
	return ""
}

// clientIP resolves the caller's IP address, honoring X-Forwarded-For / X-Real-IP
// strictly when r.RemoteAddr belongs to a configured trusted proxy CIDR.
func (s *Server) clientIP(r *http.Request) string {
	if r == nil {
		return ""
	}
	host := parseIPHost(r.RemoteAddr)
	if s.isTrustedProxy(r.RemoteAddr) {
		if forwarded := forwardedClientIP(r); forwarded != "" {
			return forwarded
		}
	}
	if ip := parseValidIP(host); ip != "" {
		return ip
	}
	return host
}

func forwardedClientIP(r *http.Request) string {
	if cf := parseValidIP(strings.TrimSpace(r.Header.Get("CF-Connecting-IP"))); cf != "" {
		return cf
	}
	for _, part := range strings.Split(strings.TrimSpace(r.Header.Get("X-Forwarded-For")), ",") {
		if ip := parseValidIP(part); ip != "" {
			return ip
		}
	}
	return parseValidIP(strings.TrimSpace(r.Header.Get("X-Real-IP")))
}

// SetPrometheusMetrics implements SetPrometheusMetrics.
func (s *Server) SetPrometheusMetrics(enabled bool) {
	s.prometheusMetrics = enabled
}

func (s *Server) resolveActor(r *http.Request) string {
	if s.trustedProxyHeader != "" && s.isTrustedProxy(r.RemoteAddr) {
		if v := strings.TrimSpace(r.Header.Get(s.trustedProxyHeader)); v != "" {
			return v
		}
	}
	if s.auth != nil && s.auth.Enabled() {
		if u := s.auth.SessionUsername(r); u != "" {
			return u
		}
	}
	return ""
}

func (s *Server) isAdminRequest(r *http.Request) bool {
	if s.auth == nil || !s.auth.Enabled() {
		return true
	}
	if s.trustedProxyHeader != "" && s.isTrustedProxy(r.RemoteAddr) {
		if proxyUser := strings.TrimSpace(r.Header.Get(s.trustedProxyHeader)); proxyUser != "" {
			if s.auth.IsBootstrapAdmin(proxyUser) {
				return true
			}
			return s.backend != nil && s.backend.IsAdminUser(r.Context(), proxyUser)
		}
	}
	return s.auth.SessionRole(r) == "admin"
}

// SessionUsername implements SessionUsername.
func (a *AuthManager) SessionUsername(r *http.Request) string {
	user, _, ok := a.verifySessionCookie(r)
	if !ok {
		return ""
	}
	return user
}

// SessionRole implements SessionRole.
func (a *AuthManager) SessionRole(r *http.Request) string {
	_, role, ok := a.verifySessionCookie(r)
	if !ok {
		return ""
	}
	return role
}
