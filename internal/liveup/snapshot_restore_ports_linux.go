//go:build linux

package liveup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	agentv1 "github.com/moeryomenko/cluster-api-hypervisor/api/agent/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/moeryomenko/k8labs/internal/agent"
	"github.com/moeryomenko/k8labs/internal/snapshot/restore"
)

const recoveredAPIGuestPort = 6443

type recoveredPort struct {
	Guest uint32
	Host  uint32
}

type portRecovery struct {
	owner      *agentv1.Owner
	generation uint64
	ports      []recoveredPort
}

func (r *liveRecovery) savedPortRecovery(ctx context.Context) (portRecovery, error) {
	cluster, err := r.target.currentWorkload(ctx)
	if err != nil {
		return portRecovery{}, err
	}

	if cluster == nil || string(cluster.GetUID()) != r.plan.Identity.ClusterUID {
		return portRecovery{}, errors.New("restored Cluster identity differs before endpoint recovery")
	}

	endpoint, _, _ := unstructured.NestedInt64(cluster.Object, "spec", "controlPlaneEndpoint", "port")

	const infrastructure = "hypervisormachines.infrastructure.cluster.x-k8s.io"

	data, err := r.target.kubectl(ctx, nil, "-n", r.target.namespace, "get", infrastructure, "-o", "json")
	if err != nil {
		return portRecovery{}, err
	}

	var machines unstructured.UnstructuredList
	if err := json.Unmarshal(data, &machines); err != nil {
		return portRecovery{}, err
	}

	return r.selectPortOwner(machines.Items, endpoint)
}

func (r *liveRecovery) selectPortOwner(machines []unstructured.Unstructured, endpoint int64) (portRecovery, error) {
	var recovery portRecovery

	for _, machine := range machines {
		ports, err := recordedPublications(machine.Object)
		if err != nil {
			return recovery, err
		}

		if len(ports) == 0 {
			continue
		}

		if len(recovery.ports) != 0 || !r.ownsPortMachine(&machine) {
			return recovery, errors.New("restored endpoint owner is foreign or ambiguous")
		}

		recovery = portRecovery{
			owner:      &agentv1.Owner{InstallationId: caphInstallation, NodeId: caphOwnerNode, Uid: string(machine.GetUID())},
			generation: uint64(machine.GetGeneration()), // #nosec G115 -- ownsPortMachine checks positive generation.
			ports:      ports,
		}
	}

	match := slices.ContainsFunc(recovery.ports, func(port recoveredPort) bool {
		return port.Guest == recoveredAPIGuestPort && int64(port.Host) == endpoint
	})

	if !match {
		return recovery, errors.New("CAPH publications do not contain the restored control-plane endpoint")
	}

	return recovery, nil
}

func (r *liveRecovery) ownsPortMachine(machine *unstructured.Unstructured) bool {
	if !r.target.ownsCaptureMachine(machine) || machine.GetGeneration() <= 0 {
		return false
	}

	return slices.ContainsFunc(r.plan.Disks, func(disk restore.CAPHDisk) bool {
		return disk.Root && disk.OwnerUID == string(machine.GetUID())
	})
}

func recordedPublications(machine map[string]any) ([]recoveredPort, error) {
	items, _, err := unstructured.NestedSlice(machine, "status", "publishedPorts")
	if err != nil {
		return nil, err
	}

	ports := make([]recoveredPort, 0, len(items))
	hostPorts := make(map[uint32]bool)
	guestPorts := make(map[uint32]bool)

	for _, item := range items {
		port, err := decodeRecordedPort(item)
		if err != nil || hostPorts[port.Host] || guestPorts[port.Guest] {
			return nil, errors.Join(errors.New("invalid or duplicate CAPH publication"), err)
		}

		hostPorts[port.Host], guestPorts[port.Guest] = true, true

		ports = append(ports, port)
	}

	slices.SortFunc(ports, func(a, b recoveredPort) int {
		return int(a.Host) - int(b.Host)
	})

	return ports, nil
}

func decodeRecordedPort(item any) (recoveredPort, error) {
	fields, ok := item.(map[string]any)
	if !ok {
		return recoveredPort{}, errors.New("malformed CAPH port publication")
	}

	host, _, _ := unstructured.NestedInt64(fields, "hostPort")
	guest, _, _ := unstructured.NestedInt64(fields, "vmPort")

	if host < 1 || host > 65535 || guest < 1 || guest > 65535 {
		return recoveredPort{}, errors.New("CAPH publication port out of range")
	}

	return recoveredPort{Host: uint32(host), Guest: uint32(guest)}, nil // #nosec G115 -- ports are range checked.
}

func (r *liveRecovery) bindRecoveredPorts(ctx context.Context, recovery portRecovery, token string) (bool, error) {
	running, err := r.client.RecoveredVMRunning(ctx, recovery.owner)
	if !running || err != nil {
		return false, err
	}

	err = r.publishRecoveredPorts(ctx, recovery, token)

	return err == nil, err
}

func (r *liveRecovery) publishRecoveredPorts(ctx context.Context, recovery portRecovery, token string) error {
	for _, port := range recovery.ports {
		mutation := &agentv1.Mutation{
			ProtocolMajor: agent.HostAgentProtocol, Owner: recovery.owner,
			Generation: recovery.generation, IdempotencyKey: fmt.Sprintf("recovery/%s/port/%d", token, port.Guest),
		}

		if err := r.client.RebindPort(ctx, mutation, port.Guest, port.Host); err != nil {
			return err
		}
	}

	return nil
}
