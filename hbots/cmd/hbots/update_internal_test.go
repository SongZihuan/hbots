package main

import (
	"fmt"
	"testing"
)

func TestNormalizeAndCompareVersions(t *testing.T) {
	if got := normalizeUpdateVersion("v0.1.0"); got != "0.1.0" {
		t.Fatalf("normalize v0.1.0 = %q", got)
	}
	if got := normalizeUpdateVersion("0.1.0"); got != "0.1.0" {
		t.Fatalf("normalize 0.1.0 = %q", got)
	}
	if !updateVersionsEqual("v0.4.1", "0.4.1") {
		t.Fatal("v0.4.1 should equal 0.4.1")
	}
	if updateVersionsEqual("0.4.0", "0.4.1") {
		t.Fatal("0.4.0 should not equal 0.4.1")
	}
	if updateVersionsEqual("0.4.1-rc+abc1234", "0.4.1") {
		t.Fatal("rc build should not equal official 0.4.1")
	}
}

func TestUpdateArchiveName(t *testing.T) {
	cases := []struct {
		tag, goos, goarch, want string
	}{
		{"v0.4.1", "darwin", "arm64", "hbots_0.4.1_darwin_arm64.tar.gz"},
		{"0.4.1", "linux", "amd64", "hbots_0.4.1_linux_amd64.tar.gz"},
		{"v0.4.1", "windows", "amd64", "hbots_0.4.1_windows_amd64.zip"},
		{"rc", "linux", "arm64", "hbots_rc_linux_arm64.tar.gz"},
		{"rc", "windows", "arm64", "hbots_rc_windows_arm64.zip"},
	}
	for _, tc := range cases {
		got, err := updateArchiveName(tc.tag, tc.goos, tc.goarch)
		if err != nil {
			t.Fatalf("archive %s %s/%s: %v", tc.tag, tc.goos, tc.goarch, err)
		}
		if got != tc.want {
			t.Errorf("archive %s %s/%s = %q, want %q", tc.tag, tc.goos, tc.goarch, got, tc.want)
		}
	}
}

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
