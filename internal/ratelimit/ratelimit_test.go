package ratelimit

import (
	"testing"
	"time"
)

func TestPolicyToGCRA(t *testing.T) {
	p := Policy{
		Name:   "per_ip",
		Rate:   10,
		Period: 1 * time.Second,
		Burst:  3,
	}

	T1, tau1 := p.ToGCRA(1)
	if T1 != 100_000_000 || tau1 != 300_000_000 {
		t.Fatalf("divisor=1: expected T=100ms tau=300ms, got T=%d tau=%d", T1, tau1)
	}

	T2, tau2 := p.ToGCRA(2)
	if T2 != 200_000_000 || tau2 != 600_000_000 {
		t.Fatalf("divisor=2: expected T=200ms tau=600ms, got T=%d tau=%d", T2, tau2)
	}
}

func TestRegistryGCRAOnly(t *testing.T) {
	reg := NewRegistry()
	reg.Register(GCRA{})

	if _, ok := reg.Get("gcra"); !ok {
		t.Fatal("expected gcra to be registered")
	}
	if _, ok := reg.Get("token_bucket"); ok {
		t.Fatal("expected unknown algorithm token_bucket to return false")
	}
}

func TestKeyExtract(t *testing.T) {
	specIP := KeySpec{By: "ip"}

	// IPv6 /64 grouping: ::1 and ::2 must map to the exact same key
	k1 := ExtractKey(specIP, KeyInput{RemoteAddr: "[2001:db8::1]:443"}, nil)
	k2 := ExtractKey(specIP, KeyInput{RemoteAddr: "[2001:db8::2]:555"}, nil)
	if k1 != k2 || k1 != "2001:db8::/64" {
		t.Fatalf("expected IPv6 /64 grouping '2001:db8::/64', got %q and %q", k1, k2)
	}

	// Untrusted peer XFF must be ignored (anti-spoofing)
	kSpoof := ExtractKey(specIP, KeyInput{RemoteAddr: "198.51.100.5:1234", XFF: "1.2.3.4"}, nil)
	if kSpoof != "198.51.100.5" {
		t.Fatalf("expected spoofed XFF ignored, got %q", kSpoof)
	}

	// Sanitize '{' and '}' for Redis Cluster hash tags
	kHdr := ExtractKey(KeySpec{By: "header"}, KeyInput{HeaderValue: "user{bad}key"}, nil)
	if kHdr != "userbadkey" {
		t.Fatalf("expected braces stripped, got %q", kHdr)
	}
}

func FuzzKeyExtract(f *testing.F) {
	f.Add("127.0.0.1:8080", "1.2.3.4", "abc{def}")
	f.Add("[2001:db8::1]:443", "", "")
	f.Add("invalid", "bad, ip", string(make([]byte, 300)))

	f.Fuzz(func(t *testing.T, remote, xff, hdr string) {
		k := ExtractKey(KeySpec{By: "ip"}, KeyInput{RemoteAddr: remote, XFF: xff}, nil)
		if len(k) > maxKeyLen {
			t.Fatalf("key exceeded max length: %d", len(k))
		}
		k2 := ExtractKey(KeySpec{By: "header"}, KeyInput{HeaderValue: hdr}, nil)
		if len(k2) > maxKeyLen {
			t.Fatalf("header key exceeded max length: %d", len(k2))
		}
	})
}
