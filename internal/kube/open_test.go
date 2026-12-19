package kube

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
)

func TestExplicitClientRejectsUnsafeConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	base := `apiVersion: v1
kind: Config
clusters:
- name: c
  cluster:
    server: https://127.0.0.1:6443
contexts:
- name: explicit
  context:
    cluster: c
    user: u
users:
- name: u
  user:
    token: token
`

	cases := []struct{ name, doc string }{
		{
			"insecure",
			strings.Replace(
				base,
				"server: https://127.0.0.1:6443",
				"server: https://127.0.0.1:6443\n    insecure-skip-tls-verify: true",
				1,
			),
		},
		{"http", strings.Replace(base, "https://", "http://", 1)},
		{
			"exec",
			strings.Replace(
				base,
				"token: token",
				"exec:\n      apiVersion: client.authentication.k8s.io/v1\n      command: /bin/false",
				1,
			),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tc.doc), 0o600); err != nil {
				t.Fatal(err)
			}

			if _, err := ExplicitClient(path, "explicit", runtime.NewScheme()); err == nil {
				t.Fatal("unsafe kubeconfig accepted")
			}
		})
	}

	if _, err := ExplicitClient("relative", "explicit", runtime.NewScheme()); err == nil {
		t.Fatal("relative kubeconfig accepted")
	}
}
