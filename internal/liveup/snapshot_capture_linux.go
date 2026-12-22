//go:build linux

package liveup

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	agentv1 "github.com/moeryomenko/cluster-api-hypervisor/api/agent/v1"

	"github.com/moeryomenko/k8labs/internal/agent"
	"github.com/moeryomenko/k8labs/internal/config"
	"github.com/moeryomenko/k8labs/internal/kube"
	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/snapshot"
	"github.com/moeryomenko/k8labs/internal/snapshot/create"
	"github.com/moeryomenko/k8labs/internal/snapshot/runprocess"
)

const (
	caphInstallation = "agent"
	caphOwnerNode    = "k8labs-mgmt-control-plane"
)

// CaptureOptions identifies the private live lab and disk mounts used by CAPH.
type CaptureOptions struct {
	Options
	Store, DiskRoot, ID string
}

type captureIntent struct {
	Identity ownership.Identity
	Recovery snapshot.RecoveryIdentity
	Store    string
	DiskRoot string
	Fence    *agentv1.SnapshotFenceRequest
}

type liveCapture struct {
	target       *target
	options      CaptureOptions
	owner        ownership.Identity
	leaseDir     string
	clusterLease *ownership.Lease
	client       *agent.SnapshotClient
	pending      captureIntent
	authority    []byte
}

// Capture publishes a cold snapshot and resumes the same fenced VM set.
func Capture(ctx context.Context, options CaptureOptions) (published string, result error) {
	if !create.IsSnapshotID(options.ID) || !validName(options.Cluster) {
		return "", errors.New("explicit snapshot id required")
	}

	if err := privateDir(options.Store); err != nil {
		return "", err
	}

	if err := privateDir(options.DiskRoot); err != nil {
		return "", err
	}

	target, err := prepare(options.Options)
	if err != nil {
		return "", err
	}

	capture := liveCapture{target: target, options: options}
	if err := capture.acquire(ctx); err != nil {
		return "", err
	}

	defer target.lease.Release()
	defer capture.clusterLease.Release()

	client, err := target.snapshotClient(ctx)
	if err != nil {
		return "", err
	}

	capture.client = client

	defer func() { result = errors.Join(result, client.Close()) }()

	return capture.run(ctx)
}

func (c *liveCapture) run(ctx context.Context) (published string, result error) {
	if err := c.client.CanResume(ctx); err != nil {
		return "", err
	}

	if err := c.loadIntent(ctx); err != nil {
		return "", err
	}

	layout := create.NewSnapshotLayout(c.options.Store, c.options.Cluster)
	destination := layout.SnapshotDir(c.options.ID)
	complete := filepath.Join(c.target.root, "capture-"+c.options.ID+"-complete")

	done, err := readBounded(complete, 64, true)
	if err == nil {
		return c.finish(ctx, layout, done)
	}

	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	defer func() {
		if result != nil {
			// A crash or error after rename may leave current unpublished.
			// Keep the fence in that case so the exact operation can finish.
			if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
				return
			}
		}

		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
		defer cancel()

		result = errors.Join(result, c.resume(cleanup))
	}()

	if err := c.client.Acquire(ctx, c.pending.Fence); err != nil {
		return "", fmt.Errorf("acquire capture fence: %w", err)
	}

	published, err = c.publish(ctx)
	if err != nil {
		return "", err
	}

	digest, err := create.FileSHA256(filepath.Join(published, create.MetadataFile))
	if err != nil {
		return "", err
	}

	return published, writeOnce(complete, []byte(digest))
}

func (c *liveCapture) finish(ctx context.Context, layout create.SnapshotLayout, digest []byte) (string, error) {
	destination := layout.SnapshotDir(c.options.ID)

	actual, err := create.FileSHA256(filepath.Join(destination, create.MetadataFile))
	if err != nil {
		return "", err
	}

	if actual != string(digest) {
		return "", errors.New("published snapshot metadata differs from completed capture")
	}

	if err := snapshot.VerifySnapshot(layout.Root, layout.Cluster, c.options.ID); err != nil {
		return "", err
	}

	if err := c.resume(ctx); err != nil {
		return destination, err
	}

	return destination, nil
}

func (c *liveCapture) acquire(ctx context.Context) error {
	t := c.target

	netns, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		return err
	}

	runtime := os.Getenv("XDG_RUNTIME_DIR")

	if err := privateDir(runtime); err != nil {
		return err
	}

	hostLeases := filepath.Join(runtime, "k8labs-live")
	if err := ensurePrivate(hostLeases); err != nil {
		return err
	}

	c.leaseDir = filepath.Join(c.options.Store, ".leases")
	if err := ensurePrivate(c.leaseDir); err != nil {
		return err
	}

	t.lease, err = ownership.AcquireLease(ctx, hostLeases, []ownership.Scope{{Level: ownership.Host, Name: netns}})
	if err != nil {
		return err
	}

	err = c.bindIdentity(ctx, netns)
	if err != nil {
		t.lease.Release()
		return err
	}

	c.clusterLease, err = c.acquireClusterLease(ctx)
	if err != nil {
		t.lease.Release()
	}

	return err
}

func (c *liveCapture) acquireClusterLease(ctx context.Context) (*ownership.Lease, error) {
	raw, err := readBounded(filepath.Join(c.target.root, "workload.uid"), 256, true)
	if err != nil {
		return nil, err
	}

	cluster, system, ok := strings.Cut(strings.TrimSuffix(string(raw), "\n"), "\n")
	if !ok || cluster != c.owner.ClusterUID || system == "" || strings.Contains(system, "\n") {
		return nil, errors.New("invalid workload identity for lifecycle lock")
	}

	return acquireLifecycleClusterLease(ctx, c.options.Options, system)
}

func acquireLifecycleClusterLease(ctx context.Context, options Options, uid string) (*ownership.Lease, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}

	dir := config.ExpandPath(options.Config.Global.LockDir, filepath.Dir(options.ConfigPath), home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}

	if err := privateDir(dir); err != nil {
		return nil, err
	}

	wait, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	lease, err := ownership.AcquireLease(wait, dir, []ownership.Scope{{Level: ownership.Cluster, Name: uid}})
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return nil, errors.New("workload lifecycle lease is busy")
	}

	return lease, err
}

func (c *liveCapture) bindIdentity(ctx context.Context, netns string) error {
	t := c.target

	installation, err := readBounded(filepath.Join(t.root, "installation"), 128, true)
	if err != nil {
		return err
	}

	id, err := hex.DecodeString(string(installation))
	if err != nil || len(id) != 16 {
		return errors.New("invalid live installation identity")
	}

	t.owner.Installation = string(installation)

	management, err := t.managementUID(ctx)
	if err != nil {
		return err
	}

	workload, err := t.currentWorkload(ctx)
	if err != nil {
		return err
	}

	if workload == nil {
		return errors.New("owned workload is missing")
	}

	c.owner = ownership.Identity{
		Installation: string(installation), Network: netns, ClusterUID: string(workload.GetUID()),
		OwnerUID: management, Generation: 1,
	}

	return nil
}

func (t *target) snapshotClient(ctx context.Context) (*agent.SnapshotClient, error) {
	material, err := t.agentMaterial(ctx)
	if err != nil {
		return nil, err
	}

	defer clear(material.ManagerKey)

	tlsConfig, err := agent.ClientTLS(material.CA, material.ManagerCert, material.ManagerKey, material.ServerName)
	if err != nil {
		return nil, err
	}

	return agent.NewSnapshotClient(net.JoinHostPort(material.Address, "9444"), tlsConfig)
}

func (c *liveCapture) loadIntent(ctx context.Context) error {
	return c.loadIntentAt(ctx, filepath.Join(c.target.root, "capture-"+c.options.ID+".json"))
}

func (c *liveCapture) loadIntentAt(ctx context.Context, path string) error {
	b, err := readBounded(path, 8<<10, true)
	if errors.Is(err, os.ErrNotExist) {
		return c.beginIntent(ctx, path)
	}

	if err != nil {
		return err
	}

	if err := json.Unmarshal(b, &c.pending); err != nil {
		return err
	}

	if err := c.owner.Match(c.pending.Identity); err != nil {
		return err
	}

	if !c.matchesIntent() {
		return errors.New("capture parameters differ from durable intent")
	}

	c.authority = b

	return nil
}

func (c *liveCapture) matchesIntent() bool {
	return c.pending.Store == c.options.Store && c.pending.DiskRoot == c.options.DiskRoot &&
		c.pending.Fence.GetNodeId() == caphOwnerNode && c.pending.Fence.GetInstallationId() == caphInstallation &&
		c.pending.Recovery.Valid() && c.pending.Recovery.ManagementUID == c.owner.OwnerUID &&
		c.pending.Recovery.ClusterUID == c.owner.ClusterUID
}

func (c *liveCapture) beginIntent(ctx context.Context, path string) error {
	status, err := c.client.Status(ctx)
	if err != nil {
		return err
	}

	switch status.GetPhase() {
	case agentv1.SnapshotFencePhase_SNAPSHOT_FENCE_PHASE_UNSPECIFIED,
		agentv1.SnapshotFencePhase_SNAPSHOT_FENCE_PHASE_RELEASED:
	default:
		return errors.New("HostAgent has an unresolved snapshot fence")
	}

	recovery, err := c.recoveryIdentity(ctx)
	if err != nil {
		return err
	}

	var raw [32]byte

	if _, err := rand.Read(raw[:]); err != nil {
		return err
	}

	c.pending = captureIntent{
		Identity: c.owner, Recovery: recovery, Store: c.options.Store, DiskRoot: c.options.DiskRoot,
		Fence: &agentv1.SnapshotFenceRequest{
			ProtocolMajor: agent.HostAgentProtocol, InstallationId: caphInstallation, NodeId: caphOwnerNode,
			Generation: status.GetGeneration() + 1, Token: hex.EncodeToString(raw[:]),
		},
	}

	c.authority, err = json.Marshal(c.pending)
	if err != nil {
		return err
	}

	return writeOnce(path, c.authority)
}

func (c *liveCapture) recoveryIdentity(ctx context.Context) (snapshot.RecoveryIdentity, error) {
	ready, err := c.target.observeWorkload(ctx)
	if err != nil {
		return snapshot.RecoveryIdentity{}, err
	}

	if ready != kube.StageReady {
		return snapshot.RecoveryIdentity{}, errors.New("workload and all its nodes must be ready before capture")
	}

	document, err := readBounded(filepath.Join(c.target.root, "workload.uid"), 256, true)
	if err != nil {
		return snapshot.RecoveryIdentity{}, err
	}

	cluster, system, ok := strings.Cut(strings.TrimSuffix(string(document), "\n"), "\n")
	identity := snapshot.RecoveryIdentity{ManagementUID: c.owner.OwnerUID, ClusterUID: cluster, WorkloadUID: system}

	if !ok || cluster != c.owner.ClusterUID || strings.Contains(system, "\n") || !identity.Valid() {
		return snapshot.RecoveryIdentity{}, errors.New("workload recovery identity does not match the owned cluster")
	}

	return identity, nil
}

func (c *liveCapture) resume(ctx context.Context) error {
	status, err := c.client.Status(ctx)
	if err != nil {
		return fmt.Errorf("observe capture fence before resume: %w", err)
	}

	if status.GetGeneration() != c.pending.Fence.GetGeneration() {
		return nil
	}

	if err := c.client.Resume(ctx, c.pending.Fence); err != nil {
		return fmt.Errorf("resume captured VMs using the existing capture id: %w", err)
	}

	return nil
}

func (c *liveCapture) observeOwner(ctx context.Context) (ownership.Identity, error) {
	t := c.target
	if err := t.check(ctx); err != nil {
		return ownership.Identity{}, err
	}

	uid, err := t.managementUID(ctx)
	if err != nil {
		return ownership.Identity{}, err
	}

	workload, err := t.currentWorkload(ctx)
	if err != nil {
		return ownership.Identity{}, err
	}

	if workload == nil || uid != c.owner.OwnerUID || string(workload.GetUID()) != c.owner.ClusterUID {
		return ownership.Identity{}, errors.New("capture management or workload identity changed")
	}

	return c.owner, nil
}

func (c *liveCapture) inventory(ctx context.Context) ([]create.VMDisk, error) {
	if _, err := c.observeOwner(ctx); err != nil {
		return nil, err
	}

	owners, err := c.target.captureOwners(ctx)
	if err != nil {
		return nil, err
	}

	inventory, err := c.client.Inventory(ctx, c.pending.Fence)
	if err != nil {
		return nil, err
	}

	return fencedDisks(owners, c.options.DiskRoot, inventory)
}

func (c *liveCapture) publish(ctx context.Context) (string, error) {
	disks, err := c.inventory(ctx)
	if err != nil {
		return "", err
	}

	layout := create.NewSnapshotLayout(c.options.Store, c.options.Cluster)
	for _, directory := range []string{layout.ClusterDir(), layout.SnapshotsDir(), layout.StagingDir(), layout.OverlayDir()} {
		if err := ensurePrivate(directory); err != nil {
			return "", err
		}
	}

	publisher := c.publisher()
	if output, err := c.resumePublication(ctx, layout, publisher); output != "" || err != nil {
		return output, err
	}

	kindConfig, err := c.target.kindSettings()
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(kindConfig) }()

	kubectl, err := resolve(c.options.Config.Global.Tools.Kubectl)
	if err != nil {
		return "", err
	}

	runner := runprocess.Runner{Env: append(append([]string(nil), c.target.env...), "KUBECONFIG="+c.target.kubeconfig)}
	tools := create.NewSnapshotTools(c.target.podman, kubectl, c.target.kind, c.target.contextName)

	if _, err := tools.DiscoverNode(ctx, runner); err != nil {
		return "", err
	}

	input := create.NewSnapshotRequest(c.options.Cluster, c.target.name, kindConfig, c.options.DiskRoot)
	input.SnapshotID = c.options.ID

	resolved, err := input.Resolve()
	if err != nil {
		return "", err
	}

	return create.Build(ctx, create.BuildRequest{
		Layout: layout, Staging: create.NewStagingArea(layout, c.options.ID), Inputs: resolved,
		Tools: tools, Runner: runner, Publisher: publisher, Disks: disks,
		Recovery: &c.pending.Recovery,
	})
}

func (c *liveCapture) publisher() create.FencedPublisher {
	prefix := filepath.Join(c.target.root, "capture-"+c.options.ID)

	return create.FencedPublisher{
		LeaseDir: c.leaseDir, PublishJournalPath: prefix + "-publish.json", CurrentJournalPath: prefix + "-current.json",
		PlanSHA256: fmt.Sprintf("%x", sha256.Sum256(c.authority)), PublishOperationKey: "publish/" + c.options.ID,
		CurrentOperationKey: "current/" + c.options.ID, Owner: c.owner, ObserveOwner: c.observeOwner,
		Fence: func(ctx context.Context) error {
			_, err := c.client.Inventory(ctx, c.pending.Fence)
			return err
		},
		VerifyInventory: c.verifyInventory,
	}
}

func (c *liveCapture) verifyInventory(ctx context.Context, metadata snapshot.Metadata) error {
	if metadata.Recovery == nil || *metadata.Recovery != c.pending.Recovery {
		return errors.New("snapshot recovery identity differs from capture intent")
	}

	disks, err := c.inventory(ctx)
	if err != nil {
		return err
	}

	var recorded []create.DiskCopy

	if err := json.Unmarshal(metadata.VMDisks, &recorded); err != nil {
		return err
	}

	if len(disks) != len(recorded) {
		return errors.New("capture does not cover the complete fenced inventory")
	}

	for i, disk := range disks {
		record := recorded[i]
		if record.Machine != disk.Machine || record.Source != disk.Source || record.Root != disk.Root {
			return errors.New("captured disk identity differs from fenced inventory")
		}
	}

	return nil
}

func (c *liveCapture) resumePublication(
	ctx context.Context,
	layout create.SnapshotLayout,
	publisher create.FencedPublisher,
) (string, error) {
	destination := layout.SnapshotDir(c.options.ID)

	st, err := os.Lstat(destination)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}

	if err != nil {
		return "", err
	}

	if !st.IsDir() {
		return "", errors.New("published snapshot path is not a real directory")
	}

	digest, err := create.FileSHA256(filepath.Join(destination, create.MetadataFile))
	if err != nil {
		return "", err
	}

	if err := publisher.Publish(ctx, create.PublishRequest{
		Store: layout.Root, Cluster: layout.Cluster, ID: c.options.ID,
		StagingDir: layout.StagingSnapshotDir(c.options.ID), MetadataSHA256: digest,
	}); err != nil {
		return "", err
	}

	return destination, nil
}
