# Control-plane reservation conflict: resolved

The control-plane machine reached a booted VM. This records the cause, the fix
in `cluster-api-hypervisor`, and the evidence.

Date: 2026-11-03.

## Cause

Two controllers reserved the same port name under two owners:

- `reserveControlPlaneIP` reserved `<cp>-0` **under the HypervisorControlPlane
  UID**, so the cluster PKI could be generated with the control-plane address.
- `reconcileIdentity` reserved the same name **under the HypervisorMachine
  UID**.

`EnsurePort` refused the second owner with `port %q is owned by %q`, so the
Machine never got an identity and no control-plane VM was created.

Two further defects stopped the reservation being released or reused:

- `DeleteVM` returned before `DeletePort` when the owner had no `vms` row, so a
  half-provisioned owner held its port name forever.
- `StopVM` failed on `Unit ... not loaded` and recorded that failure, after
  which every release replayed `prior StopVM failed`.

## Fix (cluster-api-hypervisor)

1. **`EnsurePort` adopts a matching reservation.**
   `internal/agent/executor/executor.go`. When the recorded reservation belongs
   to another owner but its port, network, and MAC all match the request, the
   reservation is moved to the requesting owner. The MAC is derived from the
   cluster and machine names, so a match identifies the same NIC; a
   concurrent cluster that reuses a port name has a different MAC and is still
   refused.
2. **`Store.AdoptNetworkResource`** re-keys the row in one transaction
   (`internal/agent/inventory/inventory.go`). The upsert alone cannot move a row
   because the port name is unique.
3. **`DeleteVM` releases the reservation of an owner without a VM**
   (`internal/agent/executor/executor.go`).
4. **A missing systemd unit is already stopped**
   (`internal/agent/executor/executor.go`, `internal/agent/systemd/client.go`).
   `NoSuchUnit` and `LoadFailed` map to `systemd.ErrUnitNotLoaded`.

Tests pin all four. `TestEnsurePortAdoptsAMatchingReservationOfAnotherOwner`
passes, and the same case with a foreign MAC still conflicts.

## Evidence

`k8labs cluster up --force-fresh` with the rebuilt provider image and the
rebuilt HostAgent:

| Signal | Before | After |
|---|---|---|
| Ownership conflicts | every reconcile of cp-0 | none after the fixed agent started |
| Control-plane Machine Ready | never | `ready=true`, address `192.168.124.2` |
| Worker Machines Ready | 2 | 2 |
| Control-plane VM console | — | `ens4: 192.168.124.2` with the reserved MAC |
| Reservations released by `DeleteVM` | 0 of 51 | all; `network_resources` 51 → 3 |

The control-plane reservation is now owned by the Machine
(`33af0992…`) and still carries the address the PKI was generated with
(`192.168.124.2`), which is what the pre-reservation exists for.

## Still open

The Cluster does not reach `Available`: the workload apiserver is not serving
yet on the published port (`127.0.0.1:20000` accepts a connection but no TLS
response), and the RemoteConnectionProbe fails. The VMs boot and obtain their
addresses, so this is the workload bootstrap, not the reservation path.

## Note on running the fix locally

The HostAgent is a separate host unit pinned to the locked image reference. A
rebuilt image only takes effect after the Quadlet `Image=` is pointed at it and
the unit restarted; the provider pod alone is not enough.
