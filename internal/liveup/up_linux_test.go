//go:build linux

package liveup

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const clusterObject = `apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  namespace: default
  name: lab
`

func TestWorkloadBundleRejectsForeignAndDuplicateObjects(t *testing.T) {
	t.Run("single selection", func(t *testing.T) {
		target := target{namespace: "default", workload: "lab", bundle: []byte(clusterObject)}

		objects, err := target.bundleObjects()
		if err != nil || len(objects) != 1 {
			t.Fatalf("bundle objects=%d, error=%v", len(objects), err)
		}
	})

	cases := map[string]string{
		"duplicate Cluster":       clusterObject + "---\n" + clusterObject,
		"foreign namespace":       strings.Replace(clusterObject, "default", "elsewhere", 1),
		"foreign Cluster":         strings.Replace(clusterObject, "name: lab", "name: other", 1),
		"cluster-scoped resource": strings.Replace(clusterObject, "kind: Cluster", "kind: Namespace", 1),
	}
	for name, bundle := range cases {
		t.Run(name, func(t *testing.T) {
			target := target{namespace: "default", workload: "lab", bundle: []byte(bundle)}
			if err := target.validateBundle(); err == nil {
				t.Fatal("unsafe workload bundle accepted")
			}
		})
	}
}

func TestWriteOncePreservesPublishedState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	if err := writeOnce(path, []byte("first")); err != nil {
		t.Fatal(err)
	}

	if err := writeOnce(path, []byte("second")); !errors.Is(err, os.ErrExist) {
		t.Fatalf("unexpected second publication: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil || string(data) != "first" {
		t.Fatalf("published content changed: %q, %v", data, err)
	}
}
