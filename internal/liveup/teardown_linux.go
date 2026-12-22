//go:build linux

package liveup

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/reconcile"
	"github.com/moeryomenko/k8labs/internal/snapshot"
	"github.com/moeryomenko/k8labs/internal/snapshot/create"
)

// Down publishes a verified recovery point before releasing one owned workload.
func Down(ctx context.Context, options CaptureOptions) error {
	if !create.IsSnapshotID(options.ID) {
		return errors.New("down requires an explicit snapshot id")
	}

	if err := snapshot.VerifySnapshot(options.Store, options.Cluster, options.ID); err != nil {
		if _, captureErr := Capture(ctx, options); captureErr != nil {
			return captureErr
		}
	}

	return teardown(ctx, options.Options, reconcile.Down, &options)
}

// Shutdown deletes the owned workload and then its management plane. Published
// snapshots remain available for recovery.
func Shutdown(ctx context.Context, options Options) error {
	return teardown(ctx, options, reconcile.Shutdown, nil)
}

type liveTeardown struct {
	target        *target
	identity      snapshot.RecoveryIdentity
	goal          reconcile.Goal
	namespace     string
	name          string
	snapshotGuard func() error
}

func teardown(ctx context.Context, options Options, goal reconcile.Goal, captured *CaptureOptions) error {
	t, err := prepare(options)
	if err != nil {
		return err
	}

	lease, err := lockTeardownHost(ctx)
	if err != nil {
		return err
	}

	t.lease = lease
	defer lease.Release()

	identity, err := t.teardownIdentity()
	if err != nil {
		return err
	}

	cluster, err := acquireLifecycleClusterLease(ctx, options, identity.WorkloadUID)
	if err != nil {
		return err
	}

	defer cluster.Release()

	operation := liveTeardown{target: t, identity: identity, goal: goal, namespace: t.namespace, name: t.workload}
	if captured != nil {
		if err := operation.bindSnapshot(*captured); err != nil {
			return err
		}
	}

	return operation.run(ctx)
}

func (d *liveTeardown) bindSnapshot(options CaptureOptions) error {
	if err := snapshot.VerifySnapshot(options.Store, options.Cluster, options.ID); err != nil {
		return err
	}

	layout := create.NewSnapshotLayout(options.Store, options.Cluster)
	path := filepath.Join(layout.SnapshotDir(options.ID), create.MetadataFile)

	metadata, err := snapshot.ReadMetadata(path)
	if err != nil {
		return err
	}

	if metadata.Recovery == nil || *metadata.Recovery != d.identity {
		return errors.New("snapshot belongs to a different workload")
	}

	mark := filepath.Join(d.target.root, "capture-"+options.ID+"-complete")

	capturedDigest, err := readBounded(mark, 64, true)
	if err != nil {
		return fmt.Errorf("down requires a locally completed capture: %w", err)
	}

	d.snapshotGuard = func() error {
		digest, err := create.FileSHA256(path)
		if err != nil || digest != string(capturedDigest) {
			return errors.Join(errors.New("down snapshot changed after capture"), err)
		}

		current, err := os.Readlink(layout.CurrentLink())
		if err != nil || current != filepath.Join(create.SnapshotsDir, options.ID) {
			return errors.Join(errors.New("down snapshot is no longer current"), err)
		}

		return nil
	}

	return d.snapshotGuard()
}

func lockTeardownHost(ctx context.Context) (*ownership.Lease, error) {
	netns, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		return nil, err
	}

	runtime := os.Getenv("XDG_RUNTIME_DIR")

	if err := privateDir(runtime); err != nil {
		return nil, err
	}

	dir := filepath.Join(runtime, "k8labs-live")
	if err := ensurePrivate(dir); err != nil {
		return nil, err
	}

	return ownership.AcquireLease(ctx, dir, []ownership.Scope{{Level: ownership.Host, Name: netns}})
}

func (t *target) teardownIdentity() (snapshot.RecoveryIdentity, error) {
	installation, err := readBounded(filepath.Join(t.root, "installation"), 128, true)
	if err != nil {
		return snapshot.RecoveryIdentity{}, err
	}

	decoded, err := hex.DecodeString(string(installation))
	if err != nil || len(decoded) != 16 {
		return snapshot.RecoveryIdentity{}, errors.New("invalid live installation identity")
	}

	t.owner.Installation = string(installation)

	management, err := readBounded(filepath.Join(t.root, "management.uid"), 128, true)
	if err != nil {
		return snapshot.RecoveryIdentity{}, err
	}

	workload, err := readBounded(filepath.Join(t.root, "workload.uid"), 256, true)
	if err != nil {
		return snapshot.RecoveryIdentity{}, err
	}

	cluster, system, ok := strings.Cut(strings.TrimSuffix(string(workload), "\n"), "\n")
	identity := snapshot.RecoveryIdentity{ManagementUID: string(management), ClusterUID: cluster, WorkloadUID: system}

	if !ok || !identity.Valid() || strings.Contains(system, "\n") {
		return snapshot.RecoveryIdentity{}, errors.New("incomplete teardown ownership identity")
	}

	return identity, nil
}

func (d liveTeardown) run(ctx context.Context) error {
	driver := reconcile.Driver{
		Lock: func(ctx context.Context) (func(), error) {
			return func() {}, d.target.check(ctx)
		},
		Observe: d.observe,
		Actions: []reconcile.Action{
			effect("release-workload", d.releaseWorkload),
			effect("delete-management", d.deleteManagement),
		},
	}

	return driver.Run(ctx, d.goal, d.identity.ClusterUID)
}

func (d liveTeardown) observe(ctx context.Context, goal reconcile.Goal) (reconcile.Observation, error) {
	exists, err := d.target.kindExists(ctx)
	if err != nil {
		return reconcile.Observation{}, err
	}

	if !exists {
		return d.observeAbsentManagement()
	}

	cluster, err := d.ownedCluster(ctx)
	if err != nil {
		return reconcile.Observation{}, err
	}

	if cluster != nil {
		return reconcile.Observation{Selected: "release-workload"}, nil
	}

	if err := d.verifyInfrastructureReleased(ctx); err != nil {
		return reconcile.Observation{}, err
	}

	if goal == reconcile.Down {
		return reconcile.Observation{Done: true}, nil
	}

	return reconcile.Observation{Selected: "delete-management"}, nil
}

func (d liveTeardown) observeAbsentManagement() (reconcile.Observation, error) {
	authority, err := readBounded(d.managementDeletePath(), 128, true)
	if d.goal == reconcile.Shutdown && err == nil && string(authority) == d.identity.ManagementUID {
		return reconcile.Observation{Done: true}, nil
	}

	return reconcile.Observation{}, errors.Join(errors.New("management disappeared before verified teardown"), err)
}

func (d liveTeardown) managementDeletePath() string {
	return filepath.Join(d.target.root, "shutdown-management")
}

func (d liveTeardown) ownedCluster(ctx context.Context) (*unstructured.Unstructured, error) {
	uid, err := d.target.managementUID(ctx)
	if err != nil || uid != d.identity.ManagementUID {
		return nil, errors.Join(errors.New("teardown management identity differs"), err)
	}

	output, err := d.target.kubectl(ctx, nil, "get", "clusters.cluster.x-k8s.io", "-A", "-o", "json")
	if err != nil {
		return nil, err
	}

	var list unstructured.UnstructuredList
	if err := json.Unmarshal(output, &list); err != nil {
		return nil, err
	}

	switch len(list.Items) {
	case 0:
		return nil, nil
	case 1:
		cluster := &list.Items[0]

		if d.ownsCluster(cluster) {
			return cluster, nil
		}
	}

	return nil, errors.New("teardown found a foreign or additional Cluster")
}

func (d liveTeardown) ownsCluster(cluster *unstructured.Unstructured) bool {
	return cluster.GetName() == d.name && cluster.GetNamespace() == d.namespace &&
		string(cluster.GetUID()) == d.identity.ClusterUID &&
		cluster.GetAnnotations()[ownerAnnotation] == d.target.owner.Installation
}

func (d liveTeardown) releaseWorkload(ctx context.Context) error {
	cluster, err := d.ownedCluster(ctx)
	if err != nil || cluster == nil {
		return err
	}

	if cluster.GetDeletionTimestamp() == nil {
		if err := d.deleteCluster(ctx, cluster.GetUID()); err != nil {
			return err
		}
	}

	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for {
		cluster, err := d.ownedCluster(ctx)
		if err != nil || cluster == nil {
			return err
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (d liveTeardown) deleteCluster(ctx context.Context, uid types.UID) error {
	if d.snapshotGuard != nil {
		if err := d.snapshotGuard(); err != nil {
			return err
		}
	}

	options := &metav1.DeleteOptions{
		APIVersion: "v1", Kind: "DeleteOptions",
		Preconditions: &metav1.Preconditions{UID: &uid},
	}

	body, err := json.Marshal(options)
	if err != nil {
		return err
	}

	resource := fmt.Sprintf("/apis/cluster.x-k8s.io/v1beta2/namespaces/%s/clusters/%s", d.namespace, d.name)
	_, err = d.target.kubectl(ctx, body, "delete", "--raw", resource, "-f", "-")

	return err
}

func (d liveTeardown) verifyInfrastructureReleased(ctx context.Context) error {
	output, err := d.target.kubectl(
		ctx,
		nil,
		"get",
		"hypervisormachines.infrastructure.cluster.x-k8s.io",
		"-A",
		"-o",
		"json",
	)
	if err != nil {
		return err
	}

	var list unstructured.UnstructuredList
	if err := json.Unmarshal(output, &list); err != nil {
		return err
	}

	if len(list.Items) != 0 {
		return errors.New("live CAPH infrastructure remains after workload deletion")
	}

	return nil
}

func (d liveTeardown) deleteManagement(ctx context.Context) error {
	remaining, err := d.ownedCluster(ctx)
	if err != nil {
		return err
	}

	if remaining != nil {
		return errors.New("management deletion requires an empty Cluster inventory")
	}

	if err := d.verifyInfrastructureReleased(ctx); err != nil {
		return err
	}

	path := d.managementDeletePath()

	authority, err := readBounded(path, 128, true)
	if errors.Is(err, os.ErrNotExist) {
		err = writeOnce(path, []byte(d.identity.ManagementUID))
	} else if err == nil && string(authority) != d.identity.ManagementUID {
		return errors.New("management deletion authority has another UID")
	}

	if err != nil {
		return err
	}

	_, err = d.target.run(ctx, d.target.kind, "delete", "cluster", "--name", d.target.name)

	return err
}
