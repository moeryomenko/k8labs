package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStageAllowlist(t *testing.T) {
	for _, tc := range []struct{ data, want string }{{`{"format":"k8labs.single-placement-failure/v1","stage":"binding","success":false,"cleanup_verified":false}`, "binding"}, {`{"format":"k8labs.single-placement-failure/v1","stage":"secret","success":false,"cleanup_verified":false}`, invalidFailureLabel}, {`{"format":"k8labs.single-placement-failure/v1","stage":"binding","success":true,"cleanup_verified":false}`, invalidFailureLabel}, {`{"format":"k8labs.single-placement-failure/v1","stage":"binding","success":false}`, invalidFailureLabel}} {
		p := filepath.Join(t.TempDir(), "failure")
		if err := os.WriteFile(p, []byte(tc.data), 0o600); err != nil {
			t.Fatal(err)
		}

		if got := stage(p); got != tc.want {
			t.Fatalf("got %s want %s", got, tc.want)
		}
	}
}
