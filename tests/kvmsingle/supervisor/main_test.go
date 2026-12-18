package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRefusesHostNamespace(t *testing.T) {
	current, e := os.Readlink("/proc/self/ns/net")
	if e != nil {
		t.Fatal(e)
	}
	t.Setenv("K8LABS_SINGLE_TEST", "1")
	t.Setenv("K8LABS_PARENT_NETNS", current)
	if validateNamespace() == nil {
		t.Fatal("accepted host network namespace")
	}
}

func TestDetectsGuestScriptFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "console")
	if found, err := scriptsUserFailed(path); err != nil || found {
		t.Fatalf("missing console: %v %v", found, err)
	}
	if err := os.WriteFile(path, []byte("normal\nFailed to run module scripts_user\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if found, err := scriptsUserFailed(path); err != nil || !found {
		t.Fatalf("failure not detected: %v %v", found, err)
	}
}
