package tui

import (
	"reflect"
	"testing"
)

func TestSplitArgs(t *testing.T) {
	args, err := SplitArgs(`hbots demo client cmd quick-echo --as bot -i text="hello botgate"`)
	if err != nil {
		t.Fatalf("SplitArgs: %v", err)
	}
	want := []string{"hbots", "demo", "client", "cmd", "quick-echo", "--as", "bot", "-i", "text=hello botgate"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("got %#v, want %#v", args, want)
	}
	if norm := NormalizeCLIArgs(args); !reflect.DeepEqual(norm, want[1:]) {
		t.Fatalf("expected leading hbots stripped, got %#v", norm)
	}
	if norm := NormalizeCLIArgs([]string{"botgate", "demo", "server", "init"}); !reflect.DeepEqual(norm, []string{"demo", "server", "init"}) {
		t.Fatalf("expected legacy botgate prefix stripped, got %#v", norm)
	}
	if norm := NormalizeCLIArgs([]string{"server", "init"}); !reflect.DeepEqual(norm, []string{"demo", "server", "init"}) {
		t.Fatalf("expected short command scoped under demo, got %#v", norm)
	}
	if norm := NormalizeCLIArgs([]string{"demo", "server", "run"}); !reflect.DeepEqual(norm, []string{"demo", "server", "run"}) {
		t.Fatalf("expected demo command preserved, got %#v", norm)
	}
	if norm := NormalizeCLIArgs([]string{"hbots"}); norm != nil {
		t.Fatalf("expected nil for bare hbots, got %#v", norm)
	}
	if _, err := SplitArgs(`cmd "unterminated`); err == nil {
		t.Fatalf("expected error for unclosed quote")
	}
}

func TestTokenContext(t *testing.T) {
	in := "demo client cmd se"
	ctx := TokenContext(in, len([]rune(in)))
	wantCompleted := []string{"demo", "client", "cmd"}
	if !reflect.DeepEqual(ctx.Completed, wantCompleted) {
		t.Fatalf("completed=%#v, want %#v", ctx.Completed, wantCompleted)
	}
	if ctx.Current != "se" || ctx.ReplaceStart != 16 || ctx.ReplaceEnd != 18 {
		t.Fatalf("unexpected active token: %#v", ctx)
	}

	inSpace := "demo client "
	ctx2 := TokenContext(inSpace, len([]rune(inSpace)))
	if len(ctx2.Completed) != 2 || ctx2.Current != "" || ctx2.ReplaceStart != 12 {
		t.Fatalf("unexpected trailing-space token context: %#v", ctx2)
	}
}
