package config

import "testing"

func TestShouldCheckPOSIXPerms(t *testing.T) {
	if shouldCheckPOSIXPerms("windows") {
		t.Fatal("shouldCheckPOSIXPerms(windows) = true, want false")
	}
	for _, goos := range []string{"darwin", "linux"} {
		if !shouldCheckPOSIXPerms(goos) {
			t.Fatalf("shouldCheckPOSIXPerms(%q) = false, want true", goos)
		}
	}
}
