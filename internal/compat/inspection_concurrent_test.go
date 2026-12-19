package compat

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/snapshot"
)

// TestL02ReadOnlyInspectionDuringPublication invokes the actual CLI while
// isolated, fenced fake publication and current selection are paused.
func TestL02ReadOnlyInspectionDuringPublication(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	tmp := t.TempDir()
	binary := filepath.Join(tmp, labName)
	build := exec.Command("go", "build", "-o", binary, "./cmd/k8labs")

	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build CLI: %v: %s", err, out)
	}

	store := filepath.Join(tmp, "snapshots")
	id := "2026-10-15T12-00-00Z"
	cluster := labName
	stage := filepath.Join(store, cluster, "staging", id)
	published := filepath.Join(store, cluster, "snapshots", id)

	leases := filepath.Join(tmp, "locks")
	for _, dir := range []string{stage, filepath.Dir(published), leases} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	journal, _ := json.Marshal(
		snapshot.Journal{SchemaVersion: 1, Snapshot: id, Cluster: cluster, Phase: statusComplete, Current: "completed"},
	)
	files := map[string][]byte{
		etcdLabel:   []byte("data"),
		fieldKind:   []byte(fieldKind),
		capiLabel:   []byte(capiLabel),
		journalName: journal,
	}

	meta := snapshot.Metadata{
		SchemaVersion: 2,
		ID:            id,
		Cluster:       cluster,
		KindCluster:   fieldKind,
		Status:        statusComplete,
		ToolVersion:   "test",
		Paths:         snapshot.Paths{Etcd: etcdLabel, KindConfig: fieldKind, CAPIState: capiLabel, Journal: journalName},
		Etcd: json.RawMessage(
			`{"file":"etcd","member":"m","peer_url":"p","endpoint":"e","revision":1,"keys":1,"size":1,"server_version":"v"}`,
		),
		Kind: json.RawMessage(`{"name":"kind","node":"node","config_file":"kind","config_sha256":"x"}`),
	}
	for _, name := range []string{etcdLabel, fieldKind, capiLabel, journalName} {
		data := files[name]
		if err := os.WriteFile(filepath.Join(stage, name), data, 0o600); err != nil {
			t.Fatal(err)
		}

		sum := sha256.Sum256(data)
		meta.Files = append(meta.Files, snapshot.File{Name: name, Size: uint64(len(data)), SHA256: fmt.Sprintf("%x", sum)})
	}

	raw, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(filepath.Join(stage, "metadata.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	sum := sha256.Sum256(raw)
	hashes := func(dir string) map[string][32]byte {
		t.Helper()

		out := map[string][32]byte{}

		for _, name := range []string{etcdLabel, fieldKind, capiLabel, journalName, "metadata.json"} {
			b, e := os.ReadFile(filepath.Join(dir, name))
			if e != nil {
				t.Fatal(e)
			}

			out[name] = sha256.Sum256(b)
		}

		return out
	}
	before := hashes(stage)

	configData, err := os.ReadFile(filepath.Join(root, "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	kind := filepath.Join(tmp, "fake-kind")
	if err = os.WriteFile(kind, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	cfg := strings.Replace(string(configData), "snapshot_dir: ~/.local/state/k8labs/snapshots", "snapshot_dir: "+store, 1)
	cfg = strings.Replace(cfg, "kind: kind", "kind: "+kind, 1)

	cfgPath := filepath.Join(tmp, "config.yaml")
	if err = os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	run := func(args ...string) string {
		t.Helper()

		cmd := exec.Command(binary, append([]string{quietFlag, configFlag, cfgPath, jsonFlag}, args...)...)
		cmd.Dir = tmp

		out, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatalf("CLI %v: %v: %s", args, e, out)
		}

		return string(out)
	}
	owner := ownership.Identity{Installation: "i", Network: "n", ClusterUID: "c", OwnerUID: "o", Generation: 1}
	observe := func(context.Context) (ownership.Identity, error) { return owner, nil }
	fence := func(context.Context) error { return nil }

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	entered := make(chan struct{})
	release := make(chan struct{})

	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })

	done := make(chan error, 1)

	var once sync.Once

	p := snapshot.PublicationRequest{
		Store:          store,
		LeaseDir:       leases,
		JournalPath:    filepath.Join(tmp, "publish.json"),
		Cluster:        cluster,
		ID:             id,
		MetadataSHA256: fmt.Sprintf("%x", sum),
		PlanSHA256:     strings.Repeat("a", 64),
		OperationKey:   "publish",
		Owner:          owner,
		ObserveOwner:   observe,
		Fence:          fence,
		VerifyInventory: func(context.Context, snapshot.Metadata) error {
			once.Do(func() { close(entered); <-release })
			return nil
		},
	}
	go func() { done <- snapshot.PublishStaged(ctx, p) }()

	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	if got := run(commandSnapshot, commandList); strings.Contains(got, id) {
		t.Fatalf("staging appeared as published: %s", got)
	}

	if got := run(commandSnapshot, verifyCommand); strings.Contains(got, id) {
		t.Fatalf("staging verified as published: %s", got)
	}

	if got := run(commandCluster, commandStatus); strings.Contains(got, id) {
		t.Fatalf("staging appeared in status: %s", got)
	}

	if got := hashes(stage); !maps.Equal(got, before) {
		t.Fatal("inspection changed staging")
	}

	releaseOnce.Do(func() { close(release) })

	if err := <-done; err != nil {
		t.Fatal(err)
	}

	entered2 := make(chan struct{})
	release2 := make(chan struct{})

	var releaseOnce2 sync.Once
	defer releaseOnce2.Do(func() { close(release2) })

	done2 := make(chan error, 1)

	var once2 sync.Once

	cur := snapshot.CurrentRequest{
		Store:           store,
		LeaseDir:        leases,
		JournalPath:     filepath.Join(tmp, "current.json"),
		Cluster:         cluster,
		ID:              id,
		OperationKey:    "current",
		PlanSHA256:      strings.Repeat("a", 64),
		Owner:           owner,
		ObserveOwner:    observe,
		Fence:           fence,
		VerifyInventory: func(context.Context, string) error { once2.Do(func() { close(entered2); <-release2 }); return nil },
	}
	go func() { done2 <- snapshot.SwitchCurrent(ctx, cur) }()

	select {
	case <-entered2:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	for _, args := range [][]string{{commandSnapshot, commandList}, {commandSnapshot, verifyCommand}, {commandCluster, commandStatus}} {
		got := run(args...)
		if !strings.Contains(got, id) {
			t.Fatalf("published snapshot missing from %v: %s", args, got)
		}
	}

	if _, err := os.Lstat(filepath.Join(store, cluster, "current")); !os.IsNotExist(err) {
		t.Fatalf("inspection changed current: %v", err)
	}

	if got := hashes(published); !maps.Equal(got, before) {
		t.Fatal("inspection changed published snapshot")
	}

	releaseOnce2.Do(func() { close(release2) })

	if err := <-done2; err != nil {
		t.Fatal(err)
	}

	target, err := os.Readlink(filepath.Join(store, cluster, "current"))
	if err != nil || target != "snapshots/"+id {
		t.Fatalf("current target %q: %v", target, err)
	}

	if got := hashes(published); !maps.Equal(got, before) {
		t.Fatal("publication changed snapshot content")
	}
}
