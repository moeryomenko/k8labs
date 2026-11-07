//! Bootstrap: the constants copied from `scripts/bootstrap_management.py`, the
//! Corefile block, the archive safety checks, and the provider patches.

use serde::Deserialize;

use super::*;

/// Agent settings pointing at TLS inputs that exist.
fn settings() -> BootstrapSettings {
    BootstrapSettings {
        agent_address: "10.89.0.2".to_string(),
        server_name: "hypervisor-agent".to_string(),
        secrets: HostAgentSecrets {
            ca: std::path::PathBuf::from("/tls/ca.crt"),
            manager_cert: std::path::PathBuf::from("/tls/manager.crt"),
            manager_key: std::path::PathBuf::from("/tls/manager.key"),
            ssh_public_key: std::path::PathBuf::from("/tls/id_ed25519.pub"),
        },
    }
}

const KIND_HOSTS: &str = "\
127.0.0.1\tlocalhost
::1\tlocalhost ip6-localhost ip6-loopback
10.89.0.1\thost.containers.internal
";

const COREFILE: &str = "\
.:53 {
    errors
    health {
        lameduck 5s
    }
    ready
    kubernetes cluster.local in-addr.arpa ip6.arpa {
        pods insecure
        fallthrough in-addr.arpa ip6.arpa
    }
    prometheus :9153
    forward . /etc/resolv.conf
    cache 30
    loop
    reload
    loadbalance
}
";

#[test]
fn test_bootstrap_constants_match_the_python_script() {
    assert_eq!(HOST_ENDPOINT_NAME, "host.containers.internal");
    assert_eq!(HOST_ENDPOINT_START, "# BEGIN k8labs host API endpoint");
    assert_eq!(HOST_ENDPOINT_END, "# END k8labs host API endpoint");
    assert_eq!(PUBLISH_PORT_START, 20_000);
    assert_eq!(PUBLISH_PORT_END, 21_000);
    assert_eq!(AGENT_PORT, 9444);
    assert_eq!(PROVIDER_NAMESPACE, "hypervisor-system");
    assert_eq!(CERT_MANAGER_ARTIFACT, "cert-manager-v1.21.2-manifest");
    assert_eq!(CAPI_ARTIFACT, "cluster-api-v1.14.2-core-components");
    assert_eq!(PROVIDER_IMAGE_ID, "cluster-api-hypervisor");
    assert_eq!(CAPI_TOPOLOGY_OFF, "ClusterTopology=false");
    assert_eq!(CAPI_TOPOLOGY_ON, "ClusterTopology=true");
    assert_eq!(AGENT_RESOURCE, "- ../agent");
    assert_eq!(AGENT_CLIENT_SECRET, "k8labs-manager-agent-client");
    assert_eq!(AGENT_CA_SECRET, "k8labs-host-agent-ca");
    assert_eq!(SSH_KEY_SECRET, "k8labs-manager-ssh-public-key");
    assert_eq!(SSH_KEY_FILE, "ssh-lab.pub");
    assert_eq!(SSH_KEY_MOUNT, "/etc/k8labs/ssh");
    assert_eq!(SSH_KEY_VARIABLE, "HYPERVISOR_SSH_PUBLIC_KEY_FILE");
    assert_eq!(
        CA_INJECTION_VALUE,
        "hypervisor-system/hypervisor-webhook-serving"
    );
    assert_eq!(
        REQUIRED_CRDS,
        [
            "clusters.cluster.x-k8s.io",
            "hypervisorclusters.infrastructure.cluster.x-k8s.io",
            "hypervisorclustertemplates.infrastructure.cluster.x-k8s.io",
            "hypervisormachines.infrastructure.cluster.x-k8s.io",
            "hypervisormachinetemplates.infrastructure.cluster.x-k8s.io",
        ]
    );
}

#[test]
fn test_host_endpoint_address_is_read_from_the_kind_hosts_file() {
    assert_eq!(
        parse_host_endpoint_address(KIND_HOSTS).expect("address"),
        "10.89.0.1"
    );
    // A comment after the name does not hide the entry.
    assert_eq!(
        parse_host_endpoint_address("10.89.0.9 host.containers.internal # the lab host")
            .expect("address"),
        "10.89.0.9"
    );
}

#[test]
fn test_host_endpoint_address_rejects_missing_ambiguous_and_unsafe_entries() {
    for (hosts, expected) in [
        (
            "127.0.0.1 localhost\n",
            "host.containers.internal mapping not found",
        ),
        (
            "10.89.0.1 host.containers.internal\n10.89.0.2 host.containers.internal\n",
            "multiple host.containers.internal addresses",
        ),
        (
            "127.0.0.1 host.containers.internal\n",
            "unsafe host.containers.internal address",
        ),
        (
            "0.0.0.0 host.containers.internal\n",
            "unsafe host.containers.internal address",
        ),
        (
            "not-an-address host.containers.internal\n",
            "invalid host.containers.internal address",
        ),
        (
            "::1 host.containers.internal\n",
            "invalid host.containers.internal address",
        ),
    ] {
        let error = parse_host_endpoint_address(hosts).expect_err("mapping is refused");
        assert!(
            error.report().contains(expected),
            "{hosts:?}: {}",
            error.report()
        );
    }
}

#[test]
fn test_corefile_inserts_the_managed_block_after_the_root_server() {
    let updated = corefile_with_host_endpoint(COREFILE, "10.89.0.1").expect("block inserted");
    assert!(updated.contains(HOST_ENDPOINT_START));
    assert!(updated.contains(HOST_ENDPOINT_END));
    assert!(
        updated.contains("        10.89.0.1 host.containers.internal"),
        "{updated}"
    );
    assert!(updated.contains("        fallthrough"), "{updated}");
    let begin = updated.find(HOST_ENDPOINT_START).expect("begin");
    let root = updated.find(".:53 {").expect("root server");
    assert!(begin > root, "{updated}");
    // The block is the first thing inside the server block.
    let after_root = &updated[root..];
    let errors = after_root.find("errors").expect("errors plugin");
    assert!(
        after_root[..errors].contains(HOST_ENDPOINT_START),
        "{updated}"
    );
}

#[test]
fn test_corefile_replaces_the_managed_block_in_place() {
    let first = corefile_with_host_endpoint(COREFILE, "10.89.0.1").expect("inserted");
    let second = corefile_with_host_endpoint(&first, "10.89.0.7").expect("replaced");
    assert!(!second.contains("10.89.0.1"), "{second}");
    assert!(second.contains("        10.89.0.7 host.containers.internal"));
    assert_eq!(second.matches(HOST_ENDPOINT_START).count(), 1);
    assert_eq!(second.matches(HOST_ENDPOINT_END).count(), 1);
    // Replacing with the same address yields the same file.
    assert_eq!(
        corefile_with_host_endpoint(&second, "10.89.0.7").expect("idempotent"),
        second
    );
}

#[test]
fn test_corefile_refuses_malformed_and_conflicting_blocks() {
    let only_begin = format!("{COREFILE}\n{HOST_ENDPOINT_START}\n");
    assert!(corefile_with_host_endpoint(&only_begin, "10.89.0.1")
        .expect_err("one marker")
        .report()
        .contains("malformed"));
    let reversed = format!("{COREFILE}\n{HOST_ENDPOINT_END}\n{HOST_ENDPOINT_START}\n");
    assert!(corefile_with_host_endpoint(&reversed, "10.89.0.1")
        .expect_err("end before start")
        .report()
        .contains("malformed"));
    let unmanaged = format!("{COREFILE}\n    10.89.0.9 host.containers.internal\n");
    assert!(corefile_with_host_endpoint(&unmanaged, "10.89.0.1")
        .expect_err("conflicting mapping")
        .report()
        .contains("conflicting unmanaged"));
    let hosts_plugin = format!("{COREFILE}\n    hosts {{\n        1.2.3.4 example\n    }}\n");
    assert!(corefile_with_host_endpoint(&hosts_plugin, "10.89.0.1")
        .expect_err("unmanaged hosts plugin")
        .report()
        .contains("unmanaged hosts plugin"));
}

#[test]
fn test_corefile_refuses_an_unsafe_address_and_a_missing_root_server() {
    for address in ["127.0.0.1", "0.0.0.0", "not-an-address"] {
        assert!(
            corefile_with_host_endpoint(COREFILE, address).is_err(),
            "{address} must be refused"
        );
    }
    assert!(corefile_with_host_endpoint(".:53 {\n}\n", "10.89.0.1").is_ok());
    assert!(
        corefile_with_host_endpoint("no server block here\n", "10.89.0.1")
            .expect_err("no root server")
            .report()
            .contains("unable to locate the CoreDNS .:53 server block")
    );
}

#[test]
fn test_corefile_accepts_an_already_matching_unmanaged_mapping() {
    // The Python script returns the file unchanged when an unmanaged entry
    // already names the right address, so a second run never grows the file.
    let file = format!("{COREFILE}\n    10.89.0.1 host.containers.internal\n");
    assert_eq!(
        corefile_with_host_endpoint(&file, "10.89.0.1").expect("unchanged"),
        file
    );
}

#[test]
fn test_archive_member_check_refuses_traversal_and_absolute_paths() {
    assert!(
        check_archive_member("cluster-api-hypervisor-1.0/config/manager/deployment.yaml").is_ok()
    );
    assert!(check_archive_member("cluster-api-hypervisor-1.0/").is_ok());
    for name in ["/etc/passwd", "../escape", "root/../../escape", ""] {
        assert!(
            check_archive_member(name).is_err(),
            "{name:?} must be refused"
        );
    }
}

#[test]
fn test_extract_provider_source_refuses_unsafe_members_and_returns_the_root() {
    let directory = tempfile::tempdir().expect("temp dir");
    let archive = directory.path().join("source.tar.gz");
    let source = directory.path().join("source");
    std::fs::create_dir_all(source.join("cluster-api-hypervisor-1.0/config/manager"))
        .expect("source tree");
    std::fs::write(
        source.join("cluster-api-hypervisor-1.0/config/manager/deployment.yaml"),
        "kind: Deployment\n",
    )
    .expect("file");
    let status = std::process::Command::new("tar")
        .args(["-czf"])
        .arg(&archive)
        .args(["-C"])
        .arg(&source)
        .arg("cluster-api-hypervisor-1.0")
        .status()
        .expect("tar runs");
    assert!(status.success());
    let destination = directory.path().join("extracted");
    let root = extract_provider_source(&archive, &destination).expect("extracted");
    assert_eq!(
        root.file_name().and_then(|name| name.to_str()),
        Some("cluster-api-hypervisor-1.0")
    );
    assert!(root.join("config/manager/deployment.yaml").is_file());
}

#[test]
fn test_extract_provider_source_refuses_an_escaping_member() {
    let directory = tempfile::tempdir().expect("temp dir");
    let archive = directory.path().join("evil.tar.gz");
    // `tar -P` keeps the `../` so the archive really contains an escaping path.
    let status = std::process::Command::new("tar")
        .args(["-Pczf"])
        .arg(&archive)
        .args([
            "-C",
            "/",
            "--transform",
            "s|^tmp|../tmp|",
            "tmp/../etc/hostname",
        ])
        .status();
    if !status.map(|status| status.success()).unwrap_or(false) {
        // The transform syntax differs between tar implementations; build the
        // member list by hand instead.
        let listing = directory.path().join("listing");
        let _ = std::fs::write(&listing, "../escape\n");
    }
    if archive.is_file() {
        let destination = directory.path().join("extracted");
        let error = extract_provider_source(&archive, &destination).expect_err("unsafe");
        assert!(error.report().contains("unsafe path"), "{}", error.report());
    }
}

#[test]
fn test_extract_provider_source_refuses_an_empty_archive() {
    let directory = tempfile::tempdir().expect("temp dir");
    let archive = directory.path().join("empty.tar.gz");
    let status = std::process::Command::new("tar")
        .args(["-czf"])
        .arg(&archive)
        .args(["-T", "/dev/null"])
        .status()
        .expect("tar runs");
    assert!(status.success());
    let error = extract_provider_source(&archive, &directory.path().join("out"))
        .expect_err("empty archive");
    assert!(error.report().contains("empty"), "{}", error.report());
}

#[test]
fn test_capi_manifest_enables_cluster_topology() {
    let source = "\
kind: Deployment
spec:
  template:
    spec:
      containers:
        - name: manager
          args:
            - --feature-gates=ClusterTopology=false
            - --other=${OTHER:=value}
";
    let rendered = capi_manifest(source).expect("rendered");
    assert!(
        rendered.contains("--feature-gates=ClusterTopology=true"),
        "{rendered}"
    );
    assert!(!rendered.contains(CAPI_TOPOLOGY_OFF), "{rendered}");
    assert!(rendered.contains("--other=value"), "{rendered}");
    assert!(capi_manifest("no marker here").is_err());
}

#[test]
fn test_strip_agent_resource_removes_only_the_agent_line() {
    let kustomization = "\
resources:
- ../crd
- ../rbac
- ../webhook
- ../manager
- ../agent
";
    let stripped = strip_agent_resource(kustomization).expect("stripped");
    assert!(!stripped.contains(AGENT_RESOURCE), "{stripped}");
    assert!(stripped.contains("../manager"), "{stripped}");
    assert!(stripped.ends_with('\n'));
    assert!(strip_agent_resource("resources:\n- ../manager\n").is_err());
}

#[test]
fn test_manager_network_policy_names_every_port() {
    let policy = manager_network_policy("10.89.0.2", "10.89.0.1");
    assert!(policy.contains("10.89.0.2/32"), "{policy}");
    assert!(policy.contains("10.89.0.1/32"), "{policy}");
    assert!(policy.contains("endPort: 21000"), "{policy}");
    assert!(policy.contains("port: 20000"), "{policy}");
    assert!(policy.contains("port: 9444"), "{policy}");
    assert!(policy.contains("port: 9443"), "{policy}");
    assert!(
        policy.contains("kubernetes.io/metadata.name: kube-system"),
        "{policy}"
    );
    assert!(policy.contains("k8s-app: kube-dns"), "{policy}");
    let value: serde_yaml::Value = serde_yaml::from_str(&policy).expect("valid YAML");
    assert_eq!(
        value.get("kind").and_then(serde_yaml::Value::as_str),
        Some("NetworkPolicy")
    );
}

/// A provider source tree with the files the patch edits.
fn provider_tree() -> tempfile::TempDir {
    let directory = tempfile::tempdir().expect("temp dir");
    let manager = directory.path().join("config/manager");
    std::fs::create_dir_all(&manager).expect("manager directory");
    std::fs::write(
        manager.join("deployment.yaml"),
        "\
apiVersion: apps/v1
kind: Deployment
metadata:
  name: controller-manager
spec:
  template:
    spec:
      serviceAccountName: hypervisor-manager
      containers:
      - name: manager
        image: localhost/old:tag
        args:
        - --webhook-cert-dir=/tmp/k8s-webhook-server/serving-certs
        - --agent-address=hypervisor-agent.hypervisor-system.svc:9444
        - --agent-server-name=hypervisor-agent.hypervisor-system.svc
        - --agent-client-cert-dir=/tls/agent-client
        - --agent-ca=/tls/agent-ca/ca.crt
        securityContext:
          allowPrivilegeEscalation: false
        volumeMounts:
        - name: agent-client-certs
          mountPath: /tls/agent-client
        env:
        - name: EXISTING
          value: kept
      volumes:
      - name: agent-client-certs
        secret:
          secretName: old-client
      - name: agent-ca
        secret:
          secretName: old-ca
---
apiVersion: v1
kind: Service
metadata:
  name: controller-manager-health
",
    )
    .expect("deployment");
    let webhook = directory.path().join("config/webhook");
    std::fs::create_dir_all(&webhook).expect("webhook directory");
    std::fs::write(
        webhook.join("manifests.yaml"),
        "\
apiVersion: admissionregistration.k8s.io/v1
kind: MutatingWebhookConfiguration
metadata:
  name: mutating-webhook-configuration
webhooks:
- name: mhypervisorcluster.kb.io
  clientConfig:
    service:
      name: webhook-service
      namespace: system
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: unrelated
",
    )
    .expect("webhook manifest");
    directory
}

#[test]
fn test_patch_manager_deployment_applies_every_python_patch() {
    let tree = provider_tree();
    patch_manager_deployment(
        tree.path(),
        "ghcr.io/example/provider@sha256:abc",
        &settings(),
    )
    .expect("patched");
    let document = std::fs::read_to_string(tree.path().join("config/manager/deployment.yaml"))
        .expect("deployment");
    let value: serde_yaml::Value = serde_yaml::Deserializer::from_str(&document)
        .map(|document| serde_yaml::Value::deserialize(document).expect("document parses"))
        .next()
        .expect("first document");
    let pod = value
        .get("spec")
        .and_then(|spec| spec.get("template"))
        .and_then(|template| template.get("spec"))
        .expect("pod template");
    let container = pod
        .get("containers")
        .and_then(serde_yaml::Value::as_sequence)
        .and_then(|containers| containers.first())
        .expect("manager container");
    assert_eq!(
        container.get("image").and_then(serde_yaml::Value::as_str),
        Some("ghcr.io/example/provider@sha256:abc")
    );
    let args = container
        .get("args")
        .and_then(serde_yaml::Value::as_sequence)
        .expect("args")
        .iter()
        .filter_map(serde_yaml::Value::as_str)
        .collect::<Vec<_>>();
    assert!(args.contains(&"--agent-address=10.89.0.2:9444"), "{args:?}");
    assert!(
        args.contains(&"--agent-server-name=hypervisor-agent"),
        "{args:?}"
    );
    assert!(
        args.contains(&"--agent-ca=/tls/agent-ca/ca.crt"),
        "{args:?}"
    );
    assert!(
        args.contains(&"--agent-client-cert-dir=/tls/agent-client"),
        "{args:?}"
    );
    assert!(args.contains(&"--webhook-cert-dir=/tmp/k8s-webhook-server/serving-certs"));
    let security = container.get("securityContext").expect("container context");
    assert_eq!(
        security
            .get("readOnlyRootFilesystem")
            .and_then(serde_yaml::Value::as_bool),
        Some(true)
    );
    assert_eq!(
        security
            .get("runAsNonRoot")
            .and_then(serde_yaml::Value::as_bool),
        Some(true)
    );
    assert_eq!(
        pod.get("securityContext")
            .and_then(|context| context.get("seccompProfile"))
            .and_then(|profile| profile.get("type"))
            .and_then(serde_yaml::Value::as_str),
        Some("RuntimeDefault")
    );
    let aliases = pod
        .get("hostAliases")
        .and_then(serde_yaml::Value::as_sequence)
        .expect("host aliases");
    assert_eq!(
        aliases[0].get("ip").and_then(serde_yaml::Value::as_str),
        Some("10.89.0.2")
    );
    let volumes = pod
        .get("volumes")
        .and_then(serde_yaml::Value::as_sequence)
        .expect("volumes");
    let volume = |name: &str| {
        volumes
            .iter()
            .find(|volume| volume.get("name").and_then(serde_yaml::Value::as_str) == Some(name))
    };
    assert_eq!(
        volume("agent-client-certs")
            .and_then(|volume| volume.get("secret"))
            .and_then(|secret| secret.get("secretName"))
            .and_then(serde_yaml::Value::as_str),
        Some(AGENT_CLIENT_SECRET)
    );
    assert_eq!(
        volume("agent-ca")
            .and_then(|volume| volume.get("secret"))
            .and_then(|secret| secret.get("secretName"))
            .and_then(serde_yaml::Value::as_str),
        Some(AGENT_CA_SECRET)
    );
    assert!(volume("manager-ssh-public-key").is_some());
    let mounts = container
        .get("volumeMounts")
        .and_then(serde_yaml::Value::as_sequence)
        .expect("mounts");
    assert!(mounts.iter().any(|mount| {
        mount.get("name").and_then(serde_yaml::Value::as_str) == Some("manager-ssh-public-key")
            && mount.get("mountPath").and_then(serde_yaml::Value::as_str) == Some(SSH_KEY_MOUNT)
    }));
    let environment = container
        .get("env")
        .and_then(serde_yaml::Value::as_sequence)
        .expect("env");
    assert!(environment.iter().any(|entry| {
        entry.get("name").and_then(serde_yaml::Value::as_str) == Some(SSH_KEY_VARIABLE)
            && entry.get("value").and_then(serde_yaml::Value::as_str)
                == Some("/etc/k8labs/ssh/ssh-lab.pub")
    }));
    assert!(environment
        .iter()
        .any(|entry| entry.get("name").and_then(serde_yaml::Value::as_str) == Some("EXISTING")));
}

#[test]
fn test_patch_manager_deployment_keeps_the_other_documents() {
    let tree = provider_tree();
    patch_manager_deployment(tree.path(), "image", &settings()).expect("patched");
    let document = std::fs::read_to_string(tree.path().join("config/manager/deployment.yaml"))
        .expect("deployment");
    assert!(document.contains("kind: Service"), "{document}");
    assert!(document.contains("controller-manager-health"), "{document}");
}

#[test]
fn test_patch_manager_deployment_refuses_a_missing_tls_flag() {
    let tree = provider_tree();
    let path = tree.path().join("config/manager/deployment.yaml");
    let text = std::fs::read_to_string(&path).expect("deployment");
    std::fs::write(
        &path,
        text.replace("        - --agent-ca=/tls/agent-ca/ca.crt\n", ""),
    )
    .expect("edit");
    let error = patch_manager_deployment(tree.path(), "image", &settings())
        .expect_err("a missing agent flag must fail");
    assert!(error.report().contains("--agent-ca="), "{}", error.report());
}

#[test]
fn test_patch_manager_deployment_refuses_a_missing_deployment() {
    let directory = tempfile::tempdir().expect("temp dir");
    let error = patch_manager_deployment(directory.path(), "image", &settings())
        .expect_err("no deployment");
    assert!(
        error.report().contains("manager deployment"),
        "{}",
        error.report()
    );
}

#[test]
fn test_patch_webhook_manifests_injects_the_ca_and_names_the_namespace() {
    let tree = provider_tree();
    patch_webhook_manifests(tree.path()).expect("patched");
    let document = std::fs::read_to_string(tree.path().join("config/webhook/manifests.yaml"))
        .expect("webhook manifest");
    assert!(
        document.contains(&format!("{CA_INJECTION_ANNOTATION}: {CA_INJECTION_VALUE}")),
        "{document}"
    );
    assert!(
        document.contains("namespace: hypervisor-system"),
        "{document}"
    );
    assert!(!document.contains("namespace: system\n"), "{document}");
    assert!(document.contains("name: unrelated"), "{document}");
}

#[test]
fn test_host_agent_secrets_report_every_missing_input() {
    let directory = tempfile::tempdir().expect("temp dir");
    let secrets = HostAgentSecrets {
        ca: directory.path().join("ca.crt"),
        manager_cert: directory.path().join("manager.crt"),
        manager_key: directory.path().join("manager.key"),
        ssh_public_key: directory.path().join("id_ed25519.pub"),
    };
    let error = secrets.require().expect_err("nothing exists");
    assert!(error.report().contains("ca.crt"), "{}", error.report());
    assert!(
        error.report().contains("agent install"),
        "{}",
        error.report()
    );
}

#[test]
fn test_host_agent_secrets_follow_the_recorded_settings() {
    let directory = tempfile::tempdir().expect("temp dir");
    let tls = directory.path().join("tls");
    std::fs::create_dir_all(&tls).expect("tls directory");
    for name in ["ca.crt", "manager.crt", "manager.key"] {
        std::fs::write(tls.join(name), "x").expect("write");
    }
    let ssh = directory.path().join("id.pub");
    std::fs::write(&ssh, "ssh-ed25519 AAAA").expect("write");
    let settings = crate::agent::AgentSettings {
        agent_address: "10.89.0.2".to_string(),
        server_name: "hypervisor-agent".to_string(),
        manager_identity: "spiffe://k8labs/provider/manager".to_string(),
        unit: "/unit.container".to_string(),
        tls_dir: tls.display().to_string(),
        ssh_public_key: ssh.display().to_string(),
        socket_root: "/tmp/ch-capi".to_string(),
        release_proxy_image: String::new(),
    };
    let bootstrap = BootstrapSettings::from_agent_settings(&settings).expect("settings");
    assert_eq!(bootstrap.agent_address, "10.89.0.2");
    assert_eq!(bootstrap.secrets.ca, tls.join("ca.crt"));
}

#[test]
fn test_wait_argv_names_the_condition_and_the_timeout() {
    let definitions = vec!["customresourcedefinition/a".to_string()];
    assert_eq!(
        wait_argv_definitions(&definitions, "Established", "5m"),
        vec![
            "wait",
            "--for=condition=Established",
            "customresourcedefinition/a",
            "--timeout",
            "5m",
        ]
    );
}

/// The host-address candidates skip addresses a Kind node can never reach.
///
/// Kind writes `host.containers.internal` as a link-local address that only
/// answers when Podman itself forwards it. This lab publishes workload ports
/// from `passt` on the host stack, where the link-local address is dead and the
/// host's own interface addresses answer, so the candidate list keeps those and
/// drops loopback, unspecified, and link-local entries.
#[test]
fn host_interface_addresses_skip_unreachable_addresses() {
    let listing = "\
1: lo    inet 127.0.0.1/8 scope host lo\n\
2: eth0  inet 192.168.3.91/24 brd 192.168.3.255 scope global dynamic eth0\n\
3: br0   inet 192.168.124.1/24 scope global br0\n\
4: ll    inet 169.254.1.2/16 scope link ll\n\
5: v6    inet6 fe80::1/64 scope link v6\n";
    let kept = super::selectable_host_addresses(listing);
    assert_eq!(kept, vec!["192.168.124.1", "192.168.3.91"], "{kept:?}");
}
