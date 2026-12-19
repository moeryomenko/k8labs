//go:build linux

package hostagent

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPublishSSHKeyInPrivateScratch(t *testing.T) {
	private, public, err := NewSSHKey()
	if err != nil {
		t.Fatal(err)
	}

	_, otherPublic, err := NewSSHKey()
	if err != nil {
		t.Fatal(err)
	}

	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	fence := &fakeFence{}
	if _, err := PublishSSHKey(ctx, parent, private, otherPublic, fence); err == nil {
		t.Fatal("mismatched pair accepted")
	}

	dir, err := PublishSSHKey(ctx, parent, private, public, fence)
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"id_ed25519", "id_ed25519.pub"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
			t.Fatalf("unsafe SSH file %s: %v", name, err)
		}
	}

	if _, err := PublishSSHKey(ctx, parent, private, public, fence); err == nil {
		t.Fatal("existing SSH key overwritten")
	}
}
