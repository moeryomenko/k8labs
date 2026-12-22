//go:build linux

package liveup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/moeryomenko/k8labs/internal/snapshot"
	"github.com/moeryomenko/k8labs/internal/snapshot/create"
)

// Prune protects current, explicit pins, and every live backing dependency.
func Prune(ctx context.Context, options CaptureOptions, keep int) (removed []string, result error) {
	if keep < 1 || !create.IsSnapshotID(options.ID) || !validName(options.Cluster) {
		return nil, errors.New("retention requires a positive keep count and a stable operation id")
	}

	if err := privateDir(options.Store); err != nil {
		return nil, err
	}

	if err := privateDir(options.DiskRoot); err != nil {
		return nil, err
	}

	target, err := prepare(options.Options)
	if err != nil {
		return nil, err
	}

	capture := liveCapture{target: target, options: options}
	if err := capture.acquire(ctx); err != nil {
		return nil, err
	}

	defer target.lease.Release()
	defer capture.clusterLease.Release()

	capture.client, err = target.snapshotClient(ctx)
	if err != nil {
		return nil, err
	}

	defer func() { result = errors.Join(result, capture.client.Close()) }()

	return capture.prune(ctx, keep)
}

func (c *liveCapture) prune(ctx context.Context, keep int) (removed []string, result error) {
	if err := c.client.CanResume(ctx); err != nil {
		return nil, err
	}

	prefix := filepath.Join(c.target.root, fmt.Sprintf("retention-%s-%d", c.options.ID, keep))
	if err := c.loadIntentAt(ctx, prefix+".json"); err != nil {
		return nil, err
	}

	if previous, found, err := completedPrune(prefix); found || err != nil {
		if err != nil {
			return nil, err
		}

		return previous, c.resume(ctx)
	}

	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
		defer cancel()

		result = errors.Join(result, c.resume(cleanup))
	}()

	if err := c.client.Acquire(ctx, c.pending.Fence); err != nil {
		return nil, err
	}

	removed, err := snapshot.PruneRetention(ctx, snapshot.RetentionRequest{
		Store: c.options.Store, LeaseDir: c.leaseDir, Cluster: c.options.Cluster, Keep: keep,
		Owner: c.owner, ObserveOwner: c.observeOwner,
		Fence: func(ctx context.Context) error {
			_, err := c.client.Inventory(ctx, c.pending.Fence)

			return err
		},
		ObservePinned: c.observeRetentionPins,
	})
	if err != nil {
		return removed, err
	}

	data, err := json.Marshal(removed)
	if err != nil {
		return removed, err
	}

	return removed, writeOnce(prefix+".complete", data)
}

func completedPrune(prefix string) (removed []string, found bool, result error) {
	raw, err := readBounded(prefix+".complete", 1<<20, true)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}

	if err != nil {
		return nil, false, err
	}

	err = json.Unmarshal(raw, &removed)

	return removed, true, err
}

func (c *liveCapture) observeRetentionPins(ctx context.Context) ([]string, error) {
	inventory, err := c.client.Inventory(ctx, c.pending.Fence)
	if err != nil {
		return nil, err
	}

	for _, disk := range inventory.GetDisks() {
		path := disk.GetPath()
		if !withinDiskRoot(c.options.DiskRoot, path) {
			return nil, fmt.Errorf("disk outside the fenced artifact mount: %s", path)
		}

		if err := requireStandaloneDisk(path); err != nil {
			return nil, err
		}
	}

	layout := create.NewSnapshotLayout(c.options.Store, c.options.Cluster)

	pins := snapshot.ScanPins(layout.SnapshotsDir(), []string{layout.OverlayDir()}, nil)
	if pins.Error != nil || len(pins.Dangling) != 0 || len(pins.Problems) != 0 {
		return nil, errors.Join(errors.New("overlay backing references are incomplete"), pins.Error)
	}

	ids := make([]string, 0, len(pins.Pins))
	for _, pin := range pins.Pins {
		ids = append(ids, pin.Snapshot)
	}

	return ids, nil
}

func requireStandaloneDisk(path string) error {
	if !strings.EqualFold(filepath.Ext(path), ".qcow2") {
		return nil
	}

	backing, err := snapshot.ReadBacking(path)
	if err != nil || backing != "" {
		return fmt.Errorf("cannot prove CAPH disk is standalone: %s", path)
	}

	return nil
}
