package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestRefusesHost(t *testing.T) {
	if os.Getenv("K8LABS_GUARD_CHILD") == "1" {
		main()
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestRefusesHost$")

	cmd.Env = append(os.Environ(), "K8LABS_GUARD_CHILD=1")

	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "refusing non-disposable guest") {
		t.Fatalf("guard: %s %v", out, err)
	}
}
