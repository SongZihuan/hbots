package service

import (
	"context"
	"fmt"
	"net"
	stdhttp "net/http"
	"net/netip"
)

// blockedNets 列出禁止出站连接访问的非公网及保留 IP 网段。
var blockedNets = []*net.IPNet{
	mustCIDR("0.0.0.0/8"),
	mustCIDR("100.64.0.0/10"),
	mustCIDR("192.0.0.0/24"),
	mustCIDR("192.0.2.0/24"),
	mustCIDR("198.18.0.0/15"),
	mustCIDR("198.51.100.0/24"),
	mustCIDR("203.0.113.0/24"),
	mustCIDR("240.0.0.0/4"),
	mustCIDR("64:ff9b::/96"),
	mustCIDR("64:ff9b:1::/48"),
	mustCIDR("2001:db8::/32"),
}

// publicTransport 构造禁用代理并使用安全公网拨号器的 HTTP Transport。
func publicTransport() stdhttp.RoundTripper {
	base, ok := stdhttp.DefaultTransport.(*stdhttp.Transport)
	if !ok {
		return stdhttp.DefaultTransport
	}
	transport := base.Clone()
	transport.Proxy = nil
	transport.DialContext = safeDialContext
	return transport
}

// safeDialContext 解析目标主机并拒绝任何非公网或保留地址后再直连目标 IP。
func safeDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no addresses for %s", host)
	}
	for _, ip := range ips {
		if blockedIP(ip.IP) {
			return nil, fmt.Errorf("blocked non-public address %s", ip.IP)
		}
	}
	var last error
	dialer := net.Dialer{}
	for _, ip := range ips {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
		if err == nil {
			return conn, nil
		}
		last = err
	}
	return nil, last
}

// blockedIP 报告 IP 是否属于回环、私有、链路本地、组播、未指定或保留网段。
func blockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	unmapped := net.IP(addr.AsSlice())
	if unmapped.Equal(net.IPv4bcast) {
		return true
	}
	for _, network := range blockedNets {
		if network.Contains(unmapped) {
			return true
		}
	}
	return false
}

// mustCIDR 解析内置常量 CIDR 网段，解析失败时 panic。
func mustCIDR(raw string) *net.IPNet {
	_, network, err := net.ParseCIDR(raw)
	if err != nil {
		panic(err)
	}
	return network
}
