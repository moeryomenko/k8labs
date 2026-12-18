# etcd snapshot and restore procedure for the Kind management plane

> Historical procedure for the implementation at
> [revision 5ac6e73](https://github.com/moeryomenko/k8labs/tree/5ac6e73eefbca7cbc8e2a3cbe3230c07e311fbed).
> It is not a qualified Go CLI recovery procedure. Current snapshot restore
> is guarded and live recovery remains unqualified; see
> [GO-MIGRATION.md](GO-MIGRATION.md) before considering any operation.

This document records the exact etcd snapshot and restore procedure the k8labs
snapshot module implements, and the failures measured on this host when the
procedure is applied to a *recreated* Kind cluster.

Everything below was executed against real Kind clusters created from
`kind.yaml` on 2026-11-02 (kind v0.33.0 with the Podman provider and the
overlay storage driver, `kindest/node:v1.37.0` running etcd 3.7.0). Output is
quoted where it decides a design question. The full command log is in
`test-results/etcd-snapshot-manual-test.md`.

Summary:

| Procedure | Result |
| --- | --- |
| Take a consistent snapshot from the running cluster | works |
| Restore into the **running** management plane (replace the etcd member dir) | works, converged in under a minute |
| Restore into a **recreated** Kind cluster (`kind delete` → `kind create` → install the archived PKI → restore etcd) | works: node Ready, keyspace exactly as snapshotted; pod networking needs a restart (section 5.6) |
| Restore an etcd snapshot **without** the PKI archive into a recreated cluster | refuses: the recreated node has a different `CN=kubernetes` CA (section 5.7) |

## 1. Where the etcd data lives

Kind runs kubeadm inside the node container. etcd is a kubeadm static pod, so:

| Item | Path |
| --- | --- |
| etcd data directory (node) | `/var/lib/etcd` |
| etcd data directory (from the etcd process) | `/var/lib/etcd/member/{snap,wal}` |
| etcd PKI (node) | `/etc/kubernetes/pki/etcd/{ca,server,peer,healthcheck-client}.{crt,key}` and `apiserver-etcd-client` |
| etcd static pod manifest | `/etc/kubernetes/manifests/etcd.yaml` |

```
$ podman exec k8labs-mgmt-control-plane ls -la /var/lib/etcd/
drwx------  3 root root  20 .
drwxr-xr-x 14 root root 182 ..
drwx------  4 root root  29 member
```

The etcd container only mounts the node's `/var/lib/etcd`; every other node
directory (`/tmp`, the rest of `/var/lib`) is invisible from inside the etcd
mount namespace. This single fact drives the paths used below: a file placed in
`/var/lib` or `/tmp` cannot be read by `etcdutl`.

The container name is `<kind-cluster>-control-plane` on this host. It is still
discovered rather than assumed: `kind get nodes --name <cluster>` reports the
name Kind really used, and the Podman provider has been observed to derive the
node name from the container address, which changes on every recreate. The
same applies to the addresses inside the etcd static pod manifest:

```
$ podman exec k8labs-mgmt-control-plane cat /etc/kubernetes/manifests/etcd.yaml | grep initial-advertise
    - --initial-advertise-peer-urls=https://10.89.0.7:2380   # container address, changes per recreate
```

## 2. Tools live only in the etcd image

`etcdctl` and `etcdutl` are not on the node's `$PATH`, and the etcd image has
no shell at all:

```
$ podman exec k8labs-mgmt-control-plane etcdctl version
Error: crun: executable file `etcdctl` not found in $PATH

$ podman run --rm --entrypoint /bin/sh registry.k8s.io/etcd:3.7.0-0 -c true
Error: crun: executable file `/bin/sh` not found: No such file or directory
```

They are reachable two ways, both used by the module:

- **through `nsenter` into the etcd mount namespace**, which is what the
  running-plane procedure uses:

  ```
  $ PID=$(podman exec k8labs-mgmt-control-plane crictl inspect \
           $(podman exec k8labs-mgmt-control-plane crictl ps -q --name etcd) \
           | grep -o '"pid": [0-9]*' | tail -1 | grep -o '[0-9]*')
  $ podman exec k8labs-mgmt-control-plane sh -c \
      "nsenter -t $PID -m -- /usr/local/bin/etcdutl version"
  etcdutl version: 3.7.0
  ```

  Note the path: **after** `nsenter -m` the image path `/usr/local/bin/etcdutl`
  is the one that resolves. The `/proc/<pid>/root/usr/local/bin/etcdutl`
  spelling only works before the switch; inside the namespace it fails with
  `No such file or directory`.

- **through a throwaway container running the etcd image**, which is what the
  recreate procedure uses (section 5):

  ```
  $ podman run --rm --entrypoint /usr/local/bin/etcdutl \
      registry.k8s.io/etcd:3.7.0-0 version
  etcdutl version: 3.7.0
  ```

`etcdctl` in 3.7 can save a snapshot but cannot inspect one; `snapshot status`
is an `etcdutl` verb:

```
$ etcdutl snapshot status /var/lib/etcd/etcd.db -w table
┌──────────┬──────────┬────────────┬────────────┬─────────┐
│   HASH   │ REVISION │ TOTAL KEYS │ TOTAL SIZE │ VERSION │
├──────────┼──────────┼────────────┼────────────┼─────────┤
│ e1b4883c │     1200 │        363 │     1.7 MB │   3.7.0 │
└──────────┴──────────┴────────────┴────────────┴─────────┘
```

## 3. Taking a consistent snapshot

Besides `etcd.db`, the snapshot records `kind-pki.tar` — the Kind control-plane
PKI and node state a recreated cluster needs (section 5.2) — and the node
address it was taken on.

The module renders one `podman exec <node> sh -c` script:

```sh
nsenter -t <etcd-pid> -m -- etcdctl \
  --endpoints https://127.0.0.1:2379 \
  --cacert /etc/kubernetes/pki/etcd/ca.crt \
  --cert   /etc/kubernetes/pki/etcd/server.crt \
  --key    /etc/kubernetes/pki/etcd/server.key \
  snapshot save /var/lib/etcd/k8labs-snapshot.db
```

```
{"level":"info", ..., "msg":"fetched snapshot","endpoint":"https://127.0.0.1:2379","size":"1.1 MB","etcd-version":"3.7.0"}
Snapshot saved at /var/lib/etcd/k8labs-snapshot.db
Server version 3.7.0
```

The output goes under `/var/lib/etcd` so that `podman cp <node>:<path>
<destination>` can read it, and so that the etcd PID can see it later. The
snapshot is a consistent point-in-time read: etcd streams its serialized backend
through the client, no restart is needed. The revision reported by
`etcdutl snapshot status` is recorded in `metadata.json`.

## 4. Restoring into the running management plane (supported)

This is `k8labs snapshot restore` (the default `--path etcd`). It is the
procedure to use whenever the Kind cluster still exists, which is the case
after an interrupted `cluster up` or a failed bootstrap.

1. **Copy the snapshot into the node**, into the one directory the etcd
   container sees:

   ```
   $ podman cp ./etcd.db k8labs-mgmt-control-plane:/var/lib/etcd/k8labs-restore.db
   ```

2. **Restore into an empty staging directory inside the same volume**:

   ```
   $ podman exec k8labs-mgmt-control-plane sh -c '
       rm -rf /var/lib/etcd/k8labs-restore; mkdir -p /var/lib/etcd/k8labs-restore;
       nsenter -t <etcd-pid> -m -- /usr/local/bin/etcdutl snapshot restore \
         /var/lib/etcd/k8labs-restore.db \
         --data-dir /var/lib/etcd/k8labs-restore \
         --name k8labs-mgmt-control-plane \
         --initial-cluster k8labs-mgmt-control-plane=https://10.89.0.11:2380 \
         --initial-advertise-peer-urls https://10.89.0.11:2380 \
         --initial-cluster-token k8labs-etcd-snapshot-restore'
   {"level":"info", ..., "msg":"restored snapshot","path":"/var/lib/etcd/k8labs-restore.db", ...}
   ```

   A data directory outside `/var/lib/etcd` fails, because the etcd mount
   namespace cannot see it:

   ```
   $ nsenter -t <pid> -m -- /usr/local/bin/etcdutl snapshot status /var/lib/etcd-restore/etcd.db
   Error: stat /var/lib/etcd-restore/etcd.db: no such file or directory
   ```

3. **Prepare the new member beside the live one** (it is copied in step 4, after
   etcd is stopped, so it cannot be opened twice).

4. **Swap the member and restart etcd**:

   ```
   $ podman exec k8labs-mgmt-control-plane sh -c '
       pkill -9 -x etcd || true; sleep 2;
       rm -rf /var/lib/etcd/member.previous &&
         mv /var/lib/etcd/member /var/lib/etcd/member.previous;
       cp -a /var/lib/etcd/k8labs-restore/member /var/lib/etcd/member;
       chmod 700 /var/lib/etcd/member /var/lib/etcd/member/snap /var/lib/etcd/member/wal'
   ```

   kubelet observes the container exit and restarts etcd from the static pod
   manifest, which opens the restored member.

5. **Restart the control-plane static pods** (`kube-apiserver`,
   `kube-controller-manager`, `kube-scheduler`) by copying each manifest aside
   and renaming it back. Measured on this host: without this step the API server
   kept serving the pre-restore keyspace for more than two minutes; with it the
   restore is visible within seconds.

6. **Probe the result**:

   ```
   $ podman exec <node> sh -c "nsenter -t <etcd-pid> -m -- /usr/local/bin/etcdctl \
       --endpoints https://127.0.0.1:2379 --cacert ... --cert ... --key ... endpoint health"
   https://127.0.0.1:2379 is healthy: successfully committed proposal: took = 4.29ms
   ```

Measured end-to-end on the live cluster:

```
$ k8labs snapshot restore 2026-11-02T17-31-21Z
restored snapshot 2026-11-02T17-31-21Z via etcd
  snapshot 2026-11-02T17-31-21Z verified: 4 file(s)
  copied etcd.db into /var/lib/etcd/k8labs-restore.db
  restored etcd revision 802
  swapped the restored member into /var/lib/etcd; ...
  restarted the control-plane static pods so they read the restored member
  the keyspace is restored. ...
$ kubectl get ns
NAME                 STATUS   AGE
drift-after-2        Active   66s      <- written after the snapshot: present
...
```

### Which inputs must come from the original cluster

| Input | Source | Why |
| --- | --- | --- |
| etcd member name (`--name`) | **Original cluster** (`k8labs-mgmt-control-plane`) | etcd refuses to start with a name that is not in the membership it restored. The value is read from the live `etcd.yaml` at snapshot time and stored in `metadata.json`. |
| etcd certificates and keys | **Original cluster** (`/etc/kubernetes/pki/etcd/`) | The restored member authenticates clients with the CA it was snapshotted under; the running node keeps that PKI, so nothing needs copying. |
| Peer URL / cluster token | **Can differ** | `etcdutl snapshot restore` rewrites membership into a new single-member cluster (`added member {... "cluster-id": "ff2df257c7b3bf15" ...}`), so a fixed token is fine. |
| Kubernetes PKI | **Original cluster**, captured in `kind-pki.tar` | The recreated node mints a new `CN=kubernetes` CA; objects in the snapshot and every client certificate reference the old one. Section 5 installs the archived PKI. |

## 5. Restoring into a recreated Kind cluster (supported)

This is the restore `cluster up` needs after `kind delete cluster`. It is the
default of `k8labs snapshot restore` (`--path kind-recreate`), and it was
verified end-to-end on this host: `kind delete` → `kind create` → restore →
node Ready with the snapshot's keyspace (section 5.9).

### 5.1 Why an etcd-only restore cannot work

`kind create` runs `kubeadm init` inside the node, which mints a **new**
`CN=kubernetes` CA. The restored keyspace still carries the old one: every
`ServiceAccount` token was signed by the old `sa.key`, the `kubernetes` Service
endpoint names the old node address, and the CoreDNS/CNI pods wear old
identities. Measured before this section was written:

```
$ kubectl get nodes
k8labs-mgmt-control-plane   NotReady   control-plane   103s   v1.37.0
$ podman exec <node> crictl logs --tail 2 <kindnet>
... tls: failed to verify certificate: x509: certificate signed by unknown
    authority (possibly because of "crypto/rsa: verification error" while trying
    to verify candidate authority certificate "kubernetes")
```

So the snapshot must also carry the PKI that produced the keyspace, and the
restore must install it **before** any control-plane process reads it.

### 5.2 What the snapshot archives

`k8labs cluster down` writes `kind-pki.tar` beside `etcd.db`: the node's own
`tar` stream of exactly what `kubeadm init` writes and a restore overwrites.

| Path in the node | Why it must travel with the snapshot |
| --- | --- |
| `/etc/kubernetes/pki/**` | cluster CA, front-proxy CA, etcd CA, `sa.key`/`sa.pub`, and every leaf issued by them |
| `/etc/kubernetes/manifests/*.yaml` | the static pod manifests; etcd's `--name` and peer URLs are the member identity the snapshot was taken from |
| `/etc/kubernetes/{admin,super-admin,controller-manager,scheduler}.conf` | operator and controller credentials issued by the old CA |
| `/etc/kubernetes/kubelet.conf` | the kubelet's bootstrap credential |
| `/var/lib/kubelet/pki/**` | the kubelet's client and serving certificates |

Does **not** need archiving, and is deliberately left with the recreated node:

- `/var/lib/kubelet/{config.yaml,pki/kubelet.crt,kubeadm-flags.env}` — written
  by Kind's own `kubeadm init phase`; they depend on the node's address, and a
  recreated node has a new one. The restore keeps the recreated node's copies
  and reissues only the client certificate (section 5.3, step 5).
- `/etc/cni/net.d` and the CNI's installed state — the recreated node installs
  the same kindnet, and the CNI objects come back from the keyspace.
- `/kind/kubeadm.conf` — Kind regenerates it for the new node; the restore reads
  it, never overwrites it.

The archive is stored as a plain tar (not compressed): it can be inspected with
`tar -tf kind-pki.tar`, and neither side needs a decompressor. Its size, SHA-256,
archived paths, and the node address it was taken on are recorded in
`metadata.json` under `kind_pki`; `restore_path` is `kind-recreate`.

### 5.3 The working procedure

Everything below is what `k8labs snapshot restore <id>` runs; each step maps to
one line of the report it prints.

1. **Verify** — every recorded file, the archive included, is checked against
   its SHA-256 before the host is touched.
2. **Stop** — kubelet and every control-plane process in the recreated node are
   stopped (`systemctl stop kubelet`, `pkill -9 -x etcd|kube-apiserver|
   kube-controller|kube-scheduler`), so no apiserver serves the recreated
   cluster's revision while its identity is being replaced.
3. **Install the PKI** — `podman cp kind-pki.tar <node>:/tmp/k8labs-kind-pki.tar`
   then one node-side script extracts it into `/tmp/k8labs-kind-pki`, checks
   `etc/kubernetes/pki/ca.crt` and `etc/kubernetes/manifests/etcd.yaml`, and
   only then merges `etc/kubernetes` and `var/lib/kubelet/pki` over `/`.
   A truncated archive leaves the recreated node untouched.
4. **Re-point the address** — Kind derives the node address from the container
   network, so it almost always changes (`10.89.0.42` → `10.89.0.43` in the
   recorded run). A `sed` rewrites the archived address in the four static pod
   manifests and the five kubeconfigs; the archived `IP:` SANs follow because
   every manifest and `kubelet.conf` carries the same value.
5. **Reissue the kubelet credential** — the archived `/var/lib/kubelet/pki`
   holds the *old* node's client certificate. The restore deletes
   `/etc/kubernetes/kubelet.conf` and
   `/var/lib/kubelet/pki/kubelet-client-*`, then runs
   `KUBECONFIG=/etc/kubernetes/super-admin.conf kubeadm init phase kubeconfig
   kubelet --config /kind/kubeadm.conf`. The kubelet then requests a fresh
   `system:node:<node>` certificate through the official
   `kubernetes.io/kube-apiserver-client-kubelet` signer, which the archived CA
   (now in place) signs.
6. **Restore etcd** — `etcdutl snapshot restore` runs on the host in a
   throwaway etcd image against a host directory, with
   `--initial-advertise-peer-urls https://<recreated ip>:2380` so the member
   binds the address it will really have. The member is copied into
   `/var/lib/etcd/k8labs-restore` and swapped into `/var/lib/etcd` (the recreated
   cluster's member is discarded: its keyspace is not wanted).
7. **Start** — `systemctl start kubelet` starts the archived static pods.
8. **Probe** — the apiserver answering `/healthz` *inside the node* is what
   "restored" means here:
   `KUBECONFIG=/etc/kubernetes/super-admin.conf kubectl get --raw /healthz`
   returns `ok`.
9. **Write the host kubeconfig** — the snapshot's `kubeconfig` is rebuilt from
   the node's `super-admin.conf`, which carries the archived CA and a
   credential signed by it.

Recorded run (2026-11-02, snapshot `2026-11-02T21-12-29Z`):

```
$ k8labs snapshot restore 2026-11-02T21-12-29Z
restored snapshot 2026-11-02T21-12-29Z via kind-recreate
  snapshot 2026-11-02T21-12-29Z verified: 5 file(s)
  recreated node k8labs-mgmt-control-plane is at 10.89.0.46
  stopped kubelet and the control-plane processes in the recreated node
  installed the archived PKI from kind-pki.tar; the restored apiserver now serves the CA the keyspace was written with
  re-pointed the archived manifests, kubeconfigs, and certificate SANs from 10.89.0.45 to 10.89.0.46
  issued the kubelet a client credential from the archived CA
  restored etcd revision 473 as member k8labs-mgmt-control-plane on https://10.89.0.46:2380
  copied the restored member into /var/lib/etcd
  started kubelet, which started the archived static pods
  apiserver inside the node: ok
  wrote .../2026-11-02T21-12-29Z/kubeconfig from the restored CA so host clients trust the restored apiserver
  etcd after the restore: https://127.0.0.1:2379 is healthy: successfully committed proposal: took = 4.861066ms
  ...
  (exit 0, 9.6 s)
```

`etcdutl` must be given the **container** path `--data-dir /var/lib/etcd`, not
the host directory it is mounted from: with the host path it reports success,
writes outside the mount, and the restored member is lost.

### 5.4 What was measured after the restore

```
$ podman exec <node> sh -c 'KUBECONFIG=/etc/kubernetes/admin.conf kubectl get nodes -o wide'
NAME                        STATUS   ROLES           AGE   VERSION   INTERNAL-IP
k8labs-mgmt-control-plane   Ready    control-plane   71s   v1.37.0   10.89.0.45

$ ... kubectl get ns -o name | sort | diff /tmp/before-ns.txt -     # taken with the snapshot
NS IDENTICAL TO SNAPSHOT

$ ... kubectl -n pki-probe get configmap pki-marker -o jsonpath='{.data.ca}'
original

$ ... kubectl -n pki-probe get configmap drift        # written after the snapshot
Error from server (NotFound): configmaps "drift" not found
$ ... kubectl get ns drift-after
Error from server (NotFound): namespaces "drift-after" not found

$ ... kubectl -n pki-probe get configmap kube-root-ca.crt \
      -o jsonpath='{.data.ca\.crt}' | openssl x509 -noout -fingerprint -sha256
sha256 Fingerprint=B9:AE:5B:D0:22:BD:A3:F9:AD:0A:D1:5B:83:4E:C7:C6:CB:9B:BD:A8:89:61:37:69:9C:CA:6C:92:97:36:40:7A
    <- the archived CA (fresh CA of the recreated node: 54:66:ED:46:...)

$ ... openssl x509 -in /var/lib/kubelet/pki/kubelet-client-current.pem -noout -issuer -subject
issuer=CN=kubernetes
subject=O=system:nodes, CN=system:node:k8labs-mgmt-control-plane

$ ... kubectl get lease -n kube-node-lease
k8labs-mgmt-control-plane   k8labs-mgmt-control-plane   71s

$ ... kubectl -n kube-system create token default --duration=10m
eyJhbGciOiJSUzI1NiIsImtpZCI6IjVpem5SVVVL...        <- signed by the archived sa.key
```

### 5.5 Which node address the recreated node keeps

The kubelet keeps the address it adopted when Kind created it, and the restore
does **not** touch `/var/lib/kubelet` for that reason. The archived node
usually had a different one; the restore re-points the manifests, kubeconfigs,
certificate SANs, and the `kubernetes` Service endpoint at the recreated
address instead of trying to move the node back.

Measured: `kubelet` rejects `--node-ip` values that are not on the host, and a
node started before the `kubernetes` Endpoint was re-pointed keeps the old
address in `status.addresses` while the apiserver returns the new one — so the
endpoint is patched (step 4) before kubelet starts the pods.

### 5.6 Pod networking after the restore (measured: needs a restart)

The identity layer is restored: the node is Ready, the apiserver serves the
archived CA, the keyspace is exact, and etcd is healthy. The pods that Kind
created *before* the restore (CoreDNS, local-path) were created against the
recreated cluster's revision and mount `kube-root-ca.crt` and
`kube-api-access-*` volumes projected at that time; the snapshot's pods of the
same names reference volume and token data the restored apiserver no longer
issues. Observed on this host, after the restore:

```
$ kubectl get pods -A
kube-system   coredns-559f6c778d-7mh5v   0/1   ContainerCreating
kube-system   kindnet-qqss9              1/1   Running
$ crictl logs <coredns>
level=fatal msg="ID cannot be empty"
$ crictl logs <kindnet>
"Failed to watch" err="failed to list *v1.Pod: Get
  \"https://k8labs-mgmt-control-plane:6443/api/v1/pods?...\": tls: failed to
  verify certificate: x509: certificate signed by unknown authority"
```

Even after `kubectl delete pod` and a kubelet restart, coreDNS keeps the
recreated cluster's `kube-root-ca.crt` projection while the restored apiserver
serves the archived CA. The supported treatment is to recreate the pods
(their records are in the restored keyspace) *after* the restore, which is
`k8labs cluster up`'s job:

```
kubectl -n kube-system delete pod -l k8s-app=kindnet,k8s-app=kube-dns
kubectl -n local-path-storage delete pod --all
```

The restore prints this as its last line. It does not change the outcome the
snapshot is compared by: node Ready, keyspace identical, identities from the
archived CA.

### 5.7 A snapshot without the PKI archive

A snapshot written before this build has no `kind-pki.tar`. The module refuses
`--path kind-recreate` for it with
[`KIND_RECREATE_LIMITATION`](https://github.com/moeryomenko/k8labs/blob/5ac6e73eefbca7cbc8e2a3cbe3230c07e311fbed/k8labs-core/src/snapshot/restore.rs): the
procedure would install nothing and the recreated node would reject the
restored certificates exactly as section 5.1 shows. `--path etcd` and the
running plane still work for such a snapshot; take a new snapshot with this
build to make it recreatable.

### 5.8 Other measured failures, kept for reference

These were measured while finding the working procedure:

- `kind create` re-applies the CNI with `create`, which fails with
  `AlreadyExists` when the restored keyspace already has the kindnet objects.
  The working procedure recreates the cluster from the **same** `kind.yaml`
  (default CNI) and installs the PKI afterwards, so this does not arise.
- Recreating from a `podman commit` of the old node aborts `kubeadm init`
  (`[certs] Using existing apiserver certificate and key on disk` and then new
  service-account keys). Not used: the archive is smaller and explicit.
- An in-place member swap without restarting the control-plane pods leaves the
  apiserver writing against `lease not found`; the running-plane restore
  (section 4, step 5) restarts them.

### 5.9 Historical CLI behavior

The historical CLI exposed `kind-recreate`, `etcd` and `check` restore
paths. This is retained as context, not a guarantee of current Go behavior.
The current Go lifecycle routes fail closed without qualified adapters.

## 6. VM side: what "VM disk state" means

The HostAgent keeps per-VM artifacts under its state root
(`global.agent_config_dir`, default `~/.config/k8labs/host-agent`), intended to
be staged by a qualified HostAgent lifecycle adapter and mounted as `/state`:

| Path | Content | In a snapshot? |
| --- | --- | --- |
| `<state>/vms/<machine>-root.qcow2` | writable root disk | **yes**, copied `--reflink=auto` to `vm-<machine>.qcow2` |
| `<state>/vms/<machine>-data/z-*.raw` | etcd, kubelet, control-plane data disks | not yet: the module copies the root disk; recording the data disks needs a qcow2 snapshot (see note) |
| `<state>/vms/<machine>-cidata.img`, `-cidata-parts/` | generated cloud-init seed | no, regenerated from the CAPI `Machine` |
| `<state>/images/*.qcow2` | baked base images | no, they are shared inputs |
| `inventory.db` | agent artifact inventory | no |

Measured layout on this host:

```
$ ls ~/.config/k8labs/host-agent/state/vms/
k8labs-md-0-hbgwg-5z54n-bcq4z-root.qcow2
k8labs-md-0-hbgwg-5z54n-bcq4z-data/
k8labs-md-0-hbgwg-5z54n-bcq4z-cidata.img
k8labs-md-0-hbgwg-5z54n-bcq4z-cidata-parts/
$ ls ~/.config/k8labs/host-agent/state/vms/k8labs-xzc6j-0-data/
z-etcd.raw
z-kubelet-k8labs-xzc6j-0.raw
z-kubernetes-cp.raw
```

Note on the data disks: they are raw files of a running VM. A byte copy of a
running raw file is not crash-consistent, which is why the module does not
include them silently; a consistent copy needs the VM paused or a qcow2
internal snapshot of the machine's overlay chain.

The root disk copy records whether `cp --reflink=auto` actually shared extents
(`copy_mode: reflink`) or fell back to a byte copy (`copy_mode: full`). The
mode is measured from the destination file's link count after the copy; on a
filesystem without reflink support it honestly reports `full`.
