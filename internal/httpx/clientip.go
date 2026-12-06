package httpx

import (
	"context"
	"net/http"
	"net/netip"
	"strings"
)

// ClientIPConfig configures ClientIP.
type ClientIPConfig struct {
	// TrustedProxies are the direct peers whose Header is believed.
	TrustedProxies []netip.Prefix
	// Header carries the original client address, e.g. "CF-Connecting-IP"
	// or "X-Forwarded-For". Empty disables header handling.
	Header string
}

type clientIPKey struct{}

// ClientIP resolves the client address and stores it in the request
// context (read it with ClientAddr / ClientIPFromContext).
//
// Header is honoured ONLY when r.RemoteAddr is inside TrustedProxies;
// otherwise the TCP peer address is used, so clients cannot spoof their
// identity (and their rate-limit bucket). The header may hold a single
// address (CF-Connecting-IP, X-Real-IP) or a list (X-Forwarded-For): the
// list is walked right to left, skipping trusted proxies, and the first
// untrusted address wins. A malformed entry falls back to the peer address.
func ClientIP(cfg ClientIPConfig) func(http.Handler) http.Handler {
	trusted := append([]netip.Prefix(nil), cfg.TrustedProxies...)
	header := http.CanonicalHeaderKey(strings.TrimSpace(cfg.Header))
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			addr := resolveClientIP(r, trusted, header)
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), clientIPKey{}, addr)))
		})
	}
}

func resolveClientIP(r *http.Request, trusted []netip.Prefix, header string) netip.Addr {
	peer := peerAddr(r.RemoteAddr)
	if header == "" || !peer.IsValid() || !inPrefixes(peer, trusted) {
		return peer
	}
	values := r.Header.Values(header)
	if len(values) == 0 {
		return peer
	}
	// Flatten all header lines into one ordered list (left = client side).
	var hops []string
	for _, v := range values {
		for _, part := range strings.Split(v, ",") {
			hops = append(hops, part)
		}
	}
	for i := len(hops) - 1; i >= 0; i-- {
		a, ok := parseHop(hops[i])
		if !ok {
			return peer
		}
		if i == 0 || !inPrefixes(a, trusted) {
			return a
		}
	}
	return peer
}

// parseHop parses "1.2.3.4", "1.2.3.4:5678", "[2001:db8::1]:443" or
// "2001:db8::1", normalising IPv4-mapped IPv6 and dropping zones.
func parseHop(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return netip.Addr{}, false
	}
	if a, err := netip.ParseAddr(s); err == nil {
		return norm(a), true
	}
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return norm(ap.Addr()), true
	}
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		if a, err := netip.ParseAddr(s[1 : len(s)-1]); err == nil {
			return norm(a), true
		}
	}
	return netip.Addr{}, false
}

func peerAddr(remote string) netip.Addr {
	a, _ := parseHop(remote)
	return a
}

func norm(a netip.Addr) netip.Addr { return a.Unmap().WithZone("") }

func inPrefixes(a netip.Addr, ps []netip.Prefix) bool {
	for _, p := range ps {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// ClientIPFromContext returns the address stored by ClientIP.
func ClientIPFromContext(ctx context.Context) (netip.Addr, bool) {
	a, ok := ctx.Value(clientIPKey{}).(netip.Addr)
	return a, ok
}

// ClientAddr returns the address resolved by ClientIP, or the TCP peer
// address when the middleware is not installed. The result is the zero
// Addr if RemoteAddr is unparseable.
func ClientAddr(r *http.Request) netip.Addr {
	if a, ok := ClientIPFromContext(r.Context()); ok {
		return a
	}
	return peerAddr(r.RemoteAddr)
}

// RateLimitKey maps an address to its rate-limit bucket: IPv4 addresses
// as-is, IPv6 addresses truncated to their /64 (a single subscriber usually
// owns a whole /64), "unknown" for the zero Addr.
func RateLimitKey(a netip.Addr) string {
	switch {
	case !a.IsValid():
		return "unknown"
	case a.Is4():
		return a.String()
	default:
		p, _ := a.Prefix(64)
		return p.String()
	}
}

// ClientKey is the default RateLimitConfig.Key: RateLimitKey(ClientAddr(r)).
func ClientKey(r *http.Request) string { return RateLimitKey(ClientAddr(r)) }
