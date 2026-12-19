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
	dir := t.TempDir()
	path := filepath.Join(dir, "serial.log")

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	if found, err := scriptsUserFailed(root); err != nil || found {
		t.Fatalf("missing console: %v %v", found, err)
	}

	if err := os.WriteFile(path, []byte("normal\nFailed to run module scripts_user\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if found, err := scriptsUserFailed(root); err != nil || !found {
		t.Fatalf("failure not detected: %v %v", found, err)
	}
}

func TestFixtureDirRejectsTraversalAndQEMUOptions(t *testing.T) {
	for _, dir := range []string{"/tmp/k8labs-kvm-single.x/../other", "/tmp/k8labs-kvm-single.x,if=none", "relative"} {
		if validFixtureDir(dir) {
			t.Fatalf("accepted unsafe directory %q", dir)
		}
	}

	if !validFixtureDir("/tmp/k8labs-kvm-single.fixture") {
		t.Fatal("rejected valid fixture directory")
	}
}
