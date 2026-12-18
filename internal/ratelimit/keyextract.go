package ratelimit

import (
	"net"
	"net/netip"
	"strings"
)

const maxKeyLen = 128

// KeyInput carries pure request metadata without importing net/http (depguard rule).
type KeyInput struct {
	RemoteAddr  string
	HeaderValue string
	XFF         string
	Route       string
}

// ExtractKey derives the rate-limit subject string according to spec.
// Sanitizes '{' and '}' so Redis Cluster hash tags cannot be broken.
func ExtractKey(spec KeySpec, in KeyInput, trustedProxies []netip.Prefix) string {
	var raw string
	switch spec.By {
	case "header":
		raw = strings.TrimSpace(in.HeaderValue)
		if raw == "" {
			raw = "anon"
		}
	case "route":
		raw = in.Route
		if raw == "" {
			raw = "/"
		}
	default: // "ip"
		raw = extractIPKey(spec, in.RemoteAddr, in.XFF, trustedProxies)
	}

	clean := sanitizeHashTag(raw)
	if len(clean) > maxKeyLen {
		clean = clean[:maxKeyLen]
	}
	return clean
}

func extractIPKey(spec KeySpec, remoteAddr, xff string, trusted []netip.Prefix) string {
	peerIP, ok := parseAddrOrIP(remoteAddr)
	if !ok {
		return "unknown"
	}

	clientIP := peerIP
	if xff != "" && isTrusted(peerIP, trusted) {
		if parsed, found := rightmostUntrustedXFF(xff, trusted); found {
			clientIP = parsed
		}
	}

	if clientIP.Is4() {
		bits := spec.IPv4Prefix
		if bits <= 0 || bits > 32 {
			bits = 32
		}
		p, err := clientIP.Prefix(bits)
		if err == nil {
			if bits == 32 {
				return clientIP.String()
			}
			return p.Masked().String()
		}
		return clientIP.String()
	}

	bits := spec.IPv6Prefix
	if bits <= 0 || bits > 128 {
		bits = 64
	}
	p, err := clientIP.Prefix(bits)
	if err == nil {
		return p.Masked().String()
	}
	return clientIP.String()
}

func parseAddrOrIP(s string) (netip.Addr, bool) {
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(s))
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

func isTrusted(ip netip.Addr, trusted []netip.Prefix) bool {
	for _, p := range trusted {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

func rightmostUntrustedXFF(xff string, trusted []netip.Prefix) (netip.Addr, bool) {
	parts := strings.Split(xff, ",")
	for i := len(parts) - 1; i >= 0; i-- {
		ip, ok := parseAddrOrIP(parts[i])
		if !ok {
			return netip.Addr{}, false
		}
		if !isTrusted(ip, trusted) {
			return ip, true
		}
	}
	return netip.Addr{}, false
}

func sanitizeHashTag(s string) string {
	if !strings.ContainsAny(s, "{}") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] != '{' && s[i] != '}' {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}
