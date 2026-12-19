package main

import (
	"os"
	"testing"
)

func TestRefusesOriginalNamespace(t *testing.T) {
	current, e := os.Readlink("/proc/self/ns/net")
	if e != nil {
		t.Fatal(e)
	}

	t.Setenv("K8LABS_KVM_SSH_TEST", "1")
	t.Setenv("K8LABS_PARENT_NETNS", current)

	if requireNamespace() == nil {
		t.Fatal("host namespace accepted")
	}
}
