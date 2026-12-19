package operational

import (
	"context"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFetchKubeconfigCommand(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "fetch-kubeconfig")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	build := exec.CommandContext(ctx, "go", "build", "-o", binary, "./cmd/fetch-kubeconfig")

	build.Dir = repositoryRoot(t)
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %s: %v", output, err)
	}

	payload := "apiVersion: v1\nkind: Config\n"
	for _, tc := range []struct {
		name, secret string
		valid        bool
	}{
		{"base64", "data:\n  value: " + base64.StdEncoding.EncodeToString([]byte(payload)), true},
		{"stringData", "stringData:\n  value: |\n    apiVersion: v1\n    kind: Config\n", true},
		{"missing", "data: {}\n", false},
		{"invalid base64", "data:\n  value: '!!!bad!!!'\n", false},
		{"wrong kind", "stringData:\n  value: 'kind: Secret'\n", false},
		{"empty", "data:\n  value: ''\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "secret.yaml")
			if err := os.WriteFile(path, []byte(tc.secret), 0o600); err != nil {
				t.Fatal(err)
			}

			cmd := exec.CommandContext(ctx, binary, path)

			var stderr strings.Builder

			cmd.Stderr = &stderr

			out, err := cmd.Output()
			if tc.valid {
				if err != nil || !strings.Contains(string(out), "kind: Config") {
					t.Fatalf("output=%q stderr=%q err=%v", out, stderr.String(), err)
				}
			} else if err == nil || stderr.Len() == 0 {
				t.Fatalf("invalid input accepted or no diagnostic: %v", err)
			}
		})
	}
}
