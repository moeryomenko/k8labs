package ownership

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func owner() Identity {
	return Identity{Installation: "k8labs", Network: "net", ClusterUID: "cluster", OwnerUID: "machine", Generation: 1}
}

func TestJournalTransitionsAndDirty(t *testing.T) {
	s := Store{Path: filepath.Join(t.TempDir(), "journal.json")}

	r := Record{
		Key:           "op-1",
		Action:        "apply",
		Owner:         owner(),
		Before:        json.RawMessage(`{"old":1}`),
		Preconditions: json.RawMessage(`{"uid":"machine"}`),
	}
	if err := s.Begin(r); err != nil {
		t.Fatal(err)
	}

	if err := s.Begin(r); err == nil {
		t.Fatal("duplicate key accepted")
	}

	if err := s.Advance(r.Key, Verified, json.RawMessage(`{}`)); err == nil {
		t.Fatal("skipped acknowledgement")
	}

	if err := s.Advance(r.Key, Acknowledged, json.RawMessage(`{"reply":true}`)); err != nil {
		t.Fatal(err)
	}

	if err := s.Advance(r.Key, Verified, json.RawMessage(`{"actual":true}`)); err != nil {
		t.Fatal(err)
	}

	records, _, err := s.Read()
	if err != nil || len(records) != 1 || string(records[0].Acknowledgment) != `{"reply":true}` ||
		string(records[0].Observed) != `{"actual":true}` {
		t.Fatalf("records=%v err=%v", records, err)
	}

	if err := s.SetDirty(true); err != nil {
		t.Fatal(err)
	}

	r.Key = "op-2"
	if err := s.Begin(r); err == nil {
		t.Fatal("dirty journal allowed mutation")
	}

	info, err := os.Stat(s.Path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v err %v", info, err)
	}
}

func TestExactIdentity(t *testing.T) {
	a := owner()
	b := a

	b.Installation = "k8labs-2"
	if a.Match(b) == nil {
		t.Fatal("prefix matched foreign owner")
	}

	b = a

	b.Generation++
	if a.Match(b) == nil {
		t.Fatal("generation mismatch accepted")
	}

	b = a

	b.OwnerUID = ""
	if a.Match(b) == nil {
		t.Fatal("unknown owner accepted")
	}
}

func TestStableLeaseAndCancellation(t *testing.T) {
	dir := t.TempDir()
	scopes := []Scope{{Host, "h"}, {Cluster, "c"}}

	release, err := Acquire(context.Background(), dir, scopes)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()

	if _, err = Acquire(ctx, dir, scopes); err == nil {
		t.Fatal("parallel lease accepted")
	}

	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 2 {
		t.Fatalf("lock files: %v %v", files, err)
	}

	before, err := os.Stat(filepath.Join(dir, files[0].Name()))
	if err != nil {
		t.Fatal(err)
	}

	release()
	release()

	again, err := Acquire(context.Background(), dir, scopes)
	if err != nil {
		t.Fatal(err)
	}
	defer again()

	after, err := os.Stat(filepath.Join(dir, files[0].Name()))
	if err != nil || !os.SameFile(before, after) {
		t.Fatal("lock inode replaced")
	}

	if _, err = Acquire(context.Background(), dir, []Scope{{Run, "r"}, {Host, "h"}}); err == nil {
		t.Fatal("invalid order accepted")
	}
}

func TestInheritedLeaseReleaseIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	scopes := []Scope{{Host, "synthetic-host"}, {Cluster, "synthetic-cluster"}}

	lease, err := AcquireLease(context.Background(), dir, scopes)
	if err != nil {
		t.Fatal(err)
	}

	files := lease.Files()
	if len(files) != 2 || files[0] == nil || files[1] == nil {
		t.Fatalf("lease descriptors: %v", files)
	}

	files[0] = nil

	if lease.Files()[0] == nil {
		t.Fatal("borrowed slice mutated lease")
	}

	lease.Release()
	lease.Release()

	again, err := AcquireLease(context.Background(), dir, scopes)
	if err != nil {
		t.Fatal(err)
	}

	again.Release()
}
