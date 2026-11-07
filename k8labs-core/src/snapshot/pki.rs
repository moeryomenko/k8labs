//! The Kind control-plane PKI and node state a recreated cluster needs.
//!
//! A recreated Kind node mints a brand-new `CN=kubernetes` CA during
//! `kubeadm init`. The objects in a restored etcd keyspace, the service-account
//! tokens, and every client certificate were issued by the *old* CA, so an
//! etcd-only restore produces a healthy etcd and a control plane nothing can
//! talk to (`x509: certificate signed by unknown authority`). Measured on this
//! host: `test-results/etcd-snapshot-manual-test.md`.
//!
//! The archive this module captures therefore contains exactly what
//! `kubeadm init` writes and a restore overwrites, before any control-plane
//! process reads it:
//!
//! | Path | Why it must travel with the snapshot |
//! | --- | --- |
//! | `/etc/kubernetes/pki/**` | cluster CA, front-proxy CA, etcd CA, `sa.key`/`sa.pub`, and every leaf issued by them |
//! | `/etc/kubernetes/manifests/*.yaml` | the static pod manifests; etcd's `--name`/peer URLs are the member identity the snapshot was taken from |
//! | `/etc/kubernetes/{admin,super-admin,controller-manager,scheduler}.conf` | controller and operator credentials issued by the old CA |
//! | `/etc/kubernetes/kubelet.conf` | the kubelet's bootstrap credential |
//! | `/var/lib/kubelet/pki/**` | the kubelet's client certificate and serving certificate |
//!
//! Only `/etc/kubernetes` and `/var/lib/kubelet/pki` are archived: kubelet and
//! CNI state is valid exactly when its node address is, and Kind mints that
//! configuration for the recreated node. The restore keeps the recreated
//! node's own kubelet configuration (so it reports the address it really has)
//! and reissues just the kubelet client certificate against the archived CA.
//!
//! The archive is one plain `tar` stream, written inside the node and copied
//! out with `podman cp`, so a snapshot can be inspected with `tar -tf` and the
//! restore needs no decompressor. The restore never writes a partial tree: the
//! archive is extracted into a staging directory first, checked for
//! `pki/ca.crt` and the etcd manifest, and only then copied over
//! `/etc/kubernetes`.

use std::path::Path;

use super::etcd::{node_shell_spec, shell_quote};
use crate::error::{Error as K8Error, IoOp};
use crate::exec::CommandSpec;

/// File name of the PKI and node-state archive inside a snapshot directory.
pub const KIND_PKI_FILE: &str = "kind-pki.tar";
/// Compression the archive is written with.
///
/// The name says `tar`, and that is what the file is: the capture writes the
/// node's stream unchanged, so `tar -tf kind-pki.tar` reads a snapshot by hand
/// and the restore needs no decompressor on either side.
pub const KIND_PKI_COMPRESSION: &str = "none";
/// Directory, relative to the node root, holding the control-plane identity.
pub const NODE_KUBERNETES_DIR: &str = "etc/kubernetes";
/// Directory, relative to the node root, holding the kubelet credentials.
pub const NODE_KUBELET_PKI_DIR: &str = "var/lib/kubelet/pki";
/// The two directories, relative to the node root, the archive captures.
pub const ARCHIVED_PATHS: [&str; 2] = [NODE_KUBERNETES_DIR, NODE_KUBELET_PKI_DIR];
/// Absolute path of the cluster CA inside the node.
pub const NODE_CA: &str = "/etc/kubernetes/pki/ca.crt";
/// Absolute path of the etcd CA inside the node.
pub const NODE_ETCD_CA: &str = "/etc/kubernetes/pki/etcd/ca.crt";
/// Where the tar stream is written inside the node during a capture.
pub const NODE_ARCHIVE_PATH: &str = "/tmp/k8labs-kind-pki.tar";
/// Where the archive is staged inside the node before it is extracted.
pub const NODE_DECODED_PATH: &str = "/tmp/k8labs-kind-pki.tar";
/// Inside the node, the directory the archive is extracted into first.
pub const NODE_INSTALL_STAGING: &str = "/tmp/k8labs-kind-pki";
/// Inside the node, the kubeadm configuration Kind generated for the node.
pub const NODE_KUBEADM_CONFIG: &str = "/kind/kubeadm.conf";
/// The cluster-admin kubeconfig the node's tooling talks to the API with.
pub const NODE_SUPER_ADMIN_CONF: &str = "/etc/kubernetes/super-admin.conf";
/// The kubelet kubeconfig Kind's node boots with.
pub const NODE_KUBELET_CONF: &str = "/etc/kubernetes/kubelet.conf";
/// The kubelet PKI directory the client certificate is written to.
pub const NODE_KUBELET_PKI: &str = "/var/lib/kubelet/pki";

/// What a restore must know to put the archived identity in place.
///
/// The address is the only value that legitimately differs between the
/// snapshotted node and the recreated one: Kind derives the pod network from
/// the container address, so a recreated node almost always has a new IPv4
/// address, and the archived manifests, kubeconfigs, and certificates that
/// carry `IP:` SANs must be re-pointed at it.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct KindPkiRestore {
    /// IPv4 address of the node the restore writes into.
    pub node_ip: String,
    /// Address recorded in the archived manifests at snapshot time, when known.
    pub archived_ip: Option<String>,
    /// Name of the node container.
    pub node: String,
}

/// `podman exec <node> sh -c 'tar -C / -cf <path> <dirs>'`: the node writes one
/// tar stream into `<path>`.
///
/// The archive is written inside the node and copied out with `podman cp`, for
/// one reason: a command's standard output is captured and redacted by the
/// runner, and a tar stream is not text. Keeping the bytes in a node file also
/// means a capture that failed inside the node shows up as a missing
/// destination for `podman cp`, which fails loudly.
///
/// `tar` lists the archived entries on its standard output when it writes a
/// file; the listing is what the runner captures and discards.
#[must_use]
pub fn capture_archive_spec(podman: &Path, node: &str, archive: &str) -> CommandSpec {
    let paths = ARCHIVED_PATHS.join(" ");
    node_shell_spec(node, podman, &format!("tar -C / -cf {archive} {paths}"))
}

/// `podman cp <node>:<archive> <destination>`: the archive leaves the node.
#[must_use]
pub fn copy_out_archive_spec(
    podman: &Path,
    node: &str,
    archive: &str,
    destination: &Path,
) -> CommandSpec {
    super::etcd::copy_out_spec(node, podman, archive, destination)
}

/// The node-side script that installs the archive.
///
/// The archive is extracted into [`NODE_INSTALL_STAGING`], checked for the
/// cluster CA and the static pod manifests, and only then copied over
/// `/etc/kubernetes`. A truncated archive therefore leaves the recreated node
/// untouched instead of half-replaced.
///
/// Every merge target is created first: a recreated node has no
/// `/var/lib/kubelet` until `kubeadm init` runs, and it may have no
/// `/etc/kubernetes` at all.
#[must_use]
pub fn install_archive_script() -> String {
    format!(
        "set -e; rm -rf {staging}; mkdir -p {staging}; \
         tar -xf {decoded} -C {staging}; \
         test -f {staging}/{kubernetes}/pki/ca.crt; \
         test -f {staging}/{kubernetes}/manifests/etcd.yaml; \
         mkdir -p /{kubernetes}; \
         (cd {staging}/{kubernetes} && tar -cf - .) | (cd /{kubernetes} && tar --extract --file=- -C .); \
         if [ -d {staging}/{kubelet} ]; then \
           mkdir -p /{kubelet}; \
           (cd {staging}/{kubelet} && tar -cf - .) | (cd /{kubelet} && tar --extract --file=- -C .); \
         fi; \
         rm -rf {staging}",
        decoded = NODE_DECODED_PATH,
        staging = NODE_INSTALL_STAGING,
        kubernetes = NODE_KUBERNETES_DIR,
        kubelet = NODE_KUBELET_PKI_DIR,
    )
}

/// The node-side script that rewrites the archived address to `address`.
///
/// Kind embeds the node address in every static pod manifest and in each
/// kubeconfig it generates, and the kubelet client certificate is valid for
/// the old `IP:` SAN only. Both are re-pointed when the recreated node has a
/// different address from the one the snapshot was taken on.
#[must_use]
pub fn repin_script(archived_ip: &str, address: &str) -> String {
    let sed = format!(
        "sed -i 's/{from}/{to}/g' {}",
        [
            "/etc/kubernetes/manifests/etcd.yaml",
            "/etc/kubernetes/manifests/kube-apiserver.yaml",
            "/etc/kubernetes/manifests/kube-controller-manager.yaml",
            "/etc/kubernetes/manifests/kube-scheduler.yaml",
            "/etc/kubernetes/admin.conf",
            "/etc/kubernetes/super-admin.conf",
            "/etc/kubernetes/controller-manager.conf",
            "/etc/kubernetes/scheduler.conf",
            "/etc/kubernetes/kubelet.conf",
        ]
        .join(" "),
        from = shell_quote(archived_ip),
        to = shell_quote(address),
    );
    format!(
        "set -e; {sed}; {endpoint}",
        endpoint = endpoint_patch_script(address)
    )
}

/// The script that re-points the in-cluster `kubernetes` Service endpoint.
///
/// The Service lives in the restored keyspace and still lists the address the
/// snapshotted node had, while the recreated node answers on its own. Every
/// pod that talks to `https://kubernetes` (kindnet, kube-proxy, CoreDNS) goes
/// through that endpoint, so it must name the recreated node before kubelet
/// starts those pods. The port list is preserved and only the address moves.
#[must_use]
pub fn endpoint_patch_script(address: &str) -> String {
    let subset = format!(
        "{{\"addresses\":[{{\"ip\":\"{address}\"}}],\"ports\":[{{\"name\":\"https\",\"port\":6443,\"protocol\":\"TCP\"}}]}}"
    );
    format!(
        "KUBECONFIG={admin} kubectl --kubeconfig={admin} -n default patch endpoints kubernetes          --type=merge -p {} 2>&1 | tail -1",
        shell_quote(&format!("{{\"subsets\":[{subset}]}}")),
        admin = NODE_SUPER_ADMIN_CONF,
    )
}

/// The node-side script that reissues the kubelet's client certificate.
///
/// The archived `/var/lib/kubelet/pki` holds the *old* node's client
/// certificate. `kubeadm init phase kubeconfig kubelet --config
/// /kind/kubeadm.conf` regenerates only `kubelet.conf`, using the archived CA
/// keys now in place; the first TLS handshake then requests a client
/// certificate for `CN=system:node:<node>` through the official
/// `kubernetes.io/kube-apiserver-client-kubelet` signer, which the archived CA
/// signs. Measured on this host: the node reports `Ready` within 40 s.
#[must_use]
pub fn kubelet_credential_script() -> String {
    format!(
        "set -e; rm -f {kubelet_conf} {pki}/kubelet-client-*; \
         KUBECONFIG={bootstrap} kubeadm init phase kubeconfig kubelet \
         --config {kubeadm} 2>&1 | tail -1",
        bootstrap = NODE_SUPER_ADMIN_CONF,
        kubelet_conf = NODE_KUBELET_CONF,
        pki = NODE_KUBELET_PKI,
        kubeadm = NODE_KUBEADM_CONFIG,
    )
}

/// The node-side script that starts the control plane on the restored state.
///
/// Every control-plane process is stopped before the etcd member is swapped,
/// so no apiserver can serve a revision from the recreated cluster while the
/// archived identity is installed. `systemctl start kubelet` starts the static
/// pods from the archived manifests.
#[must_use]
pub fn stop_control_plane_script() -> String {
    "set -e; systemctl stop kubelet || true; \
     pkill -9 -x etcd || true; pkill -9 -x kube-apiserver || true; \
     pkill -9 -x kube-controller || true; pkill -9 -x kube-scheduler || true; \
     sleep 2"
        .to_string()
}

/// The node-side script that starts kubelet, which starts the static pods.
#[must_use]
pub fn start_control_plane_script() -> String {
    "systemctl start kubelet".to_string()
}

/// `kubectl --kubeconfig <node super-admin kubeconfig> get --raw /healthz` run
/// inside the node, the readiness probe a recreated cluster is judged by.
///
/// The super-admin credential is issued by the archived CA, so the probe is
/// also a check that the restored CA is the one the apiserver serves.
#[must_use]
pub fn api_ready_script() -> String {
    format!(
        "KUBECONFIG={admin} kubectl --kubeconfig={admin} get --raw /healthz",
        admin = NODE_SUPER_ADMIN_CONF
    )
}

/// The node's IPv4 address on `eth0`, as printed by `ip -4 -o addr show`.
///
/// Kind derives the pod network from this address, so every recreated node can
/// be expected to have a different one.
#[must_use]
pub fn parse_node_ip(document: &str) -> Option<String> {
    document.lines().find_map(|line| {
        let fields: Vec<&str> = line.split_whitespace().collect();
        let address = fields.iter().find(|field| field.contains('/'))?;
        let address = address.split('/').next()?;
        let octets: Vec<&str> = address.split('.').collect();
        if octets.len() == 4 && octets.iter().all(|octet| octet.parse::<u8>().is_ok()) {
            Some(address.to_string())
        } else {
            None
        }
    })
}

/// The IPv4 address an archived static pod manifest was written for.
///
/// `kube-apiserver.yaml` carries `--advertise-address=<ip>`; the etcd manifest
/// carries the same address in its peer URL. The first kube-apiserver entry is
/// used because it is the field Kind rewrites on every recreate.
#[must_use]
pub fn parse_archived_ip(document: &str) -> Option<String> {
    document.lines().find_map(|line| {
        let value = line.trim().strip_prefix("- --advertise-address=")?;
        let value = value.trim();
        let octets: Vec<&str> = value.split('.').collect();
        (octets.len() == 4 && octets.iter().all(|octet| octet.parse::<u8>().is_ok()))
            .then(|| value.to_string())
    })
}

/// The material a restore installs, as recorded in `metadata.json`.
#[derive(Debug, Clone, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
#[serde(deny_unknown_fields)]
pub struct KindPkiArchive {
    /// File name of the archive inside the snapshot directory.
    pub file: String,
    /// Node address the archive was taken on.
    pub node_ip: String,
    /// Directories the archive carries, relative to the node root.
    pub paths: Vec<String>,
    /// Size of the archive in bytes.
    pub size: u64,
    /// Lowercase hexadecimal SHA-256 of the archive.
    pub sha256: String,
    /// Compression of the archive: `none` for the plain tar this build writes.
    #[serde(default = "default_compression")]
    pub compression: String,
}

/// The compression recorded by snapshots written before the field existed.
fn default_compression() -> String {
    KIND_PKI_COMPRESSION.to_string()
}

/// Check the host-side archive is not empty.
///
/// A capture that failed inside the node leaves no file or an empty one;
/// refusing it here keeps a
/// broken snapshot from being published.
///
/// # Errors
///
/// Returns [`K8Error::Snapshot`] when the archive is missing or empty.
pub fn check_archive(destination: &Path) -> Result<u64, K8Error> {
    let metadata = std::fs::metadata(destination)
        .map_err(|source| K8Error::io(IoOp::Read, destination, source))?;
    if metadata.len() == 0 {
        return Err(K8Error::Snapshot(format!(
            "the Kind PKI archive at {} is empty; `tar` inside the node wrote nothing",
            destination.display()
        )));
    }
    Ok(metadata.len())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn capture_writes_one_tar_in_the_node_and_copies_it_out() {
        let capture = capture_archive_spec(
            Path::new("podman"),
            "k8labs-mgmt-control-plane",
            NODE_ARCHIVE_PATH,
        );
        assert_eq!(
            capture.argv(),
            vec![
                "podman",
                "exec",
                "k8labs-mgmt-control-plane",
                "sh",
                "-c",
                "tar -C / -cf /tmp/k8labs-kind-pki.tar etc/kubernetes var/lib/kubelet/pki",
            ],
            "the stream stays in a node file; stdout is captured as text"
        );
        let copy = copy_out_archive_spec(
            Path::new("podman"),
            "k8labs-mgmt-control-plane",
            NODE_ARCHIVE_PATH,
            Path::new("/state/kind-pki.tar"),
        );
        assert_eq!(
            copy.argv(),
            vec![
                "podman",
                "cp",
                "k8labs-mgmt-control-plane:/tmp/k8labs-kind-pki.tar",
                "/state/kind-pki.tar",
            ]
        );
    }

    #[test]
    fn install_script_validates_before_replacing() {
        let script = install_archive_script();
        let check = script
            .find("test -f /tmp/k8labs-kind-pki/etc/kubernetes/pki/ca.crt")
            .expect("the CA is checked");
        let replace = script
            .find("(cd /etc/kubernetes && tar --extract --file=- -C .)")
            .expect("the tree is replaced");
        assert!(
            check < replace,
            "the staged tree is checked first: {script}"
        );
        assert!(script.contains("test -f /tmp/k8labs-kind-pki/etc/kubernetes/manifests/etcd.yaml"));
        assert!(script.contains("mkdir -p /var/lib/kubelet/pki"));
        assert!(script.contains("mkdir -p /etc/kubernetes;"));
        assert!(script.contains("(cd /var/lib/kubelet/pki && tar --extract --file=- -C .)"));
        assert!(script.ends_with("rm -rf /tmp/k8labs-kind-pki"));
    }

    #[test]
    fn repin_rewrites_every_carrier_of_the_old_address() {
        let script = repin_script("10.89.0.3", "10.89.0.42");
        assert!(script.starts_with("set -e; sed -i 's/10.89.0.3/10.89.0.42/g'"));
        assert!(script.contains("patch endpoints kubernetes"), "{script}");
        assert!(script.contains("10.89.0.42"), "{script}");
        let endpoint = script
            .split("patch endpoints kubernetes")
            .nth(1)
            .expect("the endpoint is patched");
        assert!(
            !endpoint.contains("10.89.0.3"),
            "the endpoint must not keep the old address: {endpoint}"
        );
        for path in [
            "/etc/kubernetes/manifests/etcd.yaml",
            "/etc/kubernetes/manifests/kube-apiserver.yaml",
            "/etc/kubernetes/manifests/kube-controller-manager.yaml",
            "/etc/kubernetes/manifests/kube-scheduler.yaml",
            "/etc/kubernetes/admin.conf",
            "/etc/kubernetes/super-admin.conf",
            "/etc/kubernetes/controller-manager.conf",
            "/etc/kubernetes/scheduler.conf",
            "/etc/kubernetes/kubelet.conf",
        ] {
            assert!(script.contains(path), "{script} must rewrite {path}");
        }
    }

    #[test]
    fn kubelet_credential_script_runs_kubeadm_against_the_archived_ca() {
        let script = kubelet_credential_script();
        assert!(script
            .contains("rm -f /etc/kubernetes/kubelet.conf /var/lib/kubelet/pki/kubelet-client-*"));
        assert!(script.contains(
            "KUBECONFIG=/etc/kubernetes/super-admin.conf kubeadm init phase kubeconfig kubelet --config /kind/kubeadm.conf"
        ));
    }

    #[test]
    fn control_plane_scripts_stop_and_start_kubelet() {
        let stop = stop_control_plane_script();
        for process in [
            "systemctl stop kubelet",
            "pkill -9 -x etcd",
            "pkill -9 -x kube-apiserver",
            "pkill -9 -x kube-controller",
            "pkill -9 -x kube-scheduler",
        ] {
            assert!(stop.contains(process), "{stop} must stop {process}");
        }
        assert_eq!(start_control_plane_script(), "systemctl start kubelet");
        assert!(api_ready_script().contains("get --raw /healthz"));
    }

    #[test]
    fn node_address_is_read_from_ip_output() {
        let document = "2: eth0@if25: <BROADCAST,MULTICAST,UP,LOWER_UP> mtu 65520 qdisc noqueue\
                        state UP group default qlen 1000\n    \
                        inet 10.89.0.26/24 brd 10.89.0.255 scope global eth0\n";
        assert_eq!(parse_node_ip(document).as_deref(), Some("10.89.0.26"));
        assert_eq!(parse_node_ip("no addresses here"), None);
        assert_eq!(parse_node_ip("inet fc00::1/64"), None);
    }

    #[test]
    fn archived_address_is_read_from_the_apiserver_manifest() {
        let document =
            "    kubeadm.kubernetes.io/kube-apiserver.advertise-address.endpoint: 10.89.0.3:6443\n\
                        - --advertise-address=10.89.0.3\n";
        assert_eq!(parse_archived_ip(document).as_deref(), Some("10.89.0.3"));
        assert_eq!(
            parse_archived_ip("- --advertise-address=not-an-address"),
            None
        );
        assert_eq!(parse_archived_ip("nothing"), None);
    }

    #[test]
    fn empty_archive_is_refused() {
        let directory = tempfile::tempdir().expect("temp dir");
        let path = directory.path().join(KIND_PKI_FILE);
        std::fs::write(&path, b"").expect("empty archive");
        let error = check_archive(&path).expect_err("empty archive refused");
        assert!(error.report().contains("empty"), "{}", error.report());
        std::fs::write(&path, b"bytes").expect("archive");
        assert_eq!(check_archive(&path).expect("archive accepted"), 5);
        let error = check_archive(&directory.path().join("missing")).expect_err("missing");
        assert!(error.report().contains("missing"), "{}", error.report());
    }
}
