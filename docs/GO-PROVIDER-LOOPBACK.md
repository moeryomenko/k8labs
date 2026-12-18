# Provider loopback workaround

`provider-loopback-forward` reproduces the pinned provider's loopback workaround
using an explicitly selected management context, namespaces and Deployment.
It reads published ports from exactly one HypervisorMachine. Supply an approved
immutable `docker.io/alpine/socat@sha256:<digest>` image; there is no mutable
`latest` fallback. Obtain and verify that image through your normal image
approval and cache process before using this tool.

A read-only plan is available with:

```sh
go run ./cmd/provider-loopback-forward --context kind-k8labs-mgmt \
  --namespace hypervisor-system --deployment controller-manager \
  --cluster-namespace default --sidecar-image docker.io/alpine/socat@sha256:... \
  --dry-run
```

Replace `...` with the full approved lowercase 64-digit SHA-256 digest. The
command reads the specified API even in dry-run mode. A Deployment patch and
rollout additionally require `--confirm-apply`. This workaround is not an
identity or cluster authorization check; select the target deliberately. The
Go tests use injected fake clients and do not patch a live cluster.
