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
	"os"
	"path/filepath"
	"strings"
	"time"

	agentv1 "github.com/moeryomenko/cluster-api-hypervisor/api/agent/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/moeryomenko/k8labs/internal/agent"
	"github.com/moeryomenko/k8labs/internal/kube"
	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/snapshot/create"
	"github.com/moeryomenko/k8labs/internal/snapshot/restore"
	"github.com/moeryomenko/k8labs/internal/snapshot/runprocess"
)

// RecoveryOptions identifies a fresh station and the workload data to verify.
type RecoveryOptions struct {
	CaptureOptions
	DiskStaging           string
	Sentinel, SentinelKey string
	SentinelSHA256        string
}

type liveRecovery struct {
	target  *target
	options RecoveryOptions
	plan    restore.CAPHPlan
	client  *agent.SnapshotClient
	work    string
}

type recoveryIntent struct {
	MetadataSHA256 string
	Fence          *agentv1.SnapshotFenceRequest
}

// Restore recovers an exact workload into an empty controlled station.
func Restore(ctx context.Context, options RecoveryOptions) (result error) {
	recovery, err := prepareRecovery(ctx, options)
	if err != nil {
		return err
	}

	defer recovery.target.lease.Release()

	clusterLease, err := acquireLifecycleClusterLease(ctx, options.Options, recovery.plan.Identity.WorkloadUID)
	if err != nil {
		return err
	}

	defer clusterLease.Release()

	recovery.client, err = recovery.target.snapshotClient(ctx)
	if err != nil {
		return err
	}

	defer func() { result = errors.Join(result, recovery.client.Close()) }()

	return recovery.run(ctx)
}

func prepareRecovery(ctx context.Context, options RecoveryOptions) (*liveRecovery, error) {
	if !validName(options.Cluster) || !validName(options.Sentinel) || options.SentinelKey == "" ||
		!validRecoveryDigest(options.SentinelSHA256) {
		return nil, errors.New("an exact cluster, workload ConfigMap, data key and SHA-256 are required")
	}

	for _, dir := range []string{options.Store, options.DiskRoot, options.DiskStaging} {
		if err := privateDir(dir); err != nil {
			return nil, err
		}
	}

	plan, err := restore.PlanCAPH(options.Store, options.Cluster, options.ID, options.DiskRoot)
	if err != nil {
		return nil, err
	}

	t, err := prepare(options.Options)
	if err != nil {
		return nil, err
	}

	recovery := &liveRecovery{
		target: t, plan: plan, options: options,
		work: filepath.Join(t.root, "recovery-"+options.ID),
	}

	if err := recovery.lock(ctx); err != nil {
		return nil, err
	}

	return recovery, nil
}

func (r *liveRecovery) lock(ctx context.Context) error {
	netns, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		return err
	}

	runtime := os.Getenv("XDG_RUNTIME_DIR")

	if err := privateDir(runtime); err != nil {
		return err
	}

	leases := filepath.Join(runtime, "k8labs-live")
	if err := ensurePrivate(leases); err != nil {
		return err
	}

	r.target.lease, err = ownership.AcquireLease(ctx, leases, []ownership.Scope{{Level: ownership.Host, Name: netns}})
	if err != nil {
		return err
	}

	if err := r.setupStation(); err != nil {
		r.target.lease.Release()
		return err
	}

	return nil
}

func (r *liveRecovery) setupStation() error {
	installation, err := readBounded(filepath.Join(r.target.root, "installation"), 128, true)
	if err != nil {
		return fmt.Errorf("provide the captured installation identity in the recovery inputs: %w", err)
	}

	raw, err := hex.DecodeString(string(installation))
	if err != nil || len(raw) != 16 {
		return errors.New("invalid captured installation identity")
	}

	r.target.owner.Installation = string(installation)

	if err := r.verifyArchivedCluster(); err != nil {
		return err
	}

	return ensurePrivate(r.work)
}

func (r *liveRecovery) verifyArchivedCluster() error {
	raw, err := readBounded(filepath.Join(r.plan.Directory, create.CAPIStateFile), 32<<20, true)
	if err != nil {
		return err
	}

	captured, err := archivedClusters(raw)
	if err != nil {
		return err
	}

	target := r.target
	for _, resource := range captured.Items {
		if resource.GetKind() != workloadClusterKind || string(resource.GetUID()) != r.plan.Identity.ClusterUID {
			continue
		}

		if resource.GetName() == target.workload && resource.GetNamespace() == target.namespace &&
			resource.GetAnnotations()[ownerAnnotation] == target.owner.Installation {
			return nil
		}
	}

	return errors.New("archive does not contain the configured recovery station's owned Cluster")
}

func archivedClusters(raw []byte) (unstructured.UnstructuredList, error) {
	return archivedCAPIList(raw, "clusters")
}

func archivedInfrastructureMachines(raw []byte) (unstructured.UnstructuredList, error) {
	return archivedCAPIList(raw, "machines")
}

func archivedCAPIList(raw []byte, key string) (unstructured.UnstructuredList, error) {
	var envelope map[string]string
	if err := yaml.Unmarshal(raw, &envelope); err != nil {
		return unstructured.UnstructuredList{}, err
	}

	var captured unstructured.UnstructuredList

	err := yaml.Unmarshal([]byte(envelope[key]), &captured)

	return captured, err
}

func (r *liveRecovery) run(ctx context.Context) error {
	if err := r.client.CanAdopt(ctx); err != nil {
		return err
	}

	intent, err := r.intent(ctx)
	if err != nil {
		return err
	}

	if err := r.restoreUnderFence(ctx, intent.Fence); err != nil {
		return err
	}

	return r.waitWorkload(ctx, intent.Fence.GetToken())
}

func (r *liveRecovery) intent(ctx context.Context) (recoveryIntent, error) {
	digest, err := create.FileSHA256(filepath.Join(r.plan.Directory, create.MetadataFile))
	if err != nil {
		return recoveryIntent{}, err
	}

	path := filepath.Join(r.work, "intent.json")

	data, err := readBounded(path, 8<<10, true)
	if errors.Is(err, os.ErrNotExist) {
		return r.begin(ctx, path, digest)
	}

	if err != nil {
		return recoveryIntent{}, err
	}

	var saved recoveryIntent

	if err := json.Unmarshal(data, &saved); err != nil {
		return saved, err
	}

	if saved.MetadataSHA256 != digest || saved.Fence.GetInstallationId() != caphInstallation ||
		saved.Fence.GetNodeId() != caphOwnerNode {
		return saved, errors.New("recovery inputs differ from durable intent")
	}

	return saved, nil
}

func (r *liveRecovery) begin(ctx context.Context, path, digest string) (recoveryIntent, error) {
	status, err := r.client.Status(ctx)
	if err != nil {
		return recoveryIntent{}, err
	}

	if status.GetGeneration() != 0 {
		return recoveryIntent{}, errors.New("recovery requires a fresh HostAgent inventory")
	}

	files, err := os.ReadDir(r.options.DiskRoot)
	if err != nil {
		return recoveryIntent{}, err
	}

	if len(files) != 0 {
		return recoveryIntent{}, errors.New("recovery requires an empty HostAgent artifact mount")
	}

	exists, err := r.target.kindExists(ctx)
	if exists || err != nil {
		return recoveryIntent{}, errors.Join(errors.New("recovery requires a fresh Kind management plane"), err)
	}

	var token [32]byte

	if _, err := rand.Read(token[:]); err != nil {
		return recoveryIntent{}, err
	}

	intent := recoveryIntent{MetadataSHA256: digest, Fence: &agentv1.SnapshotFenceRequest{
		ProtocolMajor: agent.HostAgentProtocol, InstallationId: caphInstallation, NodeId: caphOwnerNode,
		Generation: 1, Token: hex.EncodeToString(token[:]),
	}}

	data, err := json.Marshal(intent)
	if err != nil {
		return intent, err
	}

	return intent, writeOnce(path, data)
}

func (r *liveRecovery) restoreUnderFence(ctx context.Context, fence *agentv1.SnapshotFenceRequest) error {
	uid, err := r.target.managementUID(ctx)
	if err == nil && uid == r.plan.Identity.ManagementUID {
		if _, err := readBounded(filepath.Join(r.target.root, "workload.uid"), 256, true); err == nil {
			return r.client.Release(ctx, fence)
		}

		return r.restoreNetwork(ctx, fence)
	}

	if err := r.client.Acquire(ctx, fence); err != nil {
		return err
	}

	if err := r.restoreDisks(ctx, fence); err != nil {
		return err
	}

	if err := r.restoreManagement(ctx); err != nil {
		return err
	}

	return r.restoreNetwork(ctx, fence)
}

func (r *liveRecovery) restoreDisks(ctx context.Context, fence *agentv1.SnapshotFenceRequest) error {
	runner := runprocess.Runner{Env: r.target.env}
	if err := r.plan.InstallDisks(ctx, r.options.DiskStaging, runner); err != nil {
		return err
	}

	disks := make([]*agentv1.SnapshotDiskImport, 0, len(r.plan.Disks))

	for _, disk := range r.plan.Disks {
		disks = append(
			disks,
			&agentv1.SnapshotDiskImport{OwnerUid: disk.OwnerUID, Path: disk.Path, Sha256: disk.Digest, Root: disk.Root},
		)
	}

	return r.client.Adopt(ctx, fence, disks)
}

func (r *liveRecovery) restoreManagement(ctx context.Context) error {
	t := r.target
	if err := r.recoveryKind(ctx); err != nil {
		return err
	}

	kubectl, err := resolve(r.options.Config.Global.Tools.Kubectl)
	if err != nil {
		return err
	}

	runner := runprocess.Runner{Env: append(append([]string(nil), t.env...), "KUBECONFIG="+t.kubeconfig)}
	tools := create.NewSnapshotTools(t.podman, kubectl, t.kind, t.contextName)

	node, err := tools.DiscoverNode(ctx, runner)
	if err != nil {
		return err
	}

	_, err = restore.RestoreSnapshot(ctx, r.options.ID, r.plan.Directory, restore.RestoreOptions{
		Path: restore.RestorePathKindRecreate, WorkingDirectory: r.work,
	}, runner, tools.WithNode(node))
	if err != nil {
		return err
	}

	return r.verifyManagement(ctx)
}

func (r *liveRecovery) recoveryKind(ctx context.Context) error {
	path := filepath.Join(r.work, "kind-container")

	saved, err := readBounded(path, 64, true)
	if errors.Is(err, os.ErrNotExist) {
		if err := r.target.createKind(ctx); err != nil {
			return err
		}

		id, err := r.kindContainerID(ctx)
		if err != nil {
			return err
		}

		return writeOnce(path, []byte(id))
	}

	if err != nil {
		return err
	}

	id, err := r.kindContainerID(ctx)
	if err != nil {
		return err
	}

	if id != string(saved) {
		return errors.New("recovery Kind container differs from the recorded container")
	}

	return nil
}

func (r *liveRecovery) kindContainerID(ctx context.Context) (string, error) {
	t := r.target
	tools := create.NewSnapshotTools(t.podman, "", t.kind, t.contextName)

	node, err := tools.DiscoverNode(ctx, runprocess.Runner{Env: t.env})
	if err != nil {
		return "", err
	}

	raw, err := t.run(ctx, t.podman, "container", "inspect", "--format", "{{.Id}}", node)
	if err != nil {
		return "", err
	}

	id := strings.TrimSpace(string(raw))
	if !validRecoveryDigest(id) {
		return "", errors.New("invalid Kind container id")
	}

	return id, nil
}

func (r *liveRecovery) verifyManagement(ctx context.Context) error {
	t := r.target

	fresh, err := clientcmd.LoadFromFile(t.kubeconfig)
	if err != nil {
		return err
	}

	recovered, err := clientcmd.LoadFromFile(filepath.Join(r.work, restore.KindKubeconfigFile))
	if err != nil {
		return err
	}

	binding := recovered.Contexts[recovered.CurrentContext]
	if binding == nil || recovered.Clusters[binding.Cluster] == nil {
		return errors.New("invalid recovered management kubeconfig")
	}

	freshBinding := fresh.Contexts[t.contextName]
	if freshBinding == nil || fresh.Clusters[freshBinding.Cluster] == nil {
		return errors.New("invalid freshly created Kind kubeconfig")
	}

	recovered.Clusters[binding.Cluster].Server = fresh.Clusters[freshBinding.Cluster].Server
	recovered.Contexts[t.contextName] = binding
	recovered.CurrentContext = t.contextName

	if err := clientcmd.WriteToFile(*recovered, t.kubeconfig); err != nil {
		return err
	}

	uid, err := t.apiUID(ctx)
	if err != nil {
		return err
	}

	if uid != r.plan.Identity.ManagementUID {
		return errors.New("unexpected management identity after restore")
	}

	return writeOnce(filepath.Join(t.root, "management.uid"), []byte(uid))
}

func (r *liveRecovery) waitWorkload(ctx context.Context, token string) error {
	publications, err := r.savedPortRecovery(ctx)
	if err != nil {
		return err
	}

	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	endpointsReady := false
	for {
		if !endpointsReady {
			endpointsReady, err = r.bindRecoveredPorts(ctx, publications, token)
			if err != nil {
				return fmt.Errorf("restore workload endpoint publications: %w", err)
			}
		}

		if endpointsReady {
			ready, observeErr := r.target.observeWorkload(ctx)
			if ready == kube.StageReady && observeErr == nil {
				return r.verifyWorkload(ctx)
			}

			err = observeErr
		}

		select {
		case <-ctx.Done():
			return errors.Join(errors.New("recovered workload did not reach Ready"), ctx.Err(), err)
		case <-ticker.C:
		}
	}
}

func (r *liveRecovery) verifyWorkload(ctx context.Context) error {
	t := r.target

	workload, err := t.currentWorkload(ctx)
	if err != nil {
		return err
	}

	if workload == nil || string(workload.GetUID()) != r.plan.Identity.ClusterUID {
		return errors.New("recovered CAPI Cluster identity differs from snapshot")
	}

	data, err := t.workloadKubeconfig(ctx)
	if err != nil {
		return err
	}

	defer clear(data)

	conf, err := workloadClient(data, workload)
	if err != nil {
		return err
	}

	if err := r.verifyWorkloadAPI(ctx, conf); err != nil {
		return err
	}

	return verifySentinel(ctx, conf, t.namespace, r.options)
}

func (r *liveRecovery) verifyWorkloadAPI(ctx context.Context, conf client.Client) error {
	workload, err := r.target.bindWorkload(ctx, conf)
	if err != nil {
		return err
	}

	if string(workload.Identity.SystemNamespaceUID) != r.plan.Identity.WorkloadUID {
		return errors.New("recovered workload API identity differs from snapshot")
	}

	return nil
}

func verifySentinel(ctx context.Context, conf client.Client, namespace string, options RecoveryOptions) error {
	var sentinel corev1.ConfigMap
	if err := conf.Get(ctx, client.ObjectKey{Namespace: namespace, Name: options.Sentinel}, &sentinel); err != nil {
		return fmt.Errorf("recover workload sentinel: %w", err)
	}

	value, ok := sentinel.Data[options.SentinelKey]
	if !ok || fmt.Sprintf("%x", sha256.Sum256([]byte(value))) != options.SentinelSHA256 {
		return errors.New("recovered workload sentinel is missing or differs")
	}

	return nil
}

func validRecoveryDigest(value string) bool {
	raw, err := hex.DecodeString(value)
	return err == nil && len(raw) == sha256.Size && hex.EncodeToString(raw) == value
}
