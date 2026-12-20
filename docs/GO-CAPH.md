# CAPH HostAgent interoperability check

`tests/caph/run.sh` checks the pinned `cluster-api-hypervisor` v0.3.17
HostAgent gRPC surface against k8labs' `internal/agent.ClientTLS`. It uses the
source archive and SHA-256 recorded in `versions.lock.yaml` (commit
`9633fede2b0f6c5cec40a93f935e9ae823768a99`; archive SHA-256
`160687cc486f37429e7f2e4aa06576fe94f819a5e8446d1735e0c6edb12091b4`).
The Go tools may download dependencies verified against the upstream `go.sum`
before isolation. The test does not modify the repository's Go module.

Requirements are Go, `tar`, `sha256sum`, `cmp`, `unshare`, `ip`, and permission
to create user and network namespaces. Provide the already acquired archive as
an absolute path:

```sh
CAPH_SOURCE_ARCHIVE=/absolute/path/cluster-api-hypervisor-v0.3.17.tar.gz \
  GOMAXPROCS=2 tests/caph/run.sh
```

The script verifies the lock and archive before extracting to a private
temporary directory. It copies the k8labs TLS source byte for byte into that
disposable upstream module, compiles the upstream `internal/agentgrpc.Server`
and `cmd/agent-health`, and runs the test in a new network namespace with only
loopback enabled. Temporary certificates, binaries and extracted sources are
removed when the script exits. Dependency caches remain managed by Go.

The check exercises real gRPC health and capability serialization, a protocol
major mismatch, the upstream health CLI, server-name and CA verification,
client-certificate verification, and the manager SPIFFE authorization rule on
a read-only RPC. The upstream server's capability values are explicit test
fixtures; they do not establish that KVM, Cloud Hypervisor, k8netd or user D-Bus
are available. Health deliberately accepts any trusted client certificate;
the manager SPIFFE rule applies to other RPCs.

`tests/caph/run.sh` also builds the pinned upstream `cmd/agent`
(`hypervisor-agent`) binary. `TestK8labsRealHostAgent` starts that process on
loopback with temporary TLS material, SQLite inventory, an artifact manifest
verified against temporary files, a user D-Bus socket path and a k8netd socket
path. When `/dev/kvm`, the user D-Bus socket and a Cloud Hypervisor path are
available, the test runs the production `k8labs agent health --rpc` CLI against
it. Set `CAPH_REQUIRE_REAL_AGENT=1` to fail instead of skip when those host
prerequisites are missing. This qualifies the real agent process's startup
validation and Health RPC. It does not start a VM, install a systemd unit,
exercise mutation RPCs, or qualify k8netd, a Kind cluster, a manager or
end-to-end provisioning.

## Host setup convergence

`internal/hostagent.HostConvergence` runs network, installation and
authenticated start in order through Reconciler.io. The caller supplies the
reviewed plan digest, exact installation identity, fresh observations and
an exclusive lease held through preparation, execution and any recovery.
Keep the journal in a private directory owned by the caller.

Use `NetworkConvergencePhase` to wire the bridge, NAT and k8netd manager
without forcing replacement of existing network resources.

Use the prepared installation's `ConvergencePhases` to bind the staged
firmware and images, Quadlet, settings and credentials to the start phase.
The host socket directory is configurable. Its path inside the container
is `/tmp/ch-capi`. Start checks the source and generated service that
systemd loaded before restarting it, then waits for authenticated health
within the caller's deadline. A large base image can take time to verify
before the agent starts listening.

Repeat with the same plan, identity and approved credentials. The journal
can verify interrupted intent once its postcondition is observed. An
unresolved effect or a mismatch in previously verified state requires
recovery before further writes. Preserve the journal and capture the
current state before attempting recovery.

## Explicit HostAgent RPC

`k8labs agent health` reports local file and service checks only. To query
HostAgent over its authenticated gRPC API, explicitly run:

```sh
k8labs agent health --rpc --timeout 10
```

This reads the selected configuration and HostAgent `settings.json`, requires
its numeric IPv4 address, `hypervisor-agent` server identity and manager SPIFFE
identity, then connects to port 9444 using `<agent_config_dir>/tls/ca.crt`,
`manager.crt` and `manager.key`. The key must deny group and world access;
symlinked root, TLS directory and input files are rejected. It does not use a
proxy or alternate endpoint.
The RPC is bounded even when `--timeout` is omitted; `--dry-run --rpc` performs
no configuration or credential reads and no connection. `--offline` rejects
the RPC before reading settings or connecting. It rejects a wrong
protocol or node ID, an invalid or non-absolute Cloud Hypervisor path, incompatible k8netd protocol,
or unavailable KVM or user D-Bus capability. The returned Cloud Hypervisor
field is the agent's configured executable path, not a measured version.

The native typed client uses the public `api/agent/v1` package from
`github.com/moeryomenko/cluster-api-hypervisor` v0.3.19. The Go module's
verified origin is commit `5e2a6bc6c0f22727221606782eef1beb936e1bbe` and its
module sum is `h1:W9YOEsVJb/bYWjIS0yKPLKoc7vDW7QBoz1l1E8wy61Q=`. Its
agent API files are byte-identical to the locked v0.3.17 provider source. The downloaded
upstream source contains no LICENSE or COPYING file; no upstream license is
asserted here. `google.golang.org/grpc` is pinned to v1.86.0 and is licensed
under Apache-2.0. The isolated test copies both production TLS and Health files
byte for byte into the pinned upstream tree, then exercises the production
Health method and a compiled `k8labs` CLI against the real upstream gRPC
server using test capabilities. Local status checks staged file hashes at the
time of inspection; they do not fence later replacement or attest to running
HostAgent state.
