package httpclient

import (
	"net"
	stdhttp "net/http"
	"testing"
)

func TestDefaultTransportReusedAndProxyDisabled(t *testing.T) {
	t.Parallel()

	client, err := New(Config{}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	first := client.roundTripper()
	second := client.roundTripper()
	if first != second || first != client.safe {
		t.Fatal("default safe transport must be reused")
	}
	transport, ok := first.(*stdhttp.Transport)
	if !ok {
		t.Fatalf("transport type %T", first)
	}
	if transport.Proxy != nil {
		t.Fatal("default safe transport must not use environment proxies")
	}
}

func TestBlockedIPReservedRanges(t *testing.T) {
	t.Parallel()

	blocked := []string{
		"127.0.0.1",
		"::1",
		"::ffff:127.0.0.1",
		"10.0.0.1",
		"100.64.0.1",
		"100.100.100.200",
		"169.254.169.254",
		"192.0.0.1",
		"198.18.0.1",
		"240.0.0.1",
		"255.255.255.255",
		"0.1.2.3",
		"64:ff9b::808:808",
		"224.0.0.1",
	}
	for _, raw := range blocked {
		if !blockedIP(net.ParseIP(raw)) {
			t.Fatalf("%s should be blocked", raw)
		}
	}
	if blockedIP(net.ParseIP("1.1.1.1")) || blockedIP(net.ParseIP("8.8.8.8")) {
		t.Fatal("public addresses must remain reachable")
	}
}
