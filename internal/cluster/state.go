// Package cluster provides pure cluster-lifecycle decisions and diagnosis.
//
// Detection, restore, and down decisions are pure functions over observable
// facts and operator options. Nothing in this package executes a command,
// reads a host path, or changes a cluster.
package cluster

import (
	"errors"
	"fmt"
	"strings"

	"github.com/moeryomenko/k8labs/internal/config"
)

// NodePollInterval is the legacy delay in seconds between readiness polls.
const NodePollInterval = 5

// ExpectedNodes counts the workload nodes a configured cluster requests.
//
// The control plane is one machine: clusters.<name>.control_plane is a machine
// shape, not a replica count. Every worker deployment adds its replicas.
func ExpectedNodes(cluster config.Cluster) int {
	total := 1
	for _, worker := range cluster.Workers {
		total += int(worker.Replicas)
	}

	return total
}

// Facts are the observable facts cluster up needs.
type Facts struct {
	// KindPresent reports whether the Kind management node container exists.
	KindPresent bool
	// APIReachable reports whether the management apiserver answers the host.
	APIReachable bool
	// CAPIReady reports whether the Cluster API CRDs are Established and the
	// provider manager Deployment completed its rollout.
	CAPIReady bool
	// WorkloadApplied reports whether the workload Cluster object exists.
	WorkloadApplied bool
	// NodesReady is the number of workload nodes reporting Ready.
	NodesReady int
	// NodesExpected is the number of workload nodes the cluster requests.
	NodesExpected int
}

// Bootstrapped reports whether the management plane is bootstrapped.
func (f Facts) Bootstrapped() bool {
	return f.APIReachable && f.CAPIReady
}

// ClusterProbe reports the facts Facts holds.
//
// Detection calls each method at most once and stops at the first fact that
// makes later ones meaningless. A probe returns an error only when a tool
// could not run at all; an absent cluster or unreachable purpose is false.
type ClusterProbe interface {
	KindPresent() (bool, error)
	APIReachable() (bool, error)
	CAPIReady() (bool, error)
	WorkloadApplied() (bool, error)
	ReadyNodes() (ready int, expected int, err error)
}

// Detect asks probe for each fact in dependency order.
//
// An absent Kind cluster has no API to ask, an unreachable API has no CRDs to
// wait for, an unbootstrapped management plane has no workload to inspect, and
// a workload that was never applied has no nodes to count. Stops at each of
// those boundaries preserve the historical short-circuit order.
func Detect(probe ClusterProbe) (Facts, error) {
	if probe == nil {
		return Facts{}, errors.New("cluster probe is nil")
	}

	var facts Facts

	done, err := detectKind(probe, &facts)
	if err != nil {
		return Facts{}, err
	}

	if done {
		return facts, nil
	}

	done, err = detectManagement(probe, &facts)
	if err != nil {
		return Facts{}, err
	}

	if done {
		return facts, nil
	}

	done, err = detectWorkload(probe, &facts)
	if err != nil {
		return Facts{}, err
	}

	if done {
		return facts, nil
	}

	if err := detectNodes(probe, &facts); err != nil {
		return Facts{}, err
	}

	return facts, nil
}

func detectKind(probe ClusterProbe, facts *Facts) (bool, error) {
	present, err := probe.KindPresent()
	if err != nil {
		return false, err
	}

	facts.KindPresent = present

	return !present, nil
}

func detectManagement(probe ClusterProbe, facts *Facts) (bool, error) {
	reachable, err := probe.APIReachable()
	if err != nil {
		return false, err
	}

	facts.APIReachable = reachable
	if !reachable {
		return true, nil
	}

	ready, err := probe.CAPIReady()
	if err != nil {
		return false, err
	}

	facts.CAPIReady = ready

	return !facts.Bootstrapped(), nil
}

func detectWorkload(probe ClusterProbe, facts *Facts) (bool, error) {
	applied, err := probe.WorkloadApplied()
	if err != nil {
		return false, err
	}

	facts.WorkloadApplied = applied

	return !applied, nil
}

func detectNodes(probe ClusterProbe, facts *Facts) error {
	ready, expected, err := probe.ReadyNodes()
	if err != nil {
		return err
	}

	facts.NodesReady = ready
	facts.NodesExpected = expected

	return nil
}

// ClusterState is what an operator can observe about the cluster.
type ClusterState string

const (
	// ClusterStateAbsent means the Kind cluster does not exist.
	ClusterStateAbsent ClusterState = "absent"
	// ClusterStateKindUp means Kind exists but the management plane is not
	// bootstrapped or the workload Cluster is not applied.
	ClusterStateKindUp ClusterState = "kind-up"
	// ClusterStateWorkloadUp means the management plane is bootstrapped and the
	// workload Cluster is applied, but not every expected node is Ready.
	ClusterStateWorkloadUp ClusterState = "workload-up"
	// ClusterStateComplete means every expected workload node is Ready.
	ClusterStateComplete ClusterState = "complete"
)

// Display returns the short name used in reports.
func (s ClusterState) Display() string {
	return string(s)
}

// NodesReady reports whether every expected workload node is Ready.
func (s ClusterState) NodesReady() bool {
	return s == ClusterStateComplete
}

// ClassifyClusterState classifies facts into the observable lifecycle state.
//
// Complete needs a positive expected node count: a workload manifest that names
// no node cannot be complete merely because no node is unready.
func ClassifyClusterState(facts Facts) ClusterState {
	if !facts.KindPresent {
		return ClusterStateAbsent
	}

	if !facts.Bootstrapped() || !facts.WorkloadApplied {
		return ClusterStateKindUp
	}

	if facts.NodesExpected > 0 && facts.NodesReady >= facts.NodesExpected {
		return ClusterStateComplete
	}

	return ClusterStateWorkloadUp
}

// SnapshotStatus classifies the newest restorable snapshot.
type SnapshotStatus string

const (
	// SnapshotNone means no snapshot is published for the cluster.
	SnapshotNone SnapshotStatus = "none"
	// SnapshotUnusable means the snapshot cannot be restored into a recreated
	// Kind cluster.
	SnapshotUnusable SnapshotStatus = "unusable"
	// SnapshotRestorable means the snapshot verifies and carries the Kind PKI
	// archive.
	SnapshotRestorable SnapshotStatus = "restorable"
)

// SnapshotAvailability is what is known about the newest restorable snapshot.
type SnapshotAvailability struct {
	// Status classifies the snapshot.
	Status SnapshotStatus
	// ID is the snapshot id when one is published.
	ID string
	// Reason explains why cluster up must restore or refuse the snapshot.
	Reason string
}

// Restorable reports whether the restore path may choose this snapshot.
func (s SnapshotAvailability) Restorable() bool {
	return s.Status == SnapshotRestorable
}

const (
	kindPKIFile      = "kind-pki.tar"
	kindPKIVerifyErr = "snapshot %s fails verification: %s"
	kindPKIMissing   = "snapshot %s does not carry " + kindPKIFile +
		", so a recreated Kind cluster cannot serve it (%s); recreate the cluster fresh"
	kindPKIPresent = "snapshot %s verifies and carries the Kind PKI archive, so a recreated cluster serves its keyspace"
)

// KindRecreateLimitation explains why a snapshot without the Kind PKI archive
// cannot serve a recreated Kind cluster.
const KindRecreateLimitation = "this snapshot does not carry kind-pki.tar, so a recreated Kind cluster " +
	"cannot be made to serve it: the recreated node mints a new kubernetes PKI, and " +
	"the CNI and controllers reject the restored API server's certificates (`x509: " +
	"certificate signed by unknown authority`). The etcd keyspace itself restores " +
	"(see docs/etcd-restore-procedure.md). Recreate the cluster fresh with " +
	"`k8labs cluster up` and rebuild the index from capi-state.yaml, or take a new " +
	"snapshot with this build, which records the PKI archive."

// ClassifySnapshot classifies one snapshot listing for SnapshotAvailability.
//
// A snapshot is unusable when it does not verify or when it lacks the Kind PKI
// archive. Verification problems take precedence over the missing archive.
func ClassifySnapshot(id string, problems []string, carriesPKI bool) SnapshotAvailability {
	if len(problems) > 0 {
		return SnapshotAvailability{
			Status: SnapshotUnusable,
			ID:     id,
			Reason: fmt.Sprintf(kindPKIVerifyErr, id, strings.Join(problems, "; ")),
		}
	}

	if !carriesPKI {
		return SnapshotAvailability{
			Status: SnapshotUnusable,
			ID:     id,
			Reason: fmt.Sprintf(kindPKIMissing, id, KindRecreateLimitation),
		}
	}

	return SnapshotAvailability{
		Status: SnapshotRestorable,
		ID:     id,
		Reason: fmt.Sprintf(kindPKIPresent, id),
	}
}

// RestoreRequestKind distinguishes the operator's restore requests.
type RestoreRequestKind string

const (
	// RestoreRequestFresh never restores.
	RestoreRequestFresh RestoreRequestKind = "fresh"
	// RestoreRequestNamed restores a specific snapshot.
	RestoreRequestNamed RestoreRequestKind = "named"
	// RestoreRequestPrompt restores the classified snapshot when the prompt
	// allows it.
	RestoreRequestPrompt RestoreRequestKind = "prompt"
)

// RestorePrompt is the decision the restore prompt produced.
type RestorePrompt uint8

const (
	// RestorePromptAsk means the operator was not asked interactively, which
	// treats a restorable snapshot as the default choice.
	RestorePromptAsk RestorePrompt = iota
	// RestorePromptAssumeNo means the operator declined a restore or asked for
	// a fresh cluster.
	RestorePromptAssumeNo
	// RestorePromptAssumeYes means the operator accepted a restore.
	RestorePromptAssumeYes
)

// AssumeRestorePrompt maps a yes/no answer to a RestorePrompt.
func AssumeRestorePrompt(answer bool) RestorePrompt {
	if answer {
		return RestorePromptAssumeYes
	}

	return RestorePromptAssumeNo
}

// RestoreRequest is the restore request derived from flags and the prompt.
type RestoreRequest struct {
	// Kind selects fresh, named, or prompt-driven restore.
	Kind RestoreRequestKind
	// Snapshot is the requested snapshot id for RestoreRequestNamed.
	Snapshot string
	// Prompt is the prompt decision for RestoreRequestPrompt.
	Prompt RestorePrompt
}

// UpOptions are the operators and inputs cluster up takes.
type UpOptions struct {
	// ForceFresh forces the fresh path even when a restorable snapshot exists.
	ForceFresh bool
	// Force recreates an already complete cluster.
	Force bool
	// FromSnapshot requests a specific snapshot id; empty means none.
	FromSnapshot string
	// Yes answers interactive prompts affirmatively.
	Yes bool
}

// RestoreRequestFromOptions maps flags and the restore prompt to a request.
//
// ForceFresh takes precedence over FromSnapshot, which takes precedence over
// the prompt.
func RestoreRequestFromOptions(options UpOptions, prompt RestorePrompt) RestoreRequest {
	if options.ForceFresh {
		return RestoreRequest{Kind: RestoreRequestFresh}
	}

	if options.FromSnapshot != "" {
		return RestoreRequest{Kind: RestoreRequestNamed, Snapshot: options.FromSnapshot}
	}

	return RestoreRequest{Kind: RestoreRequestPrompt, Prompt: prompt}
}

// RestoreMode is the CLI restore policy flag.
type RestoreMode string

const (
	// RestoreModePrompt asks interactively unless yes answers restore.
	RestoreModePrompt RestoreMode = "prompt"
	// RestoreModeRestore restores without asking.
	RestoreModeRestore RestoreMode = "restore"
	// RestoreModeFresh starts fresh without asking.
	RestoreModeFresh RestoreMode = "fresh"
)

// RestorePromptForMode maps the CLI restore mode and -y flag to a prompt.
func RestorePromptForMode(mode RestoreMode, yes bool) (RestorePrompt, error) {
	switch mode {
	case RestoreModePrompt:
		if yes {
			return RestorePromptAssumeYes, nil
		}

		return RestorePromptAsk, nil
	case RestoreModeRestore:
		return RestorePromptAssumeYes, nil
	case RestoreModeFresh:
		return RestorePromptAssumeNo, nil
	default:
		return RestorePromptAsk, fmt.Errorf("invalid restore mode %q", mode)
	}
}

// LifecycleActionKind names what cluster up must do.
type LifecycleActionKind string

const (
	// LifecycleFresh creates the Kind cluster, bootstraps it, and applies the
	// workload cluster.
	LifecycleFresh LifecycleActionKind = "fresh"
	// LifecycleRepair bootstraps and applies in place.
	LifecycleRepair LifecycleActionKind = "repair"
	// LifecycleApply bootstraps, applies manifests and addons, and waits.
	LifecycleApply LifecycleActionKind = "apply"
	// LifecycleWait waits for workload nodes to become Ready.
	LifecycleWait LifecycleActionKind = "wait"
	// LifecycleNone does nothing.
	LifecycleNone LifecycleActionKind = "none"
	// LifecycleRecreate recreates the Kind cluster from scratch.
	LifecycleRecreate LifecycleActionKind = "recreate"
	// LifecycleRestore recreates Kind and restores a snapshot.
	LifecycleRestore LifecycleActionKind = "restore"
)

// LifecycleAction is the decision for cluster up.
type LifecycleAction struct {
	// Kind is the action to take.
	Kind LifecycleActionKind
	// Snapshot is the snapshot id for LifecycleRestore.
	Snapshot string
}

// Display returns the short name used in reports.
func (a LifecycleAction) Display() string {
	return string(a.Kind)
}

// Decide chooses the lifecycle action for state and the operator's request.
//
// The rules, in order:
//  1. A complete cluster is left alone unless the operator asked to recreate
//     it (--force, or a restore request, which needs Kind recreated).
//  2. WorkloadUp only waits for nodes.
//  3. KindUp applies the workload manifests.
//  4. Absent restores a restorable requested snapshot and starts fresh
//     otherwise.
//
// An unusable snapshot is never chosen: only a restorable classified snapshot
// can satisfy a restore request.
func Decide(
	state ClusterState,
	snapshot SnapshotAvailability,
	options UpOptions,
	request RestoreRequest,
) LifecycleAction {
	restoreID, canRestore := requestedRestore(snapshot, request)

	switch state {
	case ClusterStateComplete:
		return decideComplete(options, request, restoreID, canRestore)
	case ClusterStateWorkloadUp:
		return LifecycleAction{Kind: LifecycleWait}
	case ClusterStateKindUp:
		return LifecycleAction{Kind: LifecycleApply}
	case ClusterStateAbsent:
		if canRestore {
			return LifecycleAction{Kind: LifecycleRestore, Snapshot: restoreID}
		}
	}

	return LifecycleAction{Kind: LifecycleFresh}
}

func decideComplete(
	options UpOptions,
	request RestoreRequest,
	restoreID string,
	canRestore bool,
) LifecycleAction {
	if request.Kind == RestoreRequestFresh {
		if options.Force {
			return LifecycleAction{Kind: LifecycleRecreate}
		}

		return LifecycleAction{Kind: LifecycleNone}
	}

	if canRestore {
		return LifecycleAction{Kind: LifecycleRestore, Snapshot: restoreID}
	}

	return LifecycleAction{Kind: LifecycleRecreate}
}

func requestedRestore(snapshot SnapshotAvailability, request RestoreRequest) (string, bool) {
	if !snapshot.Restorable() {
		return "", false
	}

	switch request.Kind {
	case RestoreRequestNamed:
		return namedRestore(snapshot, request.Snapshot)
	case RestoreRequestPrompt:
		return promptedRestore(snapshot, request.Prompt)
	case RestoreRequestFresh:
		return "", false
	default:
		return "", false
	}
}

func namedRestore(snapshot SnapshotAvailability, id string) (string, bool) {
	if id == snapshot.ID {
		return snapshot.ID, true
	}

	return "", false
}

func promptedRestore(snapshot SnapshotAvailability, prompt RestorePrompt) (string, bool) {
	switch prompt {
	case RestorePromptAsk, RestorePromptAssumeYes:
		return snapshot.ID, true
	case RestorePromptAssumeNo:
		return "", false
	default:
		return "", false
	}
}

// DownFacts is the observation set cluster down starts with.
type DownFacts struct {
	// KindPresent reports whether the Kind cluster exists.
	KindPresent bool
	// WorkloadApplied reports whether the workload Cluster object exists.
	WorkloadApplied bool
	// CloneComplete reports whether the HostAgent finished copying every disk.
	CloneComplete bool
}

// DownAction is what cluster down must do.
type DownAction string

const (
	// DownSnapshotAndStop snapshots and stops the workload VMs and Kind.
	DownSnapshotAndStop DownAction = "snapshot-and-stop"
	// DownSnapshotAndStopManagement snapshots and stops management only.
	DownSnapshotAndStopManagement DownAction = "snapshot-and-stop-management"
	// DownDeleteWorkloadNoSnapshot deletes the workload without a snapshot.
	DownDeleteWorkloadNoSnapshot DownAction = "delete-workload-no-snapshot"
	// DownNothing means there is nothing to stop.
	DownNothing DownAction = "nothing"
)

// DownOptions are the flags cluster down takes.
type DownOptions struct {
	// ManagementOnly snapshots only the management plane.
	ManagementOnly bool
	// NoSnapshot discards state without taking a snapshot.
	NoSnapshot bool
}

// DecideDown chooses what cluster down does.
//
// Nothing to stop wins first. --no-snapshot with --management-only still
// selects management-only handling; --no-snapshot alone deletes the workload
// without a snapshot, while --management-only snapshots management only.
func DecideDown(facts DownFacts, options DownOptions) DownAction {
	if !facts.KindPresent && !facts.WorkloadApplied && !facts.CloneComplete {
		return DownNothing
	}

	if options.NoSnapshot {
		if options.ManagementOnly {
			return DownSnapshotAndStopManagement
		}

		return DownDeleteWorkloadNoSnapshot
	}

	if options.ManagementOnly {
		return DownSnapshotAndStopManagement
	}

	return DownSnapshotAndStop
}
