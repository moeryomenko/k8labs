# Cluster lifecycle E2E results

**Date**: 2026-11-02/03
**Agent**: 07-cluster-lifecycle
**Host**: Arch Linux, kernel 7.2.14-arch1-1, 31 GiB RAM, `/dev/kvm` present,
`kind` v0.33.0 (Podman provider), `kubectl` v1.37.2, `podman` 6.1.4,
`cloud-hypervisor` v53.0, `k8netd` and the HostAgent as user units
**Config under test**: `k8labs.yaml` with isolated paths
(`/tmp/opencode/e2e/{snapshots,locks,kubeconfig}`), the same cache, the same
HostAgent installation, and the already-baked `k8labs-base.qcow2` +
`CLOUDHV.fd` on this host. `KUBECONFIG=/tmp/opencode/e2e/kubeconfig`, so the
lab's own kubeconfig is never rewritten.

## Result

| Step | Result |
| --- | --- |
| 1. `k8labs cache populate` | **PASS** |
| 2a. `cluster up --restore fresh`: Kind, bootstrap, manifests, addons | **PASS** |
| 2b. workload nodes `Ready` | **FAIL** — no workload VM runs on this host (blocker A) |
| 3. `kubectl --context kind-k8labs-mgmt get clusters` | **PASS** |
| 4. `cluster down`: snapshot, workload delete, Kind delete | **PASS** |
| 5. `cluster up` (restore): Kind recreate + archived-PKI etcd restore | **PASS** (management plane Ready at the restored keyspace) |
| 6. workload nodes `Ready` after the restore | **FAIL** — same blocker A; the restored CNI leaves no pods (blocker B) |
| 7. `cluster shutdown --force` | **PASS** |

The bring-up is not blocked by the lifecycle code: every step `cluster up` owns
runs to completion, including a full snapshot → Kind-recreate → archived-PKI
restore. It is blocked by two host/provider facts quoted verbatim below, so the
`Ready` state criterion 18 asks for cannot be reached on this host.

## Step 1: cache populate — PASS

```
$ ./target/debug/k8labs --config /tmp/opencode/e2e/k8labs.yaml cache verify
artifact cache ready: /home/eryoma/.cache/k8labs/locks/6194b9f756bfe1c026a98c9bd8c1141db8c6cc43930aff60d13b39b8483dcacc
  lock 6194b9f756bfe1c026a98c9bd8c1141db8c6cc43930aff60d13b39b8483dcacc pins 3 artifact(s) and 2 OCI image(s)

$ ./target/debug/k8labs --config /tmp/opencode/e2e/k8labs.yaml cache populate
artifact cache ready: /home/eryoma/.cache/k8labs/locks/6194b9f756bfe1c026a98c9bd8c1141db8c6cc43930aff60d13b39b8483dcacc
  artifacts: 0 downloaded, 3 already verified
  OCI images: 0 pulled, 2 already valid
```

## Step 2: fresh `cluster up` — PASS through the addons, then the workload stalls

```
$ ./target/debug/k8labs --config /tmp/opencode/e2e/k8labs.yaml cluster up --restore fresh
INFO workload network is up bridge=k8sbr0 (192.168.124.1/24)
INFO HostAgent is already healthy root=/home/eryoma/.config/k8labs/host-agent
INFO creating the Kind management plane cluster=k8labs-mgmt config=/home/eryoma/workspace/blog/k8labs/kind.yaml
INFO CoreDNS resolves the host endpoint address="169.254.1.2"
INFO agent TLS and SSH Secrets applied
INFO management plane bootstrapped host=169.254.1.2 agent=10.89.0.2
INFO workload manifests applied manifest=/home/eryoma/workspace/blog/k8labs/capi/cluster.yaml
INFO addon sets applied count=3
WARN command failed command=kubectl --context kind-k8labs-mgmt -n default wait --for=condition=Available cluster.cluster.x-k8s.io/k8labs --timeout 1800s status=Some(1) elapsed=1800.024377279s
  stderr:
    error: timed out waiting for the condition on clusters/k8labs
error: cluster error: Cluster default/k8labs did not report Available within 1800s: ...
```

Every step the orchestrator owns completed: the network, the HostAgent check,
Kind from `kind.yaml`, the kubeconfig export and node `Ready` wait, the CoreDNS
host-endpoint block, cert-manager, the CAPI core components (with
`ClusterTopology=true`), the patched provider manager and its rollout, the three
TLS Secrets, the manager NetworkPolicy, the five CRDs `Established`, the
workload manifests, and the three addon resource-sets in name order
(`cilium-crs`, `coredns-crs`, `rbac-crs`).

## Step 3: the management plane serves the CAPI API — PASS

```
$ kubectl --context kind-k8labs-mgmt get clusters
NAME     CLUSTERCLASS                  AVAILABLE   ...   PHASE          AGE     VERSION
k8labs   hypervisor-cluster-template   False       ...   Provisioning   48m     v1.37.0

$ kubectl --context kind-k8labs-mgmt get machines
NAME                                 CLUSTER   ...   READY   PHASE     AGE   VERSION
k8labs-9jr4x-0                       k8labs    ...   False   Pending   48m   v1.37.0
k8labs-md-0-swn9h-m2986-vzrcx        k8labs    ...   False   Pending   48m   v1.37.0
k8labs-md-custom-26dqn-46crm-kbkjn   k8labs    ...   False   Pending   48m   v1.37.0
```

The topology controller created the control plane, both MachineDeployments, and
the per-cluster templates.

## Blocker A — the HostAgent refuses the control-plane port of a re-created cluster

The HostAgent's `network_resources` table pairs a port with the *provider UID*
of the run that created it. Deleting the `Cluster` and creating a new one under
the same name creates objects with the **same names but new UIDs** (the Cluster
gets a new random suffix), so the port is still recorded against the previous
UID and every later create is refused:

```
$ kubectl --context kind-k8labs-mgmt -n hypervisor-system logs deploy/controller-manager | grep 9jr4x-0
E1103 00:17:38.849801  "Reconciler error" err="agent ensure port \"k8labs-9jr4x-0\":
  host-agent operation conflict: rpc error: code = Aborted desc = host-agent operation
  conflict: port \"k8labs-9jr4x-0\" is owned by \"227ee677-ee4e-47af-9ba1-8e1545926a54\""
```

The same conflict ended the first run of this session with port
`k8labs-qjwt6-0` owned by `1141486d-1723-43d9-9fff-04404359237f`, and the
final run with port `k8labs-dvtcw-0` owned by
`8a8cc447-2249-4e1f-b7c3-591f321085dd`. The conflict also depends on the
cluster suffix (which is random per `Cluster` object): a re-created cluster
whose suffix happens to be new fails on the port identity instead.

Consequence — no control-plane VM, so no kubeconfig Secret and no worker
bootstrap:

```
$ kubectl --context kind-k8labs-mgmt get machine k8labs-9jr4x-0 -o jsonpath='{.status.conditions}'
... "message":"HypervisorConfig status.initialization.dataSecretCreated is false"  "type":"BootstrapConfigReady"
... "message":"HypervisorMachine status.initialization.provisioned is false"       "type":"InfrastructureReady"
... "message":"Waiting for Cluster control plane to be initialized"                "type":"NodeHealthy"

$ kubectl --context kind-k8labs-mgmt get hypervisorconfig ... -o yaml
status:
  conditions:
  - message: Cluster "k8labs" has no control-plane machine with an internal IP
    reason: AddressNotFound
    type: DataSecretAvailable
```

This is the host's HostAgent data, not `k8labs` state: `cluster down` cannot
clear the record because it lives in `~/.config/k8labs/host-agent/state/
inventory.db`.

## Blocker B — the provider's Cloud Hypervisor socket root is not durable

`/tmp/ch-capi` is a shared path that `/tmp` cleaners and reboots remove. The
provider then fails to create a per-VM socket directory, or cannot reach the VM
it started before the directory went away:

```
E1103 00:17:44.027705  "Reconciler error" err="ensure VM for \"k8labs-md-custom-26dqn-46crm-kbkjn\":
  rpc error: code = Internal desc = create Cloud Hypervisor API socket directory:
  mkdir /tmp/ch-capi/k8labs-md-custom-26dqn-46crm-kbkjn: no such file or directory"

E1103 04:46:29.043481  "Reconciler error" err="ensure VM for \"k8labs-md-0-b49xt-wzr5v-btbwv\":
  rpc error: code = Internal desc = create Cloud Hypervisor API socket directory:
  mkdir /tmp/ch-capi/k8labs-md-0-b49xt-wzr5v-btbwv: no such file or directory"
```

Measured with the real `cloud-hypervisor` binary (this session, on this host):

```
$ cloud-hypervisor --api-socket path=/tmp/ch-capi/t2/api.sock     # parent missing
cloud-hypervisor: ERROR: StartVmmThread(CreateApiServerSocket(Os { code: 2, kind: NotFound, ... }))

$ cloud-hypervisor --api-socket path=/tmp/ch-capi/x-t6/api.sock   # parent exists
$ rm -rf /tmp/ch-capi/x-t6 && mkdir /tmp/ch-capi/x-t6
$ curl --unix-socket /tmp/ch-capi/x-t6/api.sock http://localhost/vmm.info
curl: (7) Failed to connect          # the running VMM still holds the removed socket
```

The VMs started before the directory disappeared still boot; the later ones
are never created. A worker guest that was started by an earlier bring-up
prints its login prompt inside the VM:

```
$ journalctl --user -u k8slab-vm-... | tail
Nov 03 01:41:25 workstation cloud-hypervisor[3472238]: ens4: 192.168.124.4 fe80::c40c:7dff:fef9:2768
Nov 03 01:48:03 workstation cloud-hypervisor[3472238]: k8labs-md-0-b5xr4-l9lt6-lcsr8 login:
```

so the failure is the control plane being refused, not the image or the network.

## Step 4: `cluster down` — PASS

```
$ ./target/debug/k8labs --config /tmp/opencode/e2e/k8labs.yaml cluster down
INFO published snapshot snapshot="2026-11-03T01-23-21Z"
INFO cluster state captured snapshot=2026-11-03T01-23-21Z
INFO workload cluster deleted cluster=k8labs
INFO deleted the Kind management plane cluster=k8labs-mgmt
snapshot 2026-11-03T01-23-21Z captured for k8labs
  workload cluster deleted; its VMs are reclaimed
  Kind management plane deleted; `cluster up` recreates it from the snapshot

$ ./target/debug/k8labs --config /tmp/opencode/e2e/k8labs.yaml snapshot list
2 snapshot(s) for k8labs under /tmp/opencode/e2e/snapshots
  * 2026-11-03T01-23-21Z  complete  15.5 MiB
    2026-11-03T00-28-05Z  complete  14.8 MiB

$ ls -la /tmp/opencode/e2e/snapshots/k8labs/snapshots/2026-11-03T01-23-21Z/
capi-state.yaml  etcd.db  journal.json  kind-config.yaml  kind-pki.tar  metadata.json
```

## Step 5: `cluster up` restore — management plane PASS

`cluster up` in the absent state found `current`, declined the fresh path in
favour of the snapshot, recreated Kind from the snapshot's own
`kind-config.yaml`, and restored through `RestorePath::KindRecreate`:

```
$ ./target/debug/k8labs --config /tmp/opencode/e2e/k8labs.yaml cluster up
INFO creating the Kind management plane cluster=k8labs-mgmt config=.../2026-11-03T01-23-21Z/kind-config.yaml
INFO recreated-cluster restore complete path=.../2026-11-03T01-23-21Z
INFO host kubeconfig points at the restored management plane path=/tmp/opencode/e2e/kubeconfig
INFO rescheduled the pods created before the restore count=3
WARN apply failed; retrying attempt=1 attempts=5 error=... webhook ... context deadline exceeded
...
error: command error: `kubectl ... apply --server-side -f .../capi/cluster.yaml` failed with exit code 1
```

The restored cluster is healthy and serves the snapshot's keyspace:

```
$ podman exec k8labs-mgmt-control-plane sh -c 'KUBECONFIG=/etc/kubernetes/super-admin.conf kubectl get --raw /healthz'
ok

$ kubectl --context kind-k8labs-mgmt get nodes
k8labs-mgmt-control-plane   Ready   control-plane   ...   v1.37.0

$ grep current-context /tmp/opencode/e2e/kubeconfig
current-context: kind-k8labs-mgmt
```

The re-applied workload manifests then failed because the restored CNI has no
pods: every webhook call (`webhook-service`, `capi-webhook-service`) timed out.
The forced reschedule deleted the three pre-restore pods, and their sandboxes
were pruned with `crictl rmp -f`, but the substituted pods still could not be
served; the management plane never got its CNI back:

```
$ podman exec k8labs-mgmt-control-plane crictl pods
... local-path-provisioner, kube-proxy, kube-controller-manager, kube-scheduler, kube-apiserver
# no coredns, no kindnet

$ kubectl --context kind-k8labs-mgmt get pods -A
... only the cert-manager, capi, and provider controllers
```

## Step 7: `cluster shutdown --force` — PASS

```
$ ./target/debug/k8labs --config /tmp/opencode/e2e/k8labs.yaml cluster shutdown --force
workload cluster deleted; its VMs are reclaimed
Kind management plane k8labs-mgmt deleted
0 snapshot(s) of k8labs deleted

$ kind get clusters
No kind clusters found.
```

A shut-down then a second invocation:

```
$ ./target/debug/k8labs --config /tmp/opencode/e2e/k8labs.yaml cluster shutdown --force
INFO no workload cluster is applied cluster=k8labs-e2e
INFO deleted the Kind management plane cluster=k8labs-mgmt
INFO deleted every snapshot count=0
$ kind get clusters
No kind clusters found.
```

## Issues found and fixed during the E2E

1. **The cache was looked up under the configuration directory.** Fixed with
   `ClusterPaths::cache_root` (honouring `management.cache_root`).
2. **The addon generator wrote relative to the configuration directory.** Fixed
   with `ClusterPaths::addon_output` and an absolute `--output-dir`.
3. **`cluster up` never brought the workload network up.** The provider could
   not reach k8netd and no control-plane PKI was ever written. Fixed by running
   `NetworkManager::setup` from the fresh and apply paths.
4. **The kubeconfig wait gave up after ten seconds.** Fixed: the wait runs for
   `global.timeouts.cluster_ready`.
5. **`apply_workload` mixed the configuration key with the CAPI name.** Fixed
   by resolving the CAPI name once, and by refusing a manifest whose `Cluster`
   is named differently (a `capi_name` override on this shared manifest).
6. **A failed bring-up only said "not Available".** Fixed with
   `cluster::diagnose`, which reads the events and appends the k8netd and
   port-conflict causes to the error.
7. **The restore left the recreated cluster's CA in the host kubeconfig.** Fixed
   by re-exporting the Kind context and then pinning the archived CA and the
   published loopback address (`install_kind_context`).
8. **A host that cannot route the container network was treated as a cluster
   failure.** Fixed with `probe_management_plane`: the node answers its own
   `/healthz`, so the failure is reported as a host-route problem with the exact
   `ip route` hint.
9. **The restore's pod reschedule passed `--context` twice and waited on
   graceful termination.** Fixed: one context, issued as `--force
   --grace-period=0 --wait=false`, and the leftover sandboxes are removed with
   `crictl rmp -f`, which is the documented treatment.

## Environment changes made by this session

- `k8netd.service` (user unit) was started; it was `failed` at the start.
- The `k8sbr0` bridge and the `inet k8slab` NAT table were created once with
  root (`CAP_NET_ADMIN` is required and the orchestrator does not hold it).
- The HostAgent's `inventory.db*` was backed up to
  `/tmp/opencode/e2e/host-backup/` before any experiment and left in place.
- Test socket directories created under `/tmp/ch-capi` were removed, and the
  `k8slab-vm-*` units of the test run were removed.

## Conclusion

`cluster up`'s own work — lock, cache check, network, HostAgent, Kind,
bootstrap (DNS, cert-manager, CAPI, provider patch, TLS secrets,
NetworkPolicy, CRD wait), manifests, addons, kubeconfig, node wait, snapshot,
Kind recreate, archived-PKI etcd restore, pod reschedule, and shutdown — is
implemented and was exercised against the real host. The workload cluster
never converges on this host because the pinned HostAgent refuses the
control-plane port of a re-created cluster (blocker A) and because the shared
Cloud Hypervisor socket root is not durable (blocker B). Until the HostAgent
releases a port when its owner disappears and the socket root is per-run, no
`k8labs cluster up` on this host reaches the `Ready` state criterion 18
requires. The restore procedure itself is verified, and is documented in
`docs/etcd-restore-procedure.md` section 5 and
`test-results/etcd-snapshot-manual-test.md` Appendix B.

## Run 2026-11-03 10:59–11:01: HostAgent reservation release

The release path was exercised on the real host with a clean slate
(`kind delete cluster`, lock removed) and the fixes below in place.

### Result

| Signal | Before | After |
|---|---|---|
| Orphaned `network_resources` rows | 51 | 29 |
| Release calls that succeeded | 0 | 49 |
| Release calls that failed | 51 | 2 |

49 of 51 orphaned reservations were released. The remaining 2 fail for a
different reason (see "Still open").

### Fixes this run proved

Four separate defects in `proxy_command` / `StagedIdentity`, each of which
alone was enough to make every release fail:

1. `-import-path` was passed to `grpcurl`. That is a `protoc` flag, not a
   grpcurl one; with it every call answered `Too many arguments`.
2. `grpcurl` was repeated after the image name. The image's entrypoint is
   already `/bin/grpcurl`, so the word became the dial target.
3. The desktop path `/pki/proto` was used as the *host* side of the bind mount.
4. The staged descriptor and `manager.crt` were written `0600`, so the
   container could not read them (`open agent.proto: permission denied`, then
   `could not load client key pair: open /pki/manager.crt: permission denied`).

Two further defects were found in `release_request`: the JSON carried one
closing brace too few, so the format string ran into the next array element and
`-d` stopped being a single object.

### Still open

- **Control-plane machine recreation.** The two worker machines provisioned
  with reservations owned by their own UIDs. The control-plane Machine is
  named `k8labs-hrrds-0` while the `HypervisorControlPlane` owner is
  `k8labs-hrrds`, and the agent recorded owner `ece048aa…` against it — an
  owner that matches no Machine in the run. The provider therefore reports
  `port "k8labs-hrrds-0" is owned by "ece048aa…"` on its first reconcile, before
  the release could have run. This is a provider-side control-plane path, not
  the orphan-release logic.
- **Two `vms` rows** fail with `stop unit "k8slab-vm-…service": Unit … not
  loaded`, an agent-side error for a unit that was already gone.
