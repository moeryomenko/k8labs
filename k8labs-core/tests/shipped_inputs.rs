//! Integration tests that pin the shipped inputs.
//!
//! These read the committed `versions.lock.yaml` and `k8labs.yaml` rather than
//! fixtures, so a lock or configuration edit that breaks the parser fails here
//! before any command reaches a host.

use std::path::{Path, PathBuf};

use k8labs_core::config::{Config, DEFAULT_CONFIG_FILE};
use k8labs_core::lock::{LockFile, LOCK_SCHEMA_VERSION};

fn repository_root() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR"))
        .parent()
        .expect("crate lives inside the workspace")
        .to_path_buf()
}

#[test]
fn shipped_lock_parses_and_keeps_every_structure() {
    let path = repository_root().join("versions.lock.yaml");
    let lock = LockFile::load(&path).expect("committed lock must parse");

    assert_eq!(lock.schema_version, LOCK_SCHEMA_VERSION);
    assert_eq!(lock.source(), path);

    // Top-level version pins the management plane depends on.
    assert_eq!(lock.kubernetes.version, "v1.37.0");
    assert_eq!(lock.kubernetes.cri_o, "v1.37.0");
    assert_eq!(lock.kubernetes.crun, "1.29.1");
    assert_eq!(lock.cluster_api.version, "v1.14.2");
    assert_eq!(lock.cert_manager.version, "v1.21.2");
    assert_eq!(lock.kind.version, "v0.33.0");

    // The provider pin is the one the manager image is patched to.
    assert_eq!(lock.cluster_api_hypervisor.version, "v0.3.17");
    assert_eq!(
        lock.cluster_api_hypervisor.image.reference,
        "ghcr.io/moeryomenko/cluster-api-hypervisor@sha256:1bed4cf9a104e71c26a74fe89aa152fd600b6804f7b3959cf100d0124f079a10"
    );

    // Artifact groups and OCI images are distinct inventories. The three
    // pinned images are the Kind node, the provider, and the release proxy.
    assert_eq!(lock.oci_images.len(), 3);
    let kind_node = lock
        .oci_images
        .iter()
        .find(|image| image.id == "kind-node")
        .expect("kind-node image is locked");
    assert_eq!(kind_node.cache_path, "oci/kind-node");
    assert_eq!(lock.artifacts.len(), 3);
    assert_eq!(lock.guest_upgrade_artifacts.len(), 22);
    assert_eq!(lock.kubernetes_upgrade_matrix.len(), 6);

    // Kernel comparison inputs exist and are complete.
    let comparison = lock
        .kernel_comparison
        .as_ref()
        .expect("kernel comparison is locked");
    assert_eq!(comparison.stock.rpms.len(), 4);
    assert_eq!(comparison.custom.version, "7.3.0-k8labs");
}

#[test]
fn shipped_lock_accepts_a_fresh_parse_of_its_own_bytes() {
    let path = repository_root().join("versions.lock.yaml");
    let text = std::fs::read_to_string(&path).expect("lock is readable");
    let parsed = LockFile::from_yaml_str(&text).expect("lock parses in memory");
    let loaded = LockFile::load(&path).expect("lock loads from disk");
    assert!(loaded.validate().is_empty());
    assert_eq!(
        parsed.canonical_json().expect("canonical json"),
        loaded.canonical_json().expect("canonical json")
    );
}

#[test]
fn shipped_configuration_is_valid_and_matches_the_manifest() {
    let root = repository_root();
    let config = Config::from_yaml_str(
        &std::fs::read_to_string(root.join(DEFAULT_CONFIG_FILE)).expect("configuration readable"),
    )
    .expect("shipped configuration is valid");

    assert!(root.join(&config.management.lock_file).is_file());
    assert!(root.join(&config.management.kind_config).is_file());
    let (name, cluster) = config
        .resolve_cluster(None)
        .expect("default cluster resolves");
    assert_eq!(name, "k8labs");
    assert!(root.join(&cluster.manifest).is_file());
    assert_eq!(cluster.kubernetes_version, "v1.37.0");
    assert_eq!(cluster.network.bridge_name, "k8sbr0");
    assert_eq!(cluster.network.cidr, "192.168.124.0/24");
    assert_eq!(cluster.network.nat_table, "k8slab");
    assert_eq!(cluster.workers.len(), 2);
    assert_eq!(
        cluster
            .workers
            .iter()
            .map(|worker| worker.name.as_str())
            .collect::<Vec<_>>(),
        vec!["md-0", "md-custom"]
    );
}

#[test]
fn canonical_lock_digest_matches_the_python_toolchain() {
    // `python3 scripts/lock.py --lock versions.lock.yaml` prints
    // `lock_sha256=<digest>`. A different digest here would put the Rust cache
    // in a directory the Python tooling never populates, so the expected value
    // comes from that tool rather than from a constant: a lock edit must not
    // fail this test, a divergence between the implementations must.
    use sha2_like::sha256_hex;

    let path = repository_root().join("versions.lock.yaml");
    let lock = LockFile::load(&path).expect("lock loads");
    let canonical = lock.canonical_json().expect("canonical json");

    let output = std::process::Command::new("python3")
        .arg("scripts/lock.py")
        .arg("--lock")
        .arg("versions.lock.yaml")
        .current_dir(repository_root())
        .output();
    let Ok(output) = output else {
        eprintln!("python3 is unavailable; the digest parity check is skipped");
        return;
    };
    assert!(output.status.success(), "scripts/lock.py failed");
    let stdout = String::from_utf8_lossy(&output.stdout);
    let expected = stdout
        .lines()
        .find_map(|line| line.strip_prefix("lock_sha256="))
        .expect("scripts/lock.py prints lock_sha256")
        .trim()
        .to_string();
    assert_eq!(sha256_hex(&canonical), expected);
}

/// Minimal SHA-256 so the test does not add a dependency.
mod sha2_like {
    const K: [u32; 64] = [
        0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4,
        0xab1c5ed5, 0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe,
        0x9bdc06a7, 0xc19bf174, 0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f,
        0x4a7484aa, 0x5cb0a9dc, 0x76f988da, 0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7,
        0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967, 0x27b70a85, 0x2e1b2138, 0x4d2c6dfc,
        0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85, 0xa2bfe8a1, 0xa81a664b,
        0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070, 0x19a4c116,
        0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
        0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7,
        0xc67178f2,
    ];

    pub fn sha256_hex(input: &[u8]) -> String {
        let mut state: [u32; 8] = [
            0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab,
            0x5be0cd19,
        ];
        let mut message = input.to_vec();
        message.push(0x80);
        while message.len() % 64 != 56 {
            message.push(0);
        }
        message.extend_from_slice(&(input.len() as u64 * 8).to_be_bytes());

        for chunk in message.chunks(64) {
            let mut schedule = [0u32; 64];
            for (index, word) in chunk.chunks(4).enumerate() {
                schedule[index] = u32::from_be_bytes([word[0], word[1], word[2], word[3]]);
            }
            for index in 16..64 {
                let s0 = schedule[index - 15].rotate_right(7)
                    ^ schedule[index - 15].rotate_right(18)
                    ^ (schedule[index - 15] >> 3);
                let s1 = schedule[index - 2].rotate_right(17)
                    ^ schedule[index - 2].rotate_right(19)
                    ^ (schedule[index - 2] >> 10);
                schedule[index] = schedule[index - 16]
                    .wrapping_add(s0)
                    .wrapping_add(schedule[index - 7])
                    .wrapping_add(s1);
            }
            let mut working = state;
            for index in 0..64 {
                let s1 = working[4].rotate_right(6)
                    ^ working[4].rotate_right(11)
                    ^ working[4].rotate_right(25);
                let choose = (working[4] & working[5]) ^ (!working[4] & working[6]);
                let temp1 = working[7]
                    .wrapping_add(s1)
                    .wrapping_add(choose)
                    .wrapping_add(K[index])
                    .wrapping_add(schedule[index]);
                let s0 = working[0].rotate_right(2)
                    ^ working[0].rotate_right(13)
                    ^ working[0].rotate_right(22);
                let majority = (working[0] & working[1])
                    ^ (working[0] & working[2])
                    ^ (working[1] & working[2]);
                let temp2 = s0.wrapping_add(majority);
                working[7] = working[6];
                working[6] = working[5];
                working[5] = working[4];
                working[4] = working[3].wrapping_add(temp1);
                working[3] = working[2];
                working[2] = working[1];
                working[1] = working[0];
                working[0] = temp1.wrapping_add(temp2);
            }
            for index in 0..8 {
                state[index] = state[index].wrapping_add(working[index]);
            }
        }
        state.iter().map(|word| format!("{word:08x}")).collect()
    }
}

#[test]
fn configuration_versions_agree_with_the_lock() {
    let root = repository_root();
    let config = Config::from_yaml_str(
        &std::fs::read_to_string(root.join(DEFAULT_CONFIG_FILE)).expect("configuration readable"),
    )
    .expect("shipped configuration is valid");
    let lock = LockFile::load(&root.join("versions.lock.yaml")).expect("lock loads");

    let (_, cluster) = config
        .resolve_cluster(None)
        .expect("default cluster resolves");
    assert_eq!(
        cluster.kubernetes_version, lock.kubernetes.version,
        "the workload Kubernetes version must match the lock"
    );
}
