package oauth

import (
	"net/netip"
	"testing"
)

func TestIsAllowedCIMDIP(t *testing.T) {
	denied := []string{
		"127.0.0.1", "127.255.255.254", "10.0.0.1", "172.16.0.1", "192.168.1.1",
		"169.254.169.254", "0.0.0.0", "0.1.2.3", "100.64.0.1", "100.127.255.254",
		"192.0.0.1", "192.0.2.1", "198.18.0.1", "198.51.100.1", "203.0.113.1",
		"224.0.0.1", "240.0.0.1", "255.255.255.255", "::", "::1", "fe80::1",
		"fe80::1%en0", "fc00::1", "fd12:3456:789a::1", "ff02::1", "::ffff:127.0.0.1",
		"::ffff:10.0.0.1", "::ffff:169.254.169.254", "::ffff:100.64.0.1", "::ffff:192.168.1.10",
		"64:ff9b::1", "64:ff9b:1::1", "100::1", "2001:db8::1", "2002::1", "fec0::1", "::0.0.0.1",
	}
	for _, s := range denied {
		ip, err := netip.ParseAddr(s)
		if err != nil {
			t.Fatalf("parse %q: %v", s, err)
		}
		if isAllowedCIMDIP(ip) {
			t.Errorf("isAllowedCIMDIP(%q) = true, want false", s)
		}
	}
	if isAllowedCIMDIP(netip.Addr{}) {
		t.Error("isAllowedCIMDIP(invalid) = true, want false")
	}
	allowed := []string{"1.1.1.1", "8.8.8.8", "93.184.216.34", "::ffff:93.184.216.34", "2606:2800:220:1:248:1893:25c8:1946"}
	for _, s := range allowed {
		ip, err := netip.ParseAddr(s)
		if err != nil {
			t.Fatalf("parse %q: %v", s, err)
		}
		if !isAllowedCIMDIP(ip) {
			t.Errorf("isAllowedCIMDIP(%q) = false, want true", s)
		}
	}
}
