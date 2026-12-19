package tui

import (
	"reflect"
	"testing"
)

func TestLogBufferRingBehavior(t *testing.T) {
	lb := NewLogBuffer(3)
	var seen []string
	lb.SetOnLine(func(line string) { seen = append(seen, line) })

	_, _ = lb.Write([]byte("line1\nline2\n"))
	_, _ = lb.Write([]byte("li"))
	_, _ = lb.Write([]byte("ne3\nline4\n"))

	want := []string{"line2", "line3", "line4"}
	if got := lb.Lines(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Lines()=%#v, want %#v", got, want)
	}
	if len(seen) != 4 || seen[2] != "line3" {
		t.Fatalf("unexpected callback lines: %#v", seen)
	}
}

func TestResolveEffectiveURLsOverrides(t *testing.T) {
	srv, gw := resolveEffectiveURLs(ServeRequest{
		Dir:         "/nonexistent-demo-dir",
		GatewayAddr: ":9091",
		SetList:     []string{"server.http.addr=:9090"},
	})
	if srv != "http://127.0.0.1:9090" || gw != "http://127.0.0.1:9091" {
		t.Fatalf("got srv=%q gw=%q", srv, gw)
	}
}
