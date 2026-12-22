//go:build linux

package liveup

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"time"

	agentv1 "github.com/moeryomenko/cluster-api-hypervisor/api/agent/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/moeryomenko/k8labs/internal/agent"
	"github.com/moeryomenko/k8labs/internal/snapshot/create"
)

type recoveryNetwork struct {
	name, cidr, owner string
	generation        uint64
	machines          []recoveryNetworkPort
}

type recoveryNetworkPort struct {
	name, mac, owner string
	generation       uint64
	address          netip.Addr
}

type recoveryController struct {
	UID      string
	Replicas int64
}

func (r *liveRecovery) restoreNetwork(ctx context.Context, fence *agentv1.SnapshotFenceRequest) error {
	saved, err := r.loadRecoveryController(ctx)
	if err != nil {
		return err
	}

	mark := filepath.Join(r.work, "network-ready")
	if recorded, err := readBounded(mark, 128, true); err == nil {
		if string(recorded) != saved.UID {
			return errors.New("network recovery record references another CAPH deployment")
		}

		return r.changeRecoveryController(ctx, saved, saved.Replicas)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	if err := r.prepareRecoveryNetwork(ctx, fence, saved); err != nil {
		return err
	}

	if err := writeOnce(mark, []byte(saved.UID)); err != nil {
		return err
	}

	return r.changeRecoveryController(ctx, saved, saved.Replicas)
}

func (r *liveRecovery) prepareRecoveryNetwork(
	ctx context.Context,
	fence *agentv1.SnapshotFenceRequest,
	saved recoveryController,
) error {
	network, err := r.archivedNetwork(ctx)
	if err != nil {
		return err
	}

	if err := r.changeRecoveryController(ctx, saved, 0); err != nil {
		return err
	}

	if err := r.waitControllerStopped(ctx); err != nil {
		return err
	}

	if err := r.client.Release(ctx, fence); err != nil {
		return err
	}

	if err := r.reserveRecoveryNetwork(ctx, network, fence.GetToken()); err != nil {
		return err
	}

	endpoint, err := r.savedPortRecovery(ctx)
	if err != nil {
		return err
	}

	return r.publishRecoveredPorts(ctx, endpoint, fence.GetToken())
}

const (
	recoveryProviderNamespace  = "hypervisor-system"
	recoveryProviderDeployment = "controller-manager"
)

func (r *liveRecovery) controller(ctx context.Context) (unstructured.Unstructured, error) {
	var object unstructured.Unstructured

	raw, err := r.target.kubectl(
		ctx,
		nil,
		"-n",
		recoveryProviderNamespace,
		"get",
		"deployment",
		recoveryProviderDeployment,
		"-o",
		"json",
	)
	if err != nil {
		return object, err
	}

	err = json.Unmarshal(raw, &object)

	return object, err
}

func (r *liveRecovery) loadRecoveryController(ctx context.Context) (recoveryController, error) {
	path := filepath.Join(r.work, "network-controller.json")

	saved, err := readBounded(path, 1024, true)
	if err == nil {
		var controller recoveryController

		err := json.Unmarshal(saved, &controller)

		return controller, err
	}

	if !errors.Is(err, os.ErrNotExist) {
		return recoveryController{}, err
	}

	current, err := r.controller(ctx)
	if err != nil {
		return recoveryController{}, err
	}

	replicas, _, _ := unstructured.NestedInt64(current.Object, "spec", "replicas")
	controller := recoveryController{UID: string(current.GetUID()), Replicas: replicas}

	if controller.UID == "" || controller.Replicas < 1 {
		return recoveryController{}, errors.New("restored CAPH controller identity or replica count is invalid")
	}

	data, err := json.Marshal(controller)
	if err != nil {
		return recoveryController{}, err
	}

	return controller, writeOnce(path, data)
}

func (r *liveRecovery) changeRecoveryController(ctx context.Context, saved recoveryController, replicas int64) error {
	current, err := r.controller(ctx)
	if err != nil {
		return err
	}

	scale, _, _ := unstructured.NestedInt64(current.Object, "spec", "replicas")
	if string(current.GetUID()) != saved.UID || (scale != 0 && scale != saved.Replicas) {
		return errors.New("restored CAPH controller changed during network recovery")
	}

	if scale == replicas {
		return nil
	}

	patch, err := json.Marshal(map[string]any{
		"metadata": map[string]string{"resourceVersion": current.GetResourceVersion(), "uid": saved.UID},
		"spec":     map[string]int64{"replicas": replicas},
	})
	if err != nil {
		return err
	}

	_, err = r.target.kubectl(ctx, nil, "-n", recoveryProviderNamespace, "patch", "deployment",
		recoveryProviderDeployment, "--type=merge", "-p", string(patch))

	return err
}

func (r *liveRecovery) waitControllerStopped(ctx context.Context) error {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	for {
		current, err := r.controller(ctx)
		if err != nil {
			return err
		}

		reconciled, _, _ := unstructured.NestedInt64(current.Object, "status", "observedGeneration")
		replicas, _, _ := unstructured.NestedInt64(current.Object, "status", "replicas")

		if reconciled >= current.GetGeneration() && replicas == 0 {
			stopped, err := r.noControllerPods(ctx, current)
			if stopped || err != nil {
				return err
			}
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (r *liveRecovery) noControllerPods(ctx context.Context, deployment unstructured.Unstructured) (bool, error) {
	selector, _, err := unstructured.NestedStringMap(deployment.Object, "spec", "selector", "matchLabels")
	if err != nil || len(selector) == 0 {
		return false, errors.Join(errors.New("missing CAPH deployment pod selector"), err)
	}

	raw, err := r.target.kubectl(ctx, nil, "-n", recoveryProviderNamespace, "get", "pods",
		"-l", labels.SelectorFromSet(selector).String(), "-o", "json")
	if err != nil {
		return false, err
	}

	var pods unstructured.UnstructuredList

	err = json.Unmarshal(raw, &pods)

	return len(pods.Items) == 0 && err == nil, err
}

func (r *liveRecovery) archivedNetwork(ctx context.Context) (recoveryNetwork, error) {
	name, err := r.recoveredNetworkName(ctx)
	if err != nil {
		return recoveryNetwork{}, err
	}

	raw, err := r.target.kubectl(ctx, nil, "-n", r.target.namespace, "get",
		"hypervisorclusters.infrastructure.cluster.x-k8s.io", name, "-o", "json")
	if err != nil {
		return recoveryNetwork{}, err
	}

	var object unstructured.Unstructured
	if err := json.Unmarshal(raw, &object); err != nil {
		return recoveryNetwork{}, err
	}

	cidr, _, _ := unstructured.NestedString(object.Object, "spec", "network", "cidr")

	prefix, err := netip.ParsePrefix(cidr)
	if err != nil || object.GetUID() == "" || object.GetGeneration() <= 0 {
		return recoveryNetwork{}, errors.New("invalid archived CAPH network")
	}

	ports, err := r.archivedNetworkPorts(prefix)
	if err != nil {
		return recoveryNetwork{}, err
	}

	return recoveryNetwork{
		name: name, cidr: cidr, owner: string(object.GetUID()),
		generation: uint64(object.GetGeneration()), machines: ports,
	}, nil // #nosec G115 -- generation is positive.
}

func (r *liveRecovery) recoveredNetworkName(ctx context.Context) (string, error) {
	cluster, err := r.target.currentWorkload(ctx)
	if err != nil {
		return "", err
	}

	if cluster == nil || string(cluster.GetUID()) != r.plan.Identity.ClusterUID {
		return "", errors.New("network recovery requires the archived Cluster identity")
	}

	name, _, _ := unstructured.NestedString(cluster.Object, "spec", "infrastructureRef", "name")
	if !validName(name) {
		return "", errors.New("invalid archived HypervisorCluster reference")
	}

	return name, nil
}

func (r *liveRecovery) archivedNetworkPorts(prefix netip.Prefix) ([]recoveryNetworkPort, error) {
	raw, err := readBounded(filepath.Join(r.plan.Directory, create.CAPIStateFile), 32<<20, true)
	if err != nil {
		return nil, err
	}

	captured, err := archivedInfrastructureMachines(raw)
	if err != nil {
		return nil, err
	}

	if len(captured.Items) != r.target.nodes {
		return nil, errors.New("archived CAPH network is missing machines")
	}

	ports := make([]recoveryNetworkPort, 0, len(captured.Items))
	seen := make(map[netip.Addr]bool)

	for _, machine := range captured.Items {
		port, err := r.recoveryNetworkPort(&machine)
		if err != nil || !prefix.Contains(port.address) || seen[port.address] {
			return nil, errors.Join(errors.New("invalid or duplicate archived CAPH machine address"), err)
		}

		seen[port.address] = true
		ports = append(ports, port)
	}

	slices.SortFunc(ports, func(a, b recoveryNetworkPort) int { return a.address.Compare(b.address) })

	return ports, nil
}

func (r *liveRecovery) recoveryNetworkPort(machine *unstructured.Unstructured) (recoveryNetworkPort, error) {
	if !r.ownsPortMachine(machine) {
		return recoveryNetworkPort{}, errors.New("CAPH port owner is outside the recovered disk inventory")
	}

	addresses, _, err := unstructured.NestedSlice(machine.Object, "status", "addresses")
	if err != nil {
		return recoveryNetworkPort{}, err
	}

	ip, err := archivedInternalIP(addresses)
	if err != nil {
		return recoveryNetworkPort{}, err
	}

	mac, _, _ := unstructured.NestedString(machine.Object, "spec", "mac")
	if mac == "" {
		mac, err = derivedRecoveryMAC(r.target.workload, machine)
		if err != nil {
			return recoveryNetworkPort{}, err
		}
	}

	if _, err := net.ParseMAC(mac); err != nil {
		return recoveryNetworkPort{}, err
	}

	return recoveryNetworkPort{
		name: machine.GetName(), owner: string(machine.GetUID()),
		generation: uint64(machine.GetGeneration()), mac: mac, address: ip,
	}, nil // #nosec G115 -- checked by ownsPortMachine.
}

func derivedRecoveryMAC(cluster string, machine *unstructured.Unstructured) (string, error) {
	for _, owner := range machine.GetOwnerReferences() {
		if owner.Kind == "Machine" && owner.Controller != nil && *owner.Controller {
			sum := sha256.Sum256([]byte(cluster + "/" + owner.Name))

			// CAPH v0.3.24 derives the remaining octets from the owning
			// CAPI Machine's cluster and name.
			return net.HardwareAddr{0xc6, sum[0], sum[1], sum[2], sum[3], sum[4]}.String(), nil
		}
	}

	return "", errors.New("archived CAPH machine has no controlling CAPI Machine")
}

func archivedInternalIP(addresses []any) (netip.Addr, error) {
	for _, address := range addresses {
		value, ok := address.(map[string]any)
		if ok && value["type"] == "InternalIP" {
			ip, _ := value["address"].(string)

			return netip.ParseAddr(ip)
		}
	}

	return netip.Addr{}, errors.New("archived CAPH machine has no internal IP")
}

func (r *liveRecovery) reserveRecoveryNetwork(ctx context.Context, network recoveryNetwork, token string) error {
	err := r.client.RestoreNetwork(ctx,
		recoveryNetworkMutation(token, network.owner, network.generation, "network"),
		&agentv1.NetworkRequest{Name: network.name, Cidr: network.cidr},
	)
	if err != nil {
		return err
	}

	for _, port := range network.machines {
		err := r.client.RestorePort(ctx,
			recoveryNetworkMutation(token, port.owner, port.generation, "network-port"),
			&agentv1.PortRequest{Name: port.name, Network: network.name, Mac: port.mac},
			port.address.String(),
		)
		if err != nil {
			return err
		}
	}

	return nil
}

func recoveryNetworkMutation(token, owner string, generation uint64, operation string) *agentv1.Mutation {
	return &agentv1.Mutation{
		ProtocolMajor: agent.HostAgentProtocol,
		Owner:         &agentv1.Owner{InstallationId: caphInstallation, NodeId: caphOwnerNode, Uid: owner},
		Generation:    generation, IdempotencyKey: fmt.Sprintf("recovery/%s/%s", token, operation),
	}
}
