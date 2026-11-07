//! Tests for the in-process CAPI addon generator.
//!
//! The generator replaces `scripts/generate_capi_addons.py`; these tests pin the
//! behaviours the Python implementation guaranteed: canonical keys, base64
//! payloads, first-fit packing, Secret shape, ClusterResourceSet shape, and
//! determinism.

use super::*;

/// Write `files` (name, content) into a fresh addon directory and return it.
fn addon_dir(root: &Path, name: &str, files: &[(&str, &[u8])]) -> PathBuf {
    let directory = root.join(name);
    for (file, content) in files {
        let path = directory.join(file);
        if let Some(parent) = path.parent() {
            std::fs::create_dir_all(parent).expect("create parent");
        }
        std::fs::write(&path, content).expect("write manifest");
    }
    directory
}

/// A repository root holding all three addon trees.
fn repo(root: &Path) -> PathBuf {
    addon_dir(root, "rbac", &[("00-a.yaml", b"kind: ClusterRole\n")]);
    addon_dir(
        root,
        "coredns",
        &[("deployment.yaml", b"kind: Deployment\n")],
    );
    addon_dir(
        root,
        "cilium",
        &[
            ("lb-pool.yaml", b"kind: CiliumLoadBalancerIPPool\n"),
            (
                "install/00-crds/a.yaml",
                b"kind: CustomResourceDefinition\n",
            ),
            ("install/b.yaml", b"kind: DaemonSet\n"),
        ],
    );
    root.to_path_buf()
}

#[test]
fn test_addons_canonical_key_flattens_nested_paths() {
    assert_eq!(
        canonical_key(Path::new("00-kubelet-bootstrap.yaml")),
        "00-kubelet-bootstrap.yaml"
    );
    assert_eq!(
        canonical_key(Path::new("install/00-crds/ciliumnetworkpolicies.yaml")),
        "install--00-crds--ciliumnetworkpolicies.yaml"
    );
}

#[test]
fn test_addons_base64_matches_the_rfc_vectors() {
    // RFC 4648 test vectors, including the padding cases.
    for (input, expected) in [
        ("", ""),
        ("f", "Zg=="),
        ("fo", "Zm8="),
        ("foo", "Zm9v"),
        ("foob", "Zm9vYg=="),
        ("fooba", "Zm9vYmE="),
        ("foobar", "Zm9vYmFy"),
    ] {
        assert_eq!(base64_encode(input.as_bytes()), expected, "input {input:?}");
        assert_eq!(base64_len(input.len()), expected.len(), "len {input:?}");
    }
}

#[test]
fn test_addons_discovery_sorts_by_key_and_respects_recursion() {
    let directory = tempfile::tempdir().expect("temp dir");
    let cilium = addon_dir(
        directory.path(),
        "cilium",
        &[("b.yaml", b"b"), ("a.yaml", b"a"), ("install/z.yaml", b"z")],
    );

    let shallow = discover_manifests(&cilium, false).expect("shallow");
    let keys: Vec<&str> = shallow.iter().map(|entry| entry.key.as_str()).collect();
    assert_eq!(keys, vec!["a.yaml", "b.yaml"]);

    let recursive = discover_manifests(&cilium, true).expect("recursive");
    let keys: Vec<&str> = recursive.iter().map(|entry| entry.key.as_str()).collect();
    assert_eq!(keys, vec!["a.yaml", "b.yaml", "install--z.yaml"]);
}

#[test]
fn test_addons_discovery_rejects_missing_and_empty_trees() {
    let directory = tempfile::tempdir().expect("temp dir");
    let error = discover_manifests(&directory.path().join("absent"), false).expect_err("missing");
    assert!(
        error.report().contains("addon directory not found"),
        "{}",
        error.report()
    );

    std::fs::create_dir_all(directory.path().join("empty")).expect("create");
    std::fs::write(directory.path().join("empty/readme.txt"), b"x").expect("write");
    let error = discover_manifests(&directory.path().join("empty"), false).expect_err("empty");
    assert!(
        error.report().contains("no YAML files found"),
        "{}",
        error.report()
    );
}

#[test]
fn test_addons_split_uses_first_fit_greedy_packing() {
    let entries: Vec<ManifestEntry> = ["a", "b", "c", "d"]
        .iter()
        .map(|key| ManifestEntry {
            key: (*key).to_string(),
            path: PathBuf::from(format!("/{key}.yaml")),
            // 3 bytes -> 4 base64 chars each.
            content: b"abc".to_vec(),
        })
        .collect();

    // A threshold of 8 holds exactly two 4-char payloads per Secret.
    let groups = split_by_size(&entries, "manifests", 8).expect("split");
    let names: Vec<&str> = groups.iter().map(|group| group.name.as_str()).collect();
    assert_eq!(names, vec!["manifests-1", "manifests-2"]);
    let sizes: Vec<usize> = groups.iter().map(SecretGroup::encoded_size).collect();
    assert_eq!(sizes, vec![8, 8]);
    assert_eq!(groups[0].entries.len(), 2);
    assert_eq!(groups[1].entries.len(), 2);
}

#[test]
fn test_addons_split_refuses_a_manifest_that_cannot_fit() {
    let entries = vec![ManifestEntry {
        key: "huge.yaml".to_string(),
        path: PathBuf::from("/huge.yaml"),
        content: vec![b'x'; 100],
    }];
    let error = split_by_size(&entries, "manifests", 8).expect_err("too large");
    assert!(
        error.report().contains("cannot split a single file"),
        "{}",
        error.report()
    );
}

#[test]
fn test_addons_default_threshold_scales_existing_payloads() {
    assert_eq!(default_threshold(&[]), DEFAULT_CILIUM_LIMIT);

    let existing = GeneratedSecret {
        name: "cilium-manifests-1".to_string(),
        data: vec![("a.yaml".to_string(), "x".repeat(1000))],
        namespace: DEFAULT_NAMESPACE.to_string(),
    };
    assert_eq!(default_threshold(&[&existing]), 1100);

    // The derived threshold never exceeds the Secret limit.
    let enormous = GeneratedSecret {
        name: "cilium-manifests-1".to_string(),
        data: vec![("a.yaml".to_string(), "x".repeat(SECRET_LIMIT * 2))],
        namespace: DEFAULT_NAMESPACE.to_string(),
    };
    assert_eq!(
        default_threshold(&[&enormous]),
        SECRET_LIMIT - SECRET_LIMIT_HEADROOM
    );
}

#[test]
fn test_addons_secret_shape_matches_the_python_emitter() {
    let secret = GeneratedSecret {
        name: "rbac-manifests".to_string(),
        data: vec![
            ("00-a.yaml".to_string(), "Zg==".to_string()),
            ("01-b.yaml".to_string(), "Zm8=".to_string()),
        ],
        namespace: DEFAULT_NAMESPACE.to_string(),
    };
    let expected = "\
apiVersion: v1
kind: Secret
metadata:
  name: rbac-manifests
  namespace: default
type: addons.cluster.x-k8s.io/resource-set
data:
  00-a.yaml: Zg==
  01-b.yaml: Zm8=
";
    assert_eq!(serialize_secret(&secret), expected);
}

#[test]
fn test_addons_secret_data_is_sorted_by_key() {
    let group = SecretGroup {
        name: "rbac-manifests".to_string(),
        entries: vec![
            ManifestEntry {
                key: "b.yaml".to_string(),
                path: PathBuf::from("/b.yaml"),
                content: b"b".to_vec(),
            },
            ManifestEntry {
                key: "a.yaml".to_string(),
                path: PathBuf::from("/a.yaml"),
                content: b"a".to_vec(),
            },
        ],
    };
    let secret = assemble_secret(&group, DEFAULT_NAMESPACE);
    let keys: Vec<&str> = secret.data.iter().map(|(key, _)| key.as_str()).collect();
    assert_eq!(keys, vec!["a.yaml", "b.yaml"]);
    assert_eq!(secret.data[0].1, base64_encode(b"a"));
}

#[test]
fn test_addons_crs_manifest_selects_the_cluster_label() {
    let crs = crs_manifest(
        "cilium-crs",
        &[
            "cilium-manifests-1".to_string(),
            "cilium-manifests-2".to_string(),
        ],
        "k8labs",
        DEFAULT_NAMESPACE,
    );
    assert_eq!(crs["apiVersion"], "addons.cluster.x-k8s.io/v1beta2");
    assert_eq!(crs["kind"], "ClusterResourceSet");
    assert_eq!(
        crs["spec"]["clusterSelector"]["matchLabels"]["cluster.x-k8s.io/cluster-name"],
        "k8labs"
    );
    assert_eq!(
        crs["spec"]["resources"]
            .as_array()
            .expect("resources")
            .len(),
        2
    );
    assert_eq!(crs["spec"]["resources"][0]["name"], "cilium-manifests-1");
}

#[test]
fn test_addons_crs_rendering_matches_the_committed_file_shape() {
    let crs = crs_manifest(
        "rbac-crs",
        &["rbac-manifests".to_string()],
        "k8labs",
        "default",
    );
    let expected = "\
apiVersion: addons.cluster.x-k8s.io/v1beta2
kind: ClusterResourceSet
metadata:
  name: rbac-crs
  namespace: default
spec:
  clusterSelector:
    matchLabels:
      cluster.x-k8s.io/cluster-name: k8labs
  resources:
  - kind: Secret
    name: rbac-manifests
";
    assert_eq!(serialize_crs(&crs), expected);
}

#[test]
fn test_addons_generate_writes_every_secret_and_crs() {
    let directory = tempfile::tempdir().expect("temp dir");
    let root = repo(directory.path().join("repo").as_path());
    let output = directory.path().join("out");

    let generated = AddonGenerator::new(&root, &output)
        .generate()
        .expect("generate");

    let names: Vec<&str> = generated
        .addons
        .iter()
        .map(|addon| addon.addon.directory())
        .collect();
    assert_eq!(names, vec!["rbac", "coredns", "cilium"]);

    let written: Vec<String> = generated
        .files()
        .iter()
        .map(|path| path.file_name().unwrap().to_string_lossy().into_owned())
        .collect();
    assert!(
        written.contains(&"rbac-manifests.yaml".to_string()),
        "{written:?}"
    );
    assert!(
        written.contains(&"coredns-manifests.yaml".to_string()),
        "{written:?}"
    );
    assert!(
        written.contains(&"cilium-manifests-1.yaml".to_string()),
        "{written:?}"
    );
    assert!(
        written.contains(&"cilium-crs.yaml".to_string()),
        "{written:?}"
    );

    for path in generated.files() {
        assert!(path.is_file(), "{} was not written", path.display());
        assert!(
            !path.with_extension("yaml.tmp").exists(),
            "temporary left behind"
        );
    }
}

#[test]
fn test_addons_generate_is_deterministic() {
    let directory = tempfile::tempdir().expect("temp dir");
    let root = repo(directory.path().join("repo").as_path());

    let first = AddonGenerator::new(&root, directory.path().join("a"))
        .generate()
        .expect("first");
    let second = AddonGenerator::new(&root, directory.path().join("b"))
        .generate()
        .expect("second");

    for (left, right) in first.files().iter().zip(second.files()) {
        let left = std::fs::read(left).expect("read first");
        let right = std::fs::read(&right).expect("read second");
        assert_eq!(left, right, "output differs between runs");
    }
}

#[test]
fn test_addons_cluster_name_flows_into_the_crs() {
    let directory = tempfile::tempdir().expect("temp dir");
    let root = repo(directory.path().join("repo").as_path());
    let generated = AddonGenerator::new(&root, directory.path().join("out"))
        .with_cluster_name("k8labs-2")
        .generate()
        .expect("generate");

    let crs = std::fs::read_to_string(&generated.addons[0].crs).expect("read crs");
    assert!(
        crs.contains("cluster.x-k8s.io/cluster-name: k8labs-2"),
        "{crs}"
    );
}

#[test]
fn test_addons_tracked_crs_is_only_rewritten_when_it_differs() {
    let directory = tempfile::tempdir().expect("temp dir");
    let root = repo(directory.path().join("repo").as_path());
    let tracked = root.join("capi/addons/rbac-crs.yaml");
    std::fs::create_dir_all(tracked.parent().unwrap()).expect("create");
    std::fs::write(&tracked, "stale: true\n").expect("seed");

    let generator = AddonGenerator::new(&root, directory.path().join("out"));
    let generated = generator.generate().expect("generate");
    let updated = generator.sync_tracked_crs(&generated).expect("sync");
    assert_eq!(updated, vec![tracked.clone()]);

    let rewritten = std::fs::read_to_string(&tracked).expect("read");
    assert!(
        rewritten.contains("kind: ClusterResourceSet"),
        "{rewritten}"
    );

    // A second run finds nothing to change.
    let updated = generator.sync_tracked_crs(&generated).expect("sync again");
    assert!(updated.is_empty(), "{updated:?}");
}
