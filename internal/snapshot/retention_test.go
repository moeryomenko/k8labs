package snapshot

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

func TestRetentionPlansOnlyWithFencedCompleteInventory(t *testing.T) {
	p, _ := publicationFixture(t)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := PublishStaged(ctx, p); err != nil {
		t.Fatal(err)
	}

	oldDir := filepath.Join(p.Store, p.Cluster, "snapshots", p.ID)
	newID := "2026-10-15T12-00-01Z"

	newDir := filepath.Join(p.Store, p.Cluster, "snapshots", newID)
	if err := os.Mkdir(newDir, 0o700); err != nil {
		t.Fatal(err)
	}

	var metadata Metadata

	b, err := os.ReadFile(filepath.Join(oldDir, "metadata.json"))
	if err != nil {
		t.Fatal(err)
	}

	if err = json.Unmarshal(b, &metadata); err != nil {
		t.Fatal(err)
	}

	metadata.ID = newID
	for i := range metadata.Files {
		name := metadata.Files[i].Name

		data, err := os.ReadFile(filepath.Join(oldDir, name))
		if err != nil {
			t.Fatal(err)
		}

		if name == metadata.Paths.Journal {
			var journal Journal
			if err = json.Unmarshal(data, &journal); err != nil {
				t.Fatal(err)
			}

			journal.Snapshot = newID

			data, err = json.Marshal(journal)
			if err != nil {
				t.Fatal(err)
			}
		}

		sum := sha256.Sum256(data)
		metadata.Files[i].Size = uint64(len(data))
		metadata.Files[i].SHA256 = fmt.Sprintf("%x", sum)

		if err = os.WriteFile(filepath.Join(newDir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	b, err = json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(filepath.Join(newDir, "metadata.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}

	fenced := false
	req := RetentionRequest{
		Store:        p.Store,
		LeaseDir:     p.LeaseDir,
		Cluster:      p.Cluster,
		Keep:         1,
		Owner:        p.Owner,
		ObserveOwner: func(context.Context) (ownership.Identity, error) { return p.Owner, nil },
		Fence:        func(context.Context) error { fenced = true; return nil },
		ObservePinned: func(context.Context) ([]string, error) {
			if !fenced {
				return nil, errors.New("no fence")
			}

			return nil, nil
		},
	}

	candidates, err := PlanRetention(ctx, req)
	if err != nil || len(candidates) != 1 || candidates[0] != p.ID {
		t.Fatalf("candidates %v: %v", candidates, err)
	}

	req.ObservePinned = func(context.Context) ([]string, error) { return []string{p.ID}, nil }

	candidates, err = PlanRetention(ctx, req)
	if err != nil || len(candidates) != 0 {
		t.Fatalf("pinned: %v %v", candidates, err)
	}

	req.ObservePinned = func(context.Context) ([]string, error) { return nil, errors.New("inventory incomplete") }
	if _, err = PlanRetention(ctx, req); err == nil {
		t.Fatal("incomplete inventory accepted")
	}

	if _, err = os.Stat(oldDir); err != nil {
		t.Fatalf("planner deleted snapshot: %v", err)
	}
}
