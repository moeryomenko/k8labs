package compat

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestOfflineStatusNeverInvokesKind(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	marker := filepath.Join(dir, "kind-called")
	kind := filepath.Join(dir, "kind")
	if err = os.WriteFile(kind, []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(repo, "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	config := strings.Replace(string(data), "    kind: kind", "    kind: "+kind, 1)
	if config == string(data) {
		t.Fatal("kind config fixture changed")
	}
	path := filepath.Join(dir, "k8labs.yaml")
	if err = os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
		fail bool
		json bool
	}{
		{"offline", []string{"--offline", "cluster", "status", "--management-kubeconfig", "/nonexistent"}, true, false},
		{"offline dry", []string{"--offline", "--dry-run", "cluster", "status"}, false, false},
		{"offline dry json", []string{"--offline", "--dry-run", "--json", "cluster", "status"}, false, true},
		{"offline dry output json", []string{"--offline", "--dry-run", "cluster", "status", "--output", "json"}, false, true},
		{"dry json", []string{"--dry-run", "--json", "cluster", "status"}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			root := &cobra.Command{Use: "k8labs", SilenceErrors: true, SilenceUsage: true}
			root.SetOut(&out)
			root.SetErr(&out)
			Register(root)
			root.SetArgs(append([]string{"--quiet", "--config", path}, tc.args...))
			err := root.Execute()
			if tc.fail {
				if err == nil || !strings.Contains(err.Error(), "--offline") || out.Len() != 0 {
					t.Fatalf("error=%v output=%q", err, out.String())
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if tc.json {
				var v struct {
					Cluster, Observation, Reason string
					Offline                      bool
					Facts                        any
				}
				if err = json.Unmarshal(out.Bytes(), &v); err != nil || v.Cluster != "k8labs" || v.Observation != "skipped" || v.Reason != "dry-run" || v.Facts != nil || v.Offline != strings.Contains(tc.name, "offline") {
					t.Fatalf("JSON=%q parsed=%+v err=%v", out.String(), v, err)
				}
			}
			if _, err = os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("kind executed: %v", err)
			}
		})
	}
}

func TestOfflineDryStatusRejectsInvalidOutput(t *testing.T) {
	rootPath, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"bogus", "table json", " json", "json "} {
		root := &cobra.Command{Use: "k8labs", SilenceErrors: true, SilenceUsage: true}
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		Register(root)
		root.SetArgs([]string{"--quiet", "--offline", "--dry-run", "--config", filepath.Join(rootPath, "k8labs.yaml"), "cluster", "status", "--output", format})
		if err := root.Execute(); err == nil || out.Len() != 0 {
			t.Fatalf("format=%q err=%v output=%q", format, err, out.String())
		}
	}
}
