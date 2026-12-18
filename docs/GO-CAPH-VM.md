# Isolated CAPH Cloud Hypervisor smoke

This standalone test exercises the pinned CAPH v0.3.17 `internal/ch` process
manager and API client against a real Cloud Hypervisor process. It is not a
Kubernetes reconciliation test or a production readiness claim. It does not
use a CAPI manager, network interface, guest disk, guest operating system,
cloud-init, QEMU, or an existing VM.

The probe checks process-level VM state, shutdown and owned-process cleanup.
Cloud Hypervisor's state does not prove guest boot or workload readiness. Use
the Cloud Hypervisor-specific firmware image below; inputs with mismatched
hashes are rejected before launch.

Prerequisites are Linux with usable `/dev/kvm`, user, network and PID
namespaces, `unshare`, `timeout`, Python 3 and a local Go toolchain. Supply
these preverified inputs as absolute paths:

- CAPH v0.3.17 source archive SHA256
  `160687cc486f37429e7f2e4aa06576fe94f819a5e8446d1735e0c6edb12091b4`.
- Cloud Hypervisor executable SHA256
  `815d922172aba26f320d1b83f32eff371307bf031b6506f87b98f66824d3ddc0`.
- Cloud Hypervisor EDK II `CLOUDHV.fd` SHA256
  `9fb511fc0dd423d90a79615a90a8ace9b9e078b4a115ea2c459e0ac2f4e60218`.
  The matching CH revision `00f682288` lists SHA1
  `fb2e6834cc482c80a45766f6dcf12474f4fcb74e` in `scripts/test_assets.yaml`;
  its upstream asset is [CLOUDHV.fd](https://github.com/cloud-hypervisor/edk2/releases/download/ch-1e1b96f126/CLOUDHV.fd).

```sh
GOMAXPROCS=2 tests/caphvm/run.sh /absolute/path/caph.tar.gz \
  /absolute/path/cloud-hypervisor /absolute/path/CLOUDHV.fd
```

The script copies each input into a private temporary directory and checks its
SHA256 before extracting only the two required regular source files into an
temporary Go module. It runs the harness in user, network and PID
namespaces under a hard timeout; the PID namespace and timeout contain child
processes if the wrapper dies. The manager owns a private socket directory,
which is never shared with a CAPI manager. The script removes temporary inputs
on exit. No existing module or host network configuration is changed.
