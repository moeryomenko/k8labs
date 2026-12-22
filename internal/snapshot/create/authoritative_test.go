package create

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

const testInventoryOwner = "owner"

func TestAuthoritativeInventoryAndResume(t *testing.T) {
	lab := newTestLab(t)
	staging := lab.staging(testID)
	inputs := resolveTestInputs(t, lab.request(testID, testNow))
	first := filepath.Join(t.TempDir(), "root.raw")
	second := filepath.Join(t.TempDir(), "extra.raw")
	writeTestFile(t, first, "root")
	writeTestFile(t, second, "extra")
	disks := []VMDisk{{Machine: testInventoryOwner, Source: first}, {Machine: testInventoryOwner, Source: second}}
	calls := 0
	failure := errors.New("publish failed")
	publisher := PublisherFunc(func(context.Context, PublishRequest) error { calls++; return failure })

	req := BuildRequest{
		Layout:    lab.layout,
		Staging:   staging,
		Inputs:    inputs,
		Runner:    newLabRunner(scriptedRunner(), staging),
		Tools:     lab.tools(),
		Publisher: publisher,
		Disks:     disks,
	}
	if _, err := Build(buildContext(t), req); !errors.Is(err, failure) {
		t.Fatalf("Build: %v", err)
	}

	metadata, err := ReadMetadata(staging.Directory)
	if err != nil {
		t.Fatal(err)
	}

	if len(metadata.VMDisks) != 2 || metadata.VMDisks[0].Source != first || metadata.VMDisks[1].Source != second ||
		metadata.VMDisks[0].File == metadata.VMDisks[1].File {
		t.Fatalf("disks: %+v", metadata.VMDisks)
	}

	req.Disks = []VMDisk{{Machine: "other", Source: first}, disks[1]}
	if _, err := Build(buildContext(t), req); err == nil {
		t.Fatal("mismatched inventory accepted")
	}

	if calls != 1 {
		t.Fatalf("publisher calls: %d", calls)
	}

	if _, err := os.Stat(staging.Directory); err != nil {
		t.Fatal(err)
	}

	req.Disks = disks
	if _, err := Build(buildContext(t), req); !errors.Is(err, failure) {
		t.Fatalf("resume: %v", err)
	}

	if _, err := os.Stat(staging.Directory); err != nil {
		t.Fatal(err)
	}
}

func TestAuthoritativeMissingDiskDoesNotPublish(t *testing.T) {
	lab := newTestLab(t)
	staging := lab.staging(testID)
	calls := 0

	req := BuildRequest{
		Layout:    lab.layout,
		Staging:   staging,
		Inputs:    resolveTestInputs(t, lab.request(testID, testNow)),
		Runner:    newLabRunner(scriptedRunner(), staging),
		Tools:     lab.tools(),
		Disks:     []VMDisk{{Machine: testInventoryOwner, Source: filepath.Join(t.TempDir(), "missing.raw")}},
		Publisher: PublisherFunc(func(context.Context, PublishRequest) error { calls++; return nil }),
	}
	if _, err := Build(buildContext(t), req); err == nil {
		t.Fatal("missing disk accepted")
	}

	if calls != 0 {
		t.Fatal("published incomplete inventory")
	}
}
