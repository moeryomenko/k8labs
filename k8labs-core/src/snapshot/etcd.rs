//! The etcd control of the in-place restore run inside the etcd container's
//! mount namespace.
//!
//! `etcdctl` and `etcdutl` ship only in the etcd image, which has no shell.
//! Running a utility over `podman exec <node> <utility>` therefore fails with
//! `executable file not found in $PATH`, and neither `crictl exec` nor
//! `nsenter -t <etcd-pid> -m` preserves enough of the container to keep the
//! binary and the data paths visible. The working form, measured on a live
//! Kind cluster, is the one this module renders:
//!
//! 1. read the etcd container id (`crictl ps -q --name etcd`);
//! 2. read the etcd host pid (`crictl inspect <container>`);
//! 3. run one `podman exec <node> sh -c` script that
//!
//!    - `nsenter -t <pid> -m -- etcdctl … snapshot save <path>` writes the
//!      snapshot into the node filesystem;
//!    - `/proc/<pid>/root/usr/local/bin/etcdutl …` runs the restore utility
//!      from the container image while writing to a node directory.
//!
//! The scripts are pure strings, so a unit test asserts their exact shape while
//! the real invocation is exercised by the manual test recorded in
//! `test-results/etcd-snapshot-manual-test.md`.

use std::ffi::OsString;
use std::path::{Path, PathBuf};

use crate::exec::builders::PodmanBuilder;
use crate::exec::CommandSpec;

/// Shell used inside the node container.
pub const NODE_SHELL: &str = "sh";
/// `etcdutl` path inside the etcd container image, as seen after `nsenter -m`.
pub const ETCD_UTL: &str = "/usr/local/bin/etcdutl";

/// `podman exec <node> crictl ps -q --name etcd`.
#[must_use]
pub fn etcd_container_spec(node: &str, podman: &Path) -> CommandSpec {
    PodmanBuilder::new()
        .program(podman.as_os_str().to_owned())
        .exec(node, ["crictl", "ps", "-q", "--name", "etcd"])
        .spec()
}

/// `podman exec <node> crictl inspect <container>`.
#[must_use]
pub fn etcd_inspect_spec(node: &str, podman: &Path, container: &str) -> CommandSpec {
    PodmanBuilder::new()
        .program(podman.as_os_str().to_owned())
        .exec(node, ["crictl", "inspect", container])
        .spec()
}

/// `podman exec <node> cat /etc/kubernetes/manifests/etcd.yaml`.
#[must_use]
pub fn etcd_manifest_spec(node: &str, podman: &Path) -> CommandSpec {
    PodmanBuilder::new()
        .program(podman.as_os_str().to_owned())
        .exec(node, ["cat", "/etc/kubernetes/manifests/etcd.yaml"])
        .spec()
}

/// `podman exec <node> sh -c <script>`.
#[must_use]
pub fn node_shell_spec(node: &str, podman: &Path, script: &str) -> CommandSpec {
    PodmanBuilder::new()
        .program(podman.as_os_str().to_owned())
        .exec(node, [NODE_SHELL, "-c", script])
        .spec()
}

/// `podman cp <source> <node>:<path>`, the direction that copies a host file
/// into the node.
///
/// The reverse direction is written `<node>:<path> <destination>`, so the
/// container prefix alone does not say which side the node is.
#[must_use]
pub fn copy_into_spec(node: &str, podman: &Path, source: &Path, path: &str) -> CommandSpec {
    PodmanBuilder::new()
        .program(podman.as_os_str().to_owned())
        .command([
            OsString::from("cp"),
            source.as_os_str().to_owned(),
            OsString::from(format!("{node}:{path}")),
        ])
        .spec()
}

/// `podman cp <node>:<path> <destination>`, the direction that copies a file
/// out of the node.
#[must_use]
pub fn copy_out_spec(node: &str, podman: &Path, path: &str, destination: &Path) -> CommandSpec {
    PodmanBuilder::new()
        .program(podman.as_os_str().to_owned())
        .command([
            OsString::from("cp"),
            OsString::from(format!("{node}:{path}")),
            destination.as_os_str().to_owned(),
        ])
        .spec()
}

/// The host pid of the etcd process from `crictl inspect` output.
///
/// `crictl inspect` prints its own container-runtime pid first (always 1
/// inside its namespace) and the host pid last; the last one is the process
/// `nsenter` must target.
#[must_use]
pub fn parse_etcd_pid(document: &str) -> Option<u32> {
    let mut pid = None;
    for (index, _) in document.match_indices("\"pid\":") {
        let rest = &document[index + "\"pid\":".len()..];
        let digits: String = rest
            .trim_start()
            .chars()
            .take_while(char::is_ascii_digit)
            .collect();
        if let Ok(value) = digits.parse::<u32>() {
            pid = Some(value);
        }
    }
    pid
}

/// The etcd client authentication paths inside the Kind node.
///
/// Kind runs kubeadm, so the etcd static pod uses the kubernetes PKI under
/// `/etc/kubernetes/pki/etcd`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct EtcdAuth {
    /// `--endpoints`.
    pub endpoint: String,
    /// `--cacert`.
    pub cacert: String,
    /// `--cert`.
    pub cert: String,
    /// `--key`.
    pub key: String,
}

impl Default for EtcdAuth {
    fn default() -> Self {
        Self {
            endpoint: "https://127.0.0.1:2379".to_string(),
            cacert: "/etc/kubernetes/pki/etcd/ca.crt".to_string(),
            cert: "/etc/kubernetes/pki/etcd/server.crt".to_string(),
            key: "/etc/kubernetes/pki/etcd/server.key".to_string(),
        }
    }
}

impl EtcdAuth {
    /// The flags before the verb, in the order etcdctl expects them.
    #[must_use]
    pub fn flags(&self) -> Vec<String> {
        vec![
            "--endpoints".to_string(),
            self.endpoint.clone(),
            "--cacert".to_string(),
            self.cacert.clone(),
            "--cert".to_string(),
            self.cert.clone(),
            "--key".to_string(),
            self.key.clone(),
        ]
    }
}

/// The script that saves a snapshot inside the etcd mount namespace.
///
/// The output path is in the node filesystem, so the caller copies it out with
/// [`copy_out_spec`] afterwards.
#[must_use]
pub fn snapshot_save_script(etcd_pid: u32, auth: &EtcdAuth, path: &str) -> String {
    format!(
        "nsenter -t {etcd_pid} -m -- etcdctl {} snapshot save {}",
        auth.flags().join(" "),
        shell_quote(path)
    )
}

/// The script that reads the snapshot's revision and size.
///
/// `etcdutl` is used because etcd 3.7 removed `etcdctl snapshot status`; the
/// table is printed with `-w table` so the caller can parse it with
/// [`super::create::parse_status_table`].
#[must_use]
pub fn snapshot_status_script(etcd_pid: u32, path: &str) -> String {
    let _ = etcd_pid;
    format!(
        "nsenter -t {etcd_pid} -m -- {} snapshot status {} -w table",
        ETCD_UTL,
        shell_quote(path)
    )
}

/// The etcd version `snapshot save` reports, for the metadata record.
#[must_use]
pub fn parse_server_version(document: &str) -> Option<String> {
    document.lines().find_map(|line| {
        line.trim()
            .strip_prefix("Server version ")
            .map(str::trim)
            .filter(|version| !version.is_empty())
            .map(str::to_string)
    })
}

/// Quote one argument for `/bin/sh`.
#[must_use]
pub fn shell_quote(argument: &str) -> String {
    if !argument.is_empty()
        && argument
            .bytes()
            .all(|byte| byte.is_ascii_alphanumeric() || b"_-./:=@%+".contains(&byte))
    {
        return argument.to_string();
    }
    format!("'{}'", argument.replace('\'', r"'\''"))
}

/// The `etcdutl` binary as seen through the etcd process's namespace.
///
/// Path of the utility once `nsenter -t <pid> -m` has switched into the etcd
/// container's mount namespace. The `/proc/<pid>/root/...` spelling is only
/// valid *before* that switch, and inside the namespace it does not exist.
#[must_use]
pub fn etcdutl_path(_etcd_pid: u32) -> PathBuf {
    PathBuf::from("/usr/local/bin/etcdutl")
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn container_and_inspect_commands_are_rendered() {
        let spec = etcd_container_spec("node", Path::new("podman"));
        assert_eq!(
            spec.argv(),
            vec!["podman", "exec", "node", "crictl", "ps", "-q", "--name", "etcd"]
        );
        let spec = etcd_inspect_spec("node", Path::new("podman"), "abc");
        assert_eq!(
            spec.argv(),
            vec!["podman", "exec", "node", "crictl", "inspect", "abc"]
        );
    }

    #[test]
    fn copy_directions_are_distinct() {
        let into = copy_into_spec("node", Path::new("podman"), Path::new("/a"), "/b");
        assert_eq!(into.argv(), vec!["podman", "cp", "/a", "node:/b"]);
        let out = copy_out_spec("node", Path::new("podman"), "/b", Path::new("/a"));
        assert_eq!(out.argv(), vec!["podman", "cp", "node:/b", "/a"]);
    }

    #[test]
    fn snapshot_save_runs_inside_the_mount_namespace() {
        let script = snapshot_save_script(695, &EtcdAuth::default(), "/var/lib/etcd/etcd.db");
        assert_eq!(
            script,
            "nsenter -t 695 -m -- etcdctl --endpoints https://127.0.0.1:2379 \
             --cacert /etc/kubernetes/pki/etcd/ca.crt --cert /etc/kubernetes/pki/etcd/server.crt \
             --key /etc/kubernetes/pki/etcd/server.key snapshot save /var/lib/etcd/etcd.db"
        );
    }

    #[test]
    fn quoting_protects_a_path_with_spaces() {
        assert_eq!(shell_quote("/var/lib/x"), "/var/lib/x");
        assert_eq!(shell_quote("/var/lib/a b"), "'/var/lib/a b'");
    }

    #[test]
    fn etcdutl_is_reached_through_the_container_image_path() {
        assert_eq!(etcdutl_path(695), PathBuf::from("/usr/local/bin/etcdutl"));
    }

    #[test]
    fn server_version_is_read_from_the_trailer() {
        assert_eq!(
            parse_server_version("Snapshot saved at /x\nServer version 3.7.0\n").as_deref(),
            Some("3.7.0")
        );
    }
}
