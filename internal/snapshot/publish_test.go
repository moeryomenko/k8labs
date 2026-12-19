package snapshot

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

func publicationFixture(t *testing.T) (request PublicationRequest, root string) {
	t.Helper()
	base := t.TempDir()
	store := filepath.Join(base, "store")
	id := fixtureSnapshotID
	stage := filepath.Join(store, "c", "staging", id)
	dest := filepath.Join(store, "c", "snapshots")

	locks := filepath.Join(base, "locks")
	for _, p := range []string{stage, dest, locks} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	journal, _ := json.Marshal(Journal{
		SchemaVersion: 1, Snapshot: id, Cluster: "c", PID: 1, StartedAt: 1, UpdatedAt: 2,
		Phase: statusComplete, LastCompleted: testValueCompleted, Current: testValueCompleted,
		Steps: map[string]uint64{testValueCompleted: 2},
	})
	files := map[string][]byte{
		etcdLabel:   []byte(dataLabel),
		fieldKind:   []byte(fieldKind),
		capiLabel:   []byte(capiLabel),
		journalName: journal,
	}

	m := Metadata{
		SchemaVersion: 2,
		ID:            id,
		Cluster:       "c",
		KindCluster:   fieldKind,
		Status:        statusComplete,
		ToolVersion:   testValueTest,
		Paths:         Paths{Etcd: etcdLabel, KindConfig: fieldKind, CAPIState: capiLabel, Journal: journalName},
		Etcd: json.RawMessage(
			`{"file":"etcd","member":"m","peer_url":"p","endpoint":"e","revision":1,"keys":1,"size":1,"server_version":"v"}`,
		),
		Kind: json.RawMessage(`{"name":"kind","node":"node","config_file":"kind","config_sha256":"x"}`),
	}
	for _, name := range []string{etcdLabel, fieldKind, capiLabel, journalName} {
		b := files[name]
		if err := os.WriteFile(filepath.Join(stage, name), b, 0o600); err != nil {
			t.Fatal(err)
		}

		h := sha256.Sum256(b)
		m.Files = append(m.Files, File{Name: name, Size: uint64(len(b)), SHA256: fmt.Sprintf("%x", h)})
	}

	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(filepath.Join(stage, "metadata.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}

	h := sha256.Sum256(b)
	owner := ownership.Identity{Installation: "i", Network: "n", ClusterUID: "c", OwnerUID: "o", Generation: 1}
	p := PublicationRequest{
		Store:           store,
		LeaseDir:        locks,
		JournalPath:     filepath.Join(base, "ops.json"),
		Cluster:         "c",
		ID:              id,
		MetadataSHA256:  fmt.Sprintf("%x", h),
		PlanSHA256:      strings.Repeat("a", 64),
		OperationKey:    "op",
		Owner:           owner,
		ObserveOwner:    func(context.Context) (ownership.Identity, error) { return owner, nil },
		VerifyInventory: func(context.Context, Metadata) error { return nil },
		Fence:           func(context.Context) error { return nil },
	}

	return p, stage
}

func TestPublicationRecoversEveryBoundary(t *testing.T) {
	for _, boundary := range []string{"intent", "renamed", "synced"} {
		t.Run(boundary, func(t *testing.T) {
			p, _ := publicationFixture(t)

			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()

			err := publishStaged(ctx, p, func(at string) error {
				if at == boundary {
					return errors.New("injected crash")
				}

				return nil
			})
			if err == nil {
				t.Fatal("fault not observed")
			}

			if err = PublishStaged(ctx, p); err != nil {
				t.Fatal(err)
			}

			if err = VerifySnapshot(p.Store, p.Cluster, p.ID); err != nil {
				t.Fatal(err)
			}

			records, dirty, err := (ownership.Store{Path: p.JournalPath}).Read()
			if err != nil || dirty || len(records) != 1 || records[0].State != ownership.Verified {
				t.Fatal(records, dirty, err)
			}

			if _, err = os.Lstat(filepath.Join(p.Store, p.Cluster, "current")); !os.IsNotExist(err) {
				t.Fatal("publication changed current", err)
			}
		})
	}
}

func TestPublicationDryRunAndRejectsExtraData(t *testing.T) {
	p, stage := publicationFixture(t)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	p.DryRun = true
	if err := PublishStaged(ctx, p); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(p.JournalPath); !os.IsNotExist(err) {
		t.Fatal("dry run wrote journal", err)
	}

	if err := os.WriteFile(filepath.Join(stage, testKeyExtra), []byte("preserve"), 0o600); err != nil {
		t.Fatal(err)
	}

	p.DryRun = false
	if err := PublishStaged(ctx, p); err == nil {
		t.Fatal("unrecorded data accepted")
	}

	if _, err := os.Stat(filepath.Join(stage, testKeyExtra)); err != nil {
		t.Fatal("extra data lost", err)
	}
}

func TestPublicationBlocksMissingInventory(t *testing.T) {
	p, stage := publicationFixture(t)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	p.VerifyInventory = func(context.Context, Metadata) error { return errors.New("expected disk missing") }
	if err := PublishStaged(ctx, p); err == nil {
		t.Fatal("missing disk accepted")
	}

	if _, err := os.Stat(stage); err != nil {
		t.Fatal("staging changed", err)
	}

	if _, err := os.Stat(filepath.Join(p.Store, p.Cluster, "snapshots", p.ID)); !os.IsNotExist(err) {
		t.Fatal("incomplete snapshot published", err)
	}
}

func TestPublicationRejectsSymlinkAndOversize(t *testing.T) {
	for _, tc := range []string{"candidate symlink", "metadata oversized", "file symlink", "dot cluster"} {
		t.Run(tc, func(t *testing.T) {
			p, stage := publicationFixture(t)

			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()

			switch tc {
			case "candidate symlink":
				moved := stage + "-real"
				if err := os.Rename(stage, moved); err != nil {
					t.Fatal(err)
				}

				if err := os.Symlink(filepath.Base(moved), stage); err != nil {
					t.Fatal(err)
				}
			case "metadata oversized":
				b := make([]byte, (4<<20)+1)
				if err := os.WriteFile(filepath.Join(stage, "metadata.json"), b, 0o600); err != nil {
					t.Fatal(err)
				}

				h := sha256.Sum256(b)
				p.MetadataSHA256 = fmt.Sprintf("%x", h)
			case "file symlink":
				if err := os.Remove(filepath.Join(stage, etcdLabel)); err != nil {
					t.Fatal(err)
				}

				if err := os.Symlink(fieldKind, filepath.Join(stage, etcdLabel)); err != nil {
					t.Fatal(err)
				}
			case "dot cluster":
				p.Cluster = "."
			}

			if err := PublishStaged(ctx, p); err == nil {
				t.Fatal("unsafe path or input accepted")
			}
		})
	}
}

func TestPublicationOwnershipBeforeFence(t *testing.T) {
	p, _ := publicationFixture(t)
	foreign := p.Owner
	foreign.ClusterUID = "foreign"
	p.ObserveOwner = func(context.Context) (ownership.Identity, error) { return foreign, nil }
	fenced := false
	p.Fence = func(context.Context) error { fenced = true; return nil }

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := PublishStaged(ctx, p); err == nil || fenced {
		t.Fatal("foreign ownership passed fence", err)
	}
}

func TestPublicationResumesAfterAcknowledgment(t *testing.T) {
	p, _ := publicationFixture(t)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := publishStaged(ctx, p, func(at string) error {
		if at == "synced" {
			return errors.New("crash before acknowledgment")
		}

		return nil
	}); err == nil {
		t.Fatal("fault not observed")
	}

	store := ownership.Store{Path: p.JournalPath}
	if err := store.Advance(p.OperationKey, ownership.Acknowledged, json.RawMessage(`{"renamed":true}`)); err != nil {
		t.Fatal(err)
	}

	if err := PublishStaged(ctx, p); err != nil {
		t.Fatal(err)
	}

	records, dirty, err := store.Read()
	if err != nil || dirty || len(records) != 1 || records[0].State != ownership.Verified {
		t.Fatal(records, dirty, err)
	}
}

func TestPublicationRejectsExistingDestinationWithoutIntent(t *testing.T) {
	p, stage := publicationFixture(t)

	dest := filepath.Join(p.Store, p.Cluster, "snapshots", p.ID)
	if err := os.Rename(stage, dest); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := PublishStaged(ctx, p); err == nil {
		t.Fatal("unowned existing destination accepted")
	}

	if _, err := os.Stat(p.JournalPath); !os.IsNotExist(err) {
		t.Fatal("unexpected publication journal", err)
	}
}
