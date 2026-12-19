//go:build linux

package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

func TestLinuxSystemSourceTemporaryRoot(t *testing.T) {
	root := t.TempDir()
	for name, value := range map[string]string{"stat": "cpu 10 0 2 20 0 0 0 1\ncpu0 10 0 2 20 0 0 0 1\nctxt 10\n", "pressure": "some avg10=1.0 avg60=2.0 avg300=3.0 total=10\n", "preferred": "0-1\n"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	owner := ownership.Identity{
		Installation: "lab",
		Network:      "net",
		ClusterUID:   "cluster",
		OwnerUID:     nodeLabel,
		Generation:   1,
	}
	boot := bootLabel
	s := LinuxSystemSource{
		Root:          root,
		StatPath:      "stat",
		PressurePath:  "pressure",
		PreferredPath: "preferred",
		ExpectedOwner: owner,
		ExpectedBoot:  boot,
		Identity:      func(context.Context) (ownership.Identity, string, error) { return owner, boot, nil },
		Verify: func(_ context.Context, r string) error {
			if r != root {
				return errors.New("wrong root")
			}

			return nil
		},
	}

	got, err := s.Snapshot(context.Background())
	if err != nil || got.Preferred != firstCPUSet || got.Pressure != 1 || got.Stat.ContextSwitches != 10 {
		t.Fatal(got, err)
	}

	if err = os.Remove(filepath.Join(root, "preferred")); err != nil {
		t.Fatal(err)
	}

	if err = os.Symlink(filepath.Join(root, "stat"), filepath.Join(root, "preferred")); err != nil {
		t.Fatal(err)
	}

	if _, err = s.Snapshot(context.Background()); err == nil {
		t.Fatal("symlink accepted")
	}

	boot = otherLabel

	if _, err = s.Snapshot(context.Background()); err == nil {
		t.Fatal("boot drift accepted")
	}
}
