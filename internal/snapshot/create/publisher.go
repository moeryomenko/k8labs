package create

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/snapshot"
)

// PublishRequest carries the staged tree identity to a Publisher.
type PublishRequest struct {
	Store          string
	Cluster        string
	ID             string
	StagingDir     string
	MetadataSHA256 string
}

// Publisher publishes one verified staging directory and selects it as current.
type Publisher interface {
	Publish(ctx context.Context, request PublishRequest) error
}

// PublisherFunc adapts a function to Publisher.
type PublisherFunc func(ctx context.Context, request PublishRequest) error

// Publish invokes f when it is non-nil.
func (f PublisherFunc) Publish(ctx context.Context, request PublishRequest) error {
	if f == nil {
		return fmt.Errorf("missing snapshot publisher")
	}

	return f(ctx, request)
}

// FencedPublisher publishes through the parent snapshot ownership APIs.
//
// The caller supplies an exact owner identity, fresh owner observation, fence,
// and dedicated operation journals. Publication first moves the staging tree
// with snapshot.PublishStaged, then atomically selects current with
// snapshot.SwitchCurrent. No fencing or ownership check is weakened here.
// DryRun only verifies a staged tree through snapshot.PublishStaged and does
// not switch current.
type FencedPublisher struct {
	LeaseDir               string
	PublishJournalPath     string
	CurrentJournalPath     string
	PlanSHA256             string
	PublishOperationKey    string
	CurrentOperationKey    string
	Owner                  ownership.Identity
	ObserveOwner           func(context.Context) (ownership.Identity, error)
	VerifyInventory        func(context.Context, snapshot.Metadata) error
	VerifyCurrentInventory func(context.Context, string) error
	Fence                  func(context.Context) error
	DryRun                 bool
}

// Publish moves staging with parent snapshot.PublishStaged and then switches
// current with snapshot.SwitchCurrent.
func (p FencedPublisher) Publish(ctx context.Context, request PublishRequest) error {
	publication := snapshot.PublicationRequest{
		Store:           request.Store,
		LeaseDir:        p.LeaseDir,
		JournalPath:     p.PublishJournalPath,
		Cluster:         request.Cluster,
		ID:              request.ID,
		MetadataSHA256:  request.MetadataSHA256,
		PlanSHA256:      p.PlanSHA256,
		OperationKey:    p.PublishOperationKey,
		Owner:           p.Owner,
		ObserveOwner:    p.ObserveOwner,
		VerifyInventory: p.VerifyInventory,
		Fence:           p.Fence,
		DryRun:          p.DryRun,
	}

	if err := snapshot.PublishStaged(ctx, publication); err != nil {
		return err
	}

	if p.DryRun {
		return nil
	}

	current := snapshot.CurrentRequest{
		Store:           request.Store,
		LeaseDir:        p.LeaseDir,
		JournalPath:     p.CurrentJournalPath,
		Cluster:         request.Cluster,
		ID:              request.ID,
		OperationKey:    p.CurrentOperationKey,
		PlanSHA256:      p.PlanSHA256,
		Owner:           p.Owner,
		ObserveOwner:    p.ObserveOwner,
		Fence:           p.Fence,
		VerifyInventory: p.currentInventory(request.Store, request.Cluster),
	}

	return snapshot.SwitchCurrent(ctx, current)
}

func (p FencedPublisher) currentInventory(store, cluster string) func(context.Context, string) error {
	if p.VerifyCurrentInventory != nil {
		return p.VerifyCurrentInventory
	}

	if p.VerifyInventory == nil {
		return nil
	}

	return func(ctx context.Context, id string) error {
		metadataPath := filepath.Join(store, cluster, SnapshotsDir, id, MetadataFile)

		metadata, err := snapshot.ReadMetadata(metadataPath)
		if err != nil {
			return err
		}

		return p.VerifyInventory(ctx, metadata)
	}
}
