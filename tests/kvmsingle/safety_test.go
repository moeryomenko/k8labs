//go:build linux

package kvmsingle_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGuestScriptRefusesHost(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/bash", "guest.sh")
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "Refusing to run outside") {
		t.Fatalf("refusal: %s %v", out, err)
	}
}

func TestQualificationReasonIsAllowlistedAndRedacted(t *testing.T) {
	for _, tc := range []struct{ log, want string }{
		{"flag provided but not defined: --secret actual-secret", "unknown-flag"},
		{"unsupported kubeconfig credentials actual-secret", "preflight-credentials"},
		{"qualification requires a deadline actual-secret", "qualification-deadline"},
		{"unrecognized failure actual-secret", "unclassified"},
	} {
		path := filepath.Join(t.TempDir(), "test.log")
		if err := os.WriteFile(path, []byte(tc.log), 0600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("/usr/bin/bash", "classify.sh", path)
		cmd.Env = []string{"PATH=/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		if err != nil || string(out) != "SINGLE-ERROR qualification-reason="+tc.want+"\n" {
			t.Fatalf("reason: %q %v", out, err)
		}
	}
}

func TestFailureStageContract(t *testing.T) {
	dir := t.TempDir()
	build := exec.Command("go", "build", "-trimpath", "-o", filepath.Join(dir, "classifier"), "./classifier")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build classifier: %s %v", out, err)
	}
	script, err := os.ReadFile("classify.sh")
	if err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(dir, "classify.sh")
	if err = os.WriteFile(staged, script, 0700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "test.log")
	failure := filepath.Join(dir, "failure.json")
	if err := os.WriteFile(log, []byte("unclassified secret"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ body, want string }{
		{`{"format":"k8labs.single-placement-failure/v1","stage":"deadline","success":false,"cleanup_verified":false}`, "deadline"},
		{`{"format":"k8labs.single-placement-failure/v1","stage":"secret","success":false,"cleanup_verified":false}`, "invalid-failure"},
	} {
		if err := os.WriteFile(failure, []byte(tc.body), 0600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("/usr/bin/bash", staged, log, failure)
		cmd.Env = []string{"PATH=/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		want := "SINGLE-ERROR qualification-reason=unclassified\nSINGLE-ERROR qualification-stage=" + tc.want + "\n"
		if err != nil || string(out) != want {
			t.Fatalf("stage: %q %v", out, err)
		}
	}
}
func TestLauncherRequiresOptIn(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/bash", "run.sh")
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	if err := cmd.Run(); err == nil {
		t.Fatal("launcher accepted missing opt-in")
	}
}
