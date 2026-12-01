package api

import (
	"net"
	"net/http"
	"strings"
)

// ipGuard rejects blacklisted source addresses on the API surfaces. Health
// checks and the panel remain reachable so an operator cannot lock themselves
// out of the control plane; /v1 and /mcp are protected.
func (s *Server) ipGuard(next http.Handler) http.Handler {
	if s == nil || s.settings == nil || s.settings.Store == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ipGuardedPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		data, err := s.settings.Store.Load()
		if err != nil {
			next.ServeHTTP(w, r)
			return
		}
		blacklist := stringListValue(data["ip_blacklist"])
		if len(blacklist) == 0 {
			next.ServeHTTP(w, r)
			return
		}
		trusted := stringListValue(data["trusted_proxies"])
		ip := requestClientIP(r, trusted)
		if ip == nil || !ipInList(ip, blacklist) {
			next.ServeHTTP(w, r)
			return
		}
		writeFailure(w, localFailure(http.StatusForbidden, "ip_blocked"))
	})
}

func ipGuardedPath(path string) bool {
	path = strings.TrimSpace(path)
	return path == "/v1" || strings.HasPrefix(path, "/v1/") || path == "/mcp"
}

// requestClientIP resolves the client address. Forwarded headers are trusted
// only when the direct peer is loopback or listed in trusted_proxies.
func requestClientIP(r *http.Request, trusted []string) net.IP {
	if r == nil {
		return nil
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		host = strings.TrimSpace(r.RemoteAddr)
	}
	peer := net.ParseIP(host)
	if peer == nil {
		return nil
	}
	if !peer.IsLoopback() && !ipInList(peer, trusted) {
		return peer
	}
	if real := parseForwardedIP(r.Header.Get("X-Real-IP")); real != nil {
		return real
	}
	if forwarded := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); forwarded != "" {
		parts := strings.Split(forwarded, ",")
		// Walk from the proxy side. The rightmost entry was appended by the
		// trusted peer; skip trusted hops until the first client address. A
		// client-supplied leftmost entry must not win over the address the
		// proxy actually observed.
		for i := len(parts) - 1; i >= 0; i-- {
			ip := parseForwardedIP(parts[i])
			if ip == nil || ip.IsLoopback() || ipInList(ip, trusted) {
				continue
			}
			return ip
		}
		// Every hop was trusted; fall back to the original leftmost address.
		for _, part := range parts {
			if ip := parseForwardedIP(part); ip != nil {
				return ip
			}
		}
	}
	return peer
}

func parseForwardedIP(value string) net.IP {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	if ip := net.ParseIP(value); ip != nil {
		return ip
	}
	if host, _, err := net.SplitHostPort(value); err == nil {
		return net.ParseIP(strings.TrimSpace(host))
	}
	return nil
}

func ipInList(ip net.IP, values []string) bool {
	if ip == nil {
		return false
	}
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if candidate := net.ParseIP(value); candidate != nil {
			if candidate.Equal(ip) {
				return true
			}
			continue
		}
		if _, network, err := net.ParseCIDR(value); err == nil && network.Contains(ip) {
			return true
		}
	}
	return false
}

func stringListValue(value any) []string {
	switch typed := value.(type) {
	case []string:
		return typed
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if text, ok := item.(string); ok {
				out = append(out, text)
			}
		}
		return out
	case string:
		return strings.FieldsFunc(typed, func(r rune) bool {
			return r == ',' || r == ';' || r == '\n' || r == '\r'
		})
	default:
		return nil
	}
}
