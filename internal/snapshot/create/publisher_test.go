package create

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/snapshot"
)

func TestFencedPublisherUsesOwnerFenceAndVerifiedJournals(t *testing.T) {
	lab := newTestLab(t)
	inputs := resolveTestInputs(t, lab.request(testID, testNow))
	staging := lab.staging(testID)
	publisher := newTestPublisher(t)

	fenced := 0
	observed := 0
	inventoryChecks := 0

	publisher.Fence = func(context.Context) error {
		fenced++

		return nil
	}
	publisher.ObserveOwner = func(context.Context) (ownership.Identity, error) {
		observed++

		return publisher.Owner, nil
	}
	publisher.VerifyInventory = func(context.Context, snapshot.Metadata) error {
		inventoryChecks++

		return nil
	}

	if _, err := buildSnapshot(
		t,
		lab,
		staging,
		inputs,
		newLabRunner(scriptedRunner(), staging),
		publisher,
	); err != nil {
		t.Fatal(err)
	}

	if fenced < 2 || observed < 2 || inventoryChecks < 1 {
		t.Fatalf("callbacks fenced=%d observed=%d inventory=%d", fenced, observed, inventoryChecks)
	}

	requireVerifiedRecord(t, publisher.PublishJournalPath, "snapshot-publish")
	requireVerifiedRecord(t, publisher.CurrentJournalPath, "snapshot-current")

	if got := readCurrentTarget(t, lab.layout); got != SnapshotsDir+"/"+testID {
		t.Fatalf("current target = %q", got)
	}
}

func TestFencedPublisherRejectsForeignOwnerBeforeFence(t *testing.T) {
	lab := newTestLab(t)
	inputs := resolveTestInputs(t, lab.request(testID, testNow))
	staging := writePreparedTree(t, lab.layout, lab.kindConfig, testID)
	publisher := newTestPublisher(t)

	foreign := publisher.Owner
	foreign.ClusterUID = "foreign-cluster"
	publisher.ObserveOwner = func(context.Context) (ownership.Identity, error) {
		return foreign, nil
	}

	fenced := false
	publisher.Fence = func(context.Context) error {
		fenced = true

		return nil
	}

	_, err := buildSnapshot(t, lab, staging, inputs, NewRecordingRunner(), publisher)
	requireErrorContains(t, err, "ownership identity changed")

	if fenced {
		t.Fatal("fence ran after foreign ownership")
	}

	requireNothingPublished(t, lab, staging.Directory)
}

func TestFencedPublisherRequiresParentDeadline(t *testing.T) {
	lab := newTestLab(t)
	inputs := resolveTestInputs(t, lab.request(testID, testNow))
	staging := writePreparedTree(t, lab.layout, lab.kindConfig, testID)
	publisher := newTestPublisher(t)

	_, err := Build(context.Background(), BuildRequest{
		Layout:    lab.layout,
		Staging:   staging,
		Inputs:    inputs,
		Runner:    NewRecordingRunner(),
		Tools:     lab.tools(),
		Publisher: publisher,
	})
	requireErrorContains(t, err, "publication requires deadline")
	requireNothingPublished(t, lab, staging.Directory)
}

func TestPreparedTreePublicationFailureRemovesStaging(t *testing.T) {
	lab := newTestLab(t)
	inputs := resolveTestInputs(t, lab.request(testID, testNow))
	staging := writePreparedTree(t, lab.layout, lab.kindConfig, testID)
	publisher := PublisherFunc(func(context.Context, PublishRequest) error {
		return errors.New("prepared publication rejected")
	})

	_, err := buildSnapshot(t, lab, staging, inputs, NewRecordingRunner(), publisher)
	requireErrorContains(t, err, "prepared publication rejected")
	requireNothingPublished(t, lab, staging.Directory)
}

func TestFencedPublisherRejectsFenceFailure(t *testing.T) {
	lab := newTestLab(t)
	inputs := resolveTestInputs(t, lab.request(testID, testNow))
	staging := writePreparedTree(t, lab.layout, lab.kindConfig, testID)
	publisher := newTestPublisher(t)
	publisher.Fence = func(context.Context) error {
		return errors.New("fence failed")
	}

	_, err := buildSnapshot(t, lab, staging, inputs, NewRecordingRunner(), publisher)
	requireErrorContains(t, err, "fence failed")
	requireNothingPublished(t, lab, staging.Directory)
}

func TestPublicationFailureRollsBackStagingAndKeepsPrevious(t *testing.T) {
	lab := newTestLab(t)
	firstInputs := resolveTestInputs(t, lab.request(testID, testNow))
	firstStaging := lab.staging(testID)

	previous, err := buildSnapshot(
		t,
		lab,
		firstStaging,
		firstInputs,
		newLabRunner(scriptedRunner(), firstStaging),
		newTestPublisher(t),
	)
	if err != nil {
		t.Fatal(err)
	}

	before, err := os.ReadFile(filepath.Join(previous, MetadataFile))
	if err != nil {
		t.Fatal(err)
	}

	secondInputs := resolveTestInputs(t, lab.request(testSecondID, testNow+60))
	secondStaging := lab.staging(testSecondID)
	publisher := PublisherFunc(func(context.Context, PublishRequest) error {
		return errors.New("publication rejected")
	})

	_, err = buildSnapshot(
		t,
		lab,
		secondStaging,
		secondInputs,
		newLabRunner(scriptedRunner(), secondStaging),
		publisher,
	)
	requireErrorContains(t, err, "publication rejected")

	requireRolledBack(t, lab, secondStaging.Directory, previous, before, testID)
}

func TestPrepareStagingFailureCleansUp(t *testing.T) {
	lab := newTestLab(t)
	inputs := resolveTestInputs(t, lab.request(testID, testNow))
	staging := lab.staging(testID)
	blocker := filepath.Join(lab.root, "blocker")
	writeTestFile(t, blocker, "not a directory")
	staging.Directory = filepath.Join(blocker, testID)

	_, err := buildSnapshot(
		t,
		lab,
		staging,
		inputs,
		newLabRunner(scriptedRunner(), staging),
		newTestPublisher(t),
	)
	if err == nil {
		t.Fatal("build accepted staging under a file")
	}
}

func TestFencedPublisherDerivesCurrentInventoryFromPublishedMetadata(t *testing.T) {
	lab := newTestLab(t)
	inputs := resolveTestInputs(t, lab.request(testID, testNow))
	staging := lab.staging(testID)
	publisher := newTestPublisher(t)
	publisher.VerifyCurrentInventory = nil

	checked := false
	publisher.VerifyInventory = func(context.Context, snapshot.Metadata) error {
		checked = true

		return nil
	}

	if _, err := buildSnapshot(
		t,
		lab,
		staging,
		inputs,
		newLabRunner(scriptedRunner(), staging),
		publisher,
	); err != nil {
		t.Fatal(err)
	}

	if !checked {
		t.Fatal("current inventory callback did not run")
	}
}

func requireVerifiedRecord(t *testing.T, path, action string) {
	t.Helper()

	records, dirty, err := (ownership.Store{Path: path}).Read()
	if err != nil {
		t.Fatal(err)
	}

	if dirty || len(records) != 1 {
		t.Fatalf("journal records = %+v dirty=%v", records, dirty)
	}

	if records[0].Action != action || records[0].State != ownership.Verified {
		t.Fatalf("journal record = %+v", records[0])
	}
}

func requireNothingPublished(t *testing.T, lab testLab, staging string) {
	t.Helper()

	if _, err := os.Stat(lab.layout.SnapshotDir(testID)); !os.IsNotExist(err) {
		t.Fatalf("failed snapshot published: %v", err)
	}

	if _, err := os.Lstat(lab.layout.CurrentLink()); !os.IsNotExist(err) {
		t.Fatalf("current link created: %v", err)
	}

	if _, err := os.Stat(staging); !os.IsNotExist(err) {
		t.Fatalf("staging remains: %v", err)
	}
}
