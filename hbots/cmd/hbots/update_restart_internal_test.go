package main

import (
	"fmt"
	"testing"
)

func TestProcessFlagParsing(t *testing.T) {
	args := []string{"hbots", "server", "start", "--foreground", "--home", "/tmp/srv", "--config", "/tmp/custom.yaml"}
	if got := processFlag(args, "--home"); got != "/tmp/srv" {
		t.Fatalf("home = %q", got)
	}
	if got := processFlag(args, "--config"); got != "/tmp/custom.yaml" {
		t.Fatalf("config = %q", got)
	}
	if !hasProcessFlag([]string{"--token", "secret"}, "--token") {
		t.Fatal("expected --token to be detected")
	}
}

func TestEnvValueFoldMatchesWindowsCase(t *testing.T) {
	env := map[string]string{"hbots_token": "secret"}
	if got := envValueFold(env, "HBOTS_TOKEN"); got != "secret" {
		t.Fatalf("folded token = %q", got)
	}
}

func TestLaunchdPIDMatchIsExact(t *testing.T) {
	out := "gui/501/com.hbots.client.daemon = {\n\tpid = 1234\n}\n"
	if !launchdOutputHasPID(out, 1234) {
		t.Fatal("expected exact pid match")
	}
	if launchdOutputHasPID(out, 123) || launchdOutputHasPID(out, 234) {
		t.Fatal("substring pid must not match")
	}
}

func TestServiceQueryCouldNotFindIsUnmanaged(t *testing.T) {
	if !serviceQueryMeansUnmanaged(fmt.Errorf("Could not find service")) {
		t.Fatal("macOS stopped/missing service should be treated as unmanaged")
	}
}
