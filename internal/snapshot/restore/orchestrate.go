package restore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/moeryomenko/k8labs/internal/snapshot/create"
)

func runCommand(
	ctx context.Context,
	runner create.CommandRunner,
	spec create.CommandSpec,
	options create.ExecOptions,
) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}

	if runner == nil {
		return "", errors.New("missing command runner")
	}

	return runner.Run(ctx, spec, options)
}

func toolExecOptions(tools create.SnapshotTools) create.ExecOptions {
	return create.ExecOptions{Timeout: tools.Timeout}
}

func requireNode(tools create.SnapshotTools) error {
	if tools.Node == "" {
		return errors.New(
			"the Kind node container has not been discovered; call SnapshotTools.DiscoverNode",
		)
	}

	return nil
}

func restoreEtcd(
	ctx context.Context,
	directory string,
	metadata create.Metadata,
	runner create.CommandRunner,
	tools create.SnapshotTools,
	report RestoreReport,
) (RestoreReport, error) {
	if err := requireNode(tools); err != nil {
		return report, err
	}

	pid, err := locateEtcd(ctx, runner, tools)
	if err != nil {
		return report, err
	}

	options := toolExecOptions(tools)
	if err := copyAndRestoreEtcd(ctx, runner, tools, directory, metadata, pid, options); err != nil {
		return report, err
	}

	report.Lines = append(
		report.Lines,
		fmt.Sprintf("copied %s into %s", create.EtcdFile, RestoreSnapshotPath),
		fmt.Sprintf("restored etcd revision %d", metadata.Etcd.Revision),
	)

	if err := swapLiveMember(ctx, runner, tools, options); err != nil {
		return report, err
	}

	report.Applied = true
	report.Lines = append(
		report.Lines,
		"swapped the restored member into /var/lib/etcd; kubelet restarts etcd from the static pod manifest, the previous member is kept as member.previous",
	)
	report.Lines = append(report.Lines, restartControlPlane(ctx, runner, tools, options)...)
	report.Lines = append(
		report.Lines,
		probeEtcdHealth(
			ctx,
			runner,
			tools,
			options,
			"warning: the restored etcd did not report healthy: ",
			"etcd after the swap: ",
		)...,
	)
	report.Lines = append(
		report.Lines,
		"restarted the control-plane static pods so they read the restored member",
		PostRestoreEtcdNote,
	)

	if err := recordRestore(directory, RestorePathEtcd, report.Lines); err != nil {
		return report, err
	}

	return report, nil
}

func locateEtcd(
	ctx context.Context,
	runner create.CommandRunner,
	tools create.SnapshotTools,
) (uint32, error) {
	container, err := runCommand(
		ctx,
		runner,
		create.EtcdContainerSpec(tools.Node, tools.Podman),
		create.ExecOptions{},
	)
	if err != nil {
		return 0, err
	}

	containerID := strings.TrimSpace(container)
	if containerID == "" {
		return 0, fmt.Errorf(
			"no etcd container is running in node %s; the management plane must exist before its state can be restored",
			tools.Node,
		)
	}

	inspected, err := runCommand(
		ctx,
		runner,
		create.EtcdInspectSpec(tools.Node, tools.Podman, containerID),
		create.ExecOptions{},
	)
	if err != nil {
		return 0, err
	}

	pid, ok := create.ParseEtcdPID(inspected)
	if !ok {
		return 0, fmt.Errorf(
			"could not read the etcd host pid from crictl inspect: %s",
			strings.TrimSpace(inspected),
		)
	}

	return pid, nil
}

func copyAndRestoreEtcd(
	ctx context.Context,
	runner create.CommandRunner,
	tools create.SnapshotTools,
	directory string,
	metadata create.Metadata,
	pid uint32,
	options create.ExecOptions,
) error {
	copySpec := create.CopyIntoSpec(
		tools.Node,
		tools.Podman,
		filepath.Join(directory, create.EtcdFile),
		RestoreSnapshotPath,
	)

	if err := create.RunDiscardingStdout(ctx, runner, copySpec, options); err != nil {
		return err
	}

	arguments := RestoreArguments(metadata, RestoreSnapshotPath)
	restoreSpec := create.NodeShellSpec(
		tools.Node,
		tools.Podman,
		RestoreScript(pid, arguments),
	)

	_, err := runCommand(ctx, runner, restoreSpec, options)

	return err
}

func swapLiveMember(
	ctx context.Context,
	runner create.CommandRunner,
	tools create.SnapshotTools,
	options create.ExecOptions,
) error {
	spec := create.NodeShellSpec(
		tools.Node,
		tools.Podman,
		SwapMemberScript(RestoreStagingDir),
	)

	_, err := runCommand(ctx, runner, spec, options)

	return err
}

func restartControlPlane(
	ctx context.Context,
	runner create.CommandRunner,
	tools create.SnapshotTools,
	options create.ExecOptions,
) []string {
	lines := []string{}

	for _, manifest := range ControlPlaneManifests() {
		spec := create.NodeShellSpec(
			tools.Node,
			tools.Podman,
			RestartPodScript(manifest),
		)

		if _, err := runCommand(ctx, runner, spec, options); err != nil {
			lines = append(
				lines,
				fmt.Sprintf("warning: restarting %s failed: %s", manifest, err.Error()),
			)
		}
	}

	return lines
}

func probeEtcdHealth(
	ctx context.Context,
	runner create.CommandRunner,
	tools create.SnapshotTools,
	options create.ExecOptions,
	warningPrefix, successPrefix string,
) []string {
	spec := create.NodeShellSpec(tools.Node, tools.Podman, EtcdHealthScript)

	output, err := runCommand(ctx, runner, spec, options)
	if err != nil {
		return []string{warningPrefix + err.Error()}
	}

	return []string{successPrefix + strings.TrimSpace(output)}
}

func restoreKindRecreate(
	ctx context.Context,
	directory string,
	metadata create.Metadata,
	options RestoreOptions,
	runner create.CommandRunner,
	tools create.SnapshotTools,
	report RestoreReport,
) (RestoreReport, error) {
	if err := requireNode(tools); err != nil {
		return report, err
	}

	pkiRecord, err := requirePKIRecord(metadata)
	if err != nil {
		return report, err
	}

	currentIP, err := probeRecreatedNode(ctx, runner, tools)
	if err != nil {
		return report, err
	}

	work := options.WorkingDirectory
	if work == "" {
		work = directory
	}

	if err := requireRealDirectory(work); err != nil {
		return report, err
	}

	report.Lines = append(
		report.Lines,
		fmt.Sprintf("recreated node %s is at %s", tools.Node, currentIP),
	)

	exec := toolExecOptions(tools)

	identityLines, err := installRecreateIdentity(
		ctx,
		runner,
		tools,
		directory,
		pkiRecord,
		currentIP,
		exec,
	)
	if err != nil {
		return report, err
	}

	report.Lines = append(report.Lines, identityLines...)

	memberLines, err := restoreRecreatedMember(
		ctx,
		runner,
		tools,
		directory,
		metadata,
		currentIP,
		exec,
		work,
	)
	if err != nil {
		return report, err
	}

	report.Applied = true
	report.Lines = append(report.Lines, memberLines...)

	probeLines, err := startAndProbeRecreatedNode(
		ctx,
		runner,
		tools,
		options.KindReadyTimeout,
		exec,
	)
	if err != nil {
		return report, err
	}

	report.Lines = append(report.Lines, probeLines...)

	return finishRecreatedRestore(
		ctx,
		runner,
		tools,
		directory,
		work,
		currentIP,
		exec,
		report,
	)
}

func requirePKIRecord(metadata create.Metadata) (create.KindPKIArchive, error) {
	if metadata.KindPKI == nil {
		return create.KindPKIArchive{}, fmt.Errorf(
			"cannot restore %s: %s",
			metadata.ID,
			KindRecreateLimitation,
		)
	}

	return *metadata.KindPKI, nil
}

func probeRecreatedNode(
	ctx context.Context,
	runner create.CommandRunner,
	tools create.SnapshotTools,
) (string, error) {
	spec := create.NodeShellSpec(tools.Node, tools.Podman, "ip -4 -o addr show eth0")

	document, err := runCommand(ctx, runner, spec, create.ExecOptions{})
	if err != nil {
		return "", err
	}

	currentIP, ok := create.ParseNodeIP(document)
	if !ok {
		return "", fmt.Errorf(
			"could not read the IPv4 address of node %s; the archive cannot be re-pointed",
			tools.Node,
		)
	}

	return currentIP, nil
}

func installRecreateIdentity(
	ctx context.Context,
	runner create.CommandRunner,
	tools create.SnapshotTools,
	directory string,
	pkiRecord create.KindPKIArchive,
	currentIP string,
	options create.ExecOptions,
) ([]string, error) {
	stopSpec := create.NodeShellSpec(
		tools.Node,
		tools.Podman,
		create.StopControlPlaneScript(),
	)

	if _, err := runCommand(ctx, runner, stopSpec, options); err != nil {
		return nil, err
	}

	copySpec := create.CopyIntoSpec(
		tools.Node,
		tools.Podman,
		filepath.Join(directory, pkiRecord.File),
		KindRecreateArchivePath,
	)

	if err := create.RunDiscardingStdout(ctx, runner, copySpec, options); err != nil {
		return nil, err
	}

	installSpec := create.NodeShellSpec(
		tools.Node,
		tools.Podman,
		create.InstallArchiveScript(),
	)

	if err := create.RunDiscardingStdout(ctx, runner, installSpec, options); err != nil {
		return nil, err
	}

	lines := []string{
		fmt.Sprintf(
			"installed the archived PKI from %s; the restored apiserver now serves the CA the keyspace was written with",
			pkiRecord.File,
		),
	}

	repinLines, err := repinRecreatedNode(
		ctx,
		runner,
		tools,
		pkiRecord.NodeIP,
		currentIP,
		options,
	)
	if err != nil {
		return nil, err
	}

	lines = append(lines, repinLines...)

	kubeletSpec := create.NodeShellSpec(
		tools.Node,
		tools.Podman,
		create.KubeletCredentialScript(),
	)

	if _, err := runCommand(ctx, runner, kubeletSpec, options); err != nil {
		return nil, err
	}

	lines = append(lines, "issued the kubelet a client credential from the archived CA")

	return lines, nil
}

func repinRecreatedNode(
	ctx context.Context,
	runner create.CommandRunner,
	tools create.SnapshotTools,
	archivedIP, currentIP string,
	options create.ExecOptions,
) ([]string, error) {
	if archivedIP == currentIP {
		return []string{fmt.Sprintf("the node kept its address %s", currentIP)}, nil
	}

	spec := create.NodeShellSpec(
		tools.Node,
		tools.Podman,
		create.RepinScript(archivedIP, currentIP),
	)

	if _, err := runCommand(ctx, runner, spec, options); err != nil {
		return nil, err
	}

	return []string{
		fmt.Sprintf(
			"re-pointed the archived manifests, kubeconfigs, and certificate SANs from %s to %s",
			archivedIP,
			currentIP,
		),
	}, nil
}

func restoreRecreatedMember(
	ctx context.Context,
	runner create.CommandRunner,
	tools create.SnapshotTools,
	directory string,
	metadata create.Metadata,
	currentIP string,
	options create.ExecOptions,
	work string,
) ([]string, error) {
	if err := restoreMemberIn(ctx, directory, work, metadata, currentIP, runner, tools); err != nil {
		return nil, err
	}

	spec := create.NodeShellSpec(
		tools.Node,
		tools.Podman,
		InstallMemberScript(RestoreStagingDir),
	)

	if _, err := runCommand(ctx, runner, spec, options); err != nil {
		return nil, err
	}

	return []string{
		fmt.Sprintf(
			"restored etcd revision %d as member %s on %s",
			metadata.Etcd.Revision,
			metadata.Etcd.Member,
			RecreatedPeerURL(currentIP),
		),
		"copied the restored member into /var/lib/etcd",
	}, nil
}

func startAndProbeRecreatedNode(
	ctx context.Context,
	runner create.CommandRunner,
	tools create.SnapshotTools,
	timeout uint64,
	options create.ExecOptions,
) ([]string, error) {
	startSpec := create.NodeShellSpec(
		tools.Node,
		tools.Podman,
		create.StartControlPlaneScript(),
	)

	if _, err := runCommand(ctx, runner, startSpec, options); err != nil {
		return nil, err
	}

	probe, err := WaitForAPI(ctx, runner, tools, timeout)
	if err != nil {
		return nil, err
	}

	return []string{
		"started kubelet, which started the archived static pods",
		fmt.Sprintf("apiserver inside the node: %s", probe),
	}, nil
}

func finishRecreatedRestore(
	ctx context.Context,
	runner create.CommandRunner,
	tools create.SnapshotTools,
	directory, work, currentIP string,
	options create.ExecOptions,
	report RestoreReport,
) (RestoreReport, error) {
	lines := writeHostKubeconfig(ctx, runner, tools, work, currentIP)
	lines = append(
		lines,
		probeEtcdHealth(
			ctx,
			runner,
			tools,
			options,
			"warning: the restored etcd did not report healthy yet: ",
			"etcd after the restore: ",
		)...,
	)
	lines = append(lines, PostRestoreKindRecreateNote)

	report.Lines = append(report.Lines, lines...)
	if work != directory {
		return report, nil
	}

	return report, recordRestore(directory, RestorePathKindRecreate, report.Lines)
}

func writeHostKubeconfig(
	ctx context.Context,
	runner create.CommandRunner,
	tools create.SnapshotTools,
	directory, currentIP string,
) []string {
	destination := filepath.Join(directory, KindKubeconfigFile)

	if err := WriteKubeconfig(
		ctx,
		tools.Node,
		currentIP,
		destination,
		runner,
		tools,
	); err != nil {
		return []string{
			fmt.Sprintf(
				"warning: could not write %s from the restored node: %s",
				destination,
				err.Error(),
			),
		}
	}

	return []string{
		fmt.Sprintf(
			"wrote %s from the restored CA so host clients trust the restored apiserver",
			destination,
		),
	}
}

// WriteKubeconfig fetches the node super-admin kubeconfig, points its server
// line at address, and writes it to destination.
func WriteKubeconfig(
	ctx context.Context,
	node, address, destination string,
	runner create.CommandRunner,
	tools create.SnapshotTools,
) error {
	spec := create.NodeShellSpec(node, tools.Podman, KubeconfigScript())

	document, err := runCommand(ctx, runner, spec, toolExecOptions(tools))
	if err != nil {
		return err
	}

	return writeSyncedFile(destination, []byte(RepointKubeconfig(document, address)))
}

// WaitForAPI waits for the apiserver inside the node to answer /healthz.
func WaitForAPI(
	ctx context.Context,
	runner create.CommandRunner,
	tools create.SnapshotTools,
	timeout uint64,
) (string, error) {
	script := APIWaitScript(timeout, APIPollInterval)
	options := create.ExecOptions{Timeout: apiWaitTimeout(timeout)}
	spec := create.NodeShellSpec(tools.Node, tools.Podman, script)

	output, err := runCommand(ctx, runner, spec, options)
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(output), nil
}

func apiWaitTimeout(timeout uint64) time.Duration {
	maxSeconds := uint64((time.Duration(1<<63-1) - 60*time.Second) / time.Second)
	if timeout > maxSeconds {
		return time.Duration(1<<63 - 1)
	}

	// #nosec G115 -- timeout is bounded by maxSeconds above.
	return time.Duration(timeout+60) * time.Second
}

// RestoreMemberOnHost restores the etcd member on the host and copies it into
// the node staging directory.
func RestoreMemberOnHost(
	ctx context.Context,
	directory string,
	metadata create.Metadata,
	nodeIP string,
	runner create.CommandRunner,
	tools create.SnapshotTools,
) error {
	return restoreMemberIn(ctx, directory, directory, metadata, nodeIP, runner, tools)
}

func restoreMemberIn(
	ctx context.Context,
	directory, workDirectory string,
	metadata create.Metadata,
	nodeIP string,
	runner create.CommandRunner,
	tools create.SnapshotTools,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if err := requireRealDirectory(directory); err != nil {
		return err
	}

	work := filepath.Join(workDirectory, ".restore-member")
	if err := os.RemoveAll(work); err != nil {
		return fmt.Errorf("remove %s: %w", work, err)
	}

	data := filepath.Join(work, "etcd")
	if err := os.MkdirAll(data, 0o700); err != nil {
		return fmt.Errorf("create restore member directory %s: %w", data, err)
	}

	defer func() { _ = os.RemoveAll(work) }()

	if err := restoreHostMember(ctx, runner, tools, directory, data, metadata, nodeIP); err != nil {
		return err
	}

	return copyRestoredMemberIntoNode(ctx, runner, tools, data)
}

func restoreHostMember(
	ctx context.Context,
	runner create.CommandRunner,
	tools create.SnapshotTools,
	directory, data string,
	metadata create.Metadata,
	nodeIP string,
) error {
	spec := RecreateRestoreSpec(
		tools.Podman,
		filepath.Join(directory, create.EtcdFile),
		data,
		metadata,
		RecreatedPeerURL(nodeIP),
	)

	if _, err := runCommand(ctx, runner, spec, toolExecOptions(tools)); err != nil {
		return err
	}

	marker := filepath.Join(data, "member", "snap", "db")

	info, err := os.Stat(marker)
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf(
			"`etcdutl snapshot restore` left no member at %s",
			filepath.Join(data, "member"),
		)
	}

	return nil
}

func copyRestoredMemberIntoNode(
	ctx context.Context,
	runner create.CommandRunner,
	tools create.SnapshotTools,
	data string,
) error {
	mkdirSpec := create.NodeShellSpec(
		tools.Node,
		tools.Podman,
		"mkdir -p "+RestoreStagingDir,
	)

	if _, err := runCommand(ctx, runner, mkdirSpec, create.ExecOptions{}); err != nil {
		return err
	}

	copySpec := create.CopyIntoSpec(
		tools.Node,
		tools.Podman,
		filepath.Join(data, "member"),
		RestoreStagingDir+"/member",
	)

	_, err := runCommand(ctx, runner, copySpec, toolExecOptions(tools))

	return err
}
