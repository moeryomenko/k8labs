//! The HostAgent reservation release: the request shape the agent accepts, and
//! the inventory reads that decide what is stale.

use super::*;

fn owner(uid: &str, name: &str) -> MachineOwner {
    MachineOwner {
        name: name.to_string(),
        uid: uid.to_string(),
    }
}

#[test]
fn release_request_carries_the_recorded_owner() {
    let request = release_request(&owner("ac0b56db-8eb1", "k8labs-p9f44-0"));
    assert!(request.contains("\"uid\":\"ac0b56db-8eb1\""), "{request}");
    assert!(
        request.contains("\"installationId\":\"agent\""),
        "{request}"
    );
    assert!(
        request.contains("\"idempotencyKey\":\"ac0b56db-8eb1-delete-vm-1\""),
        "{request}"
    );
    assert!(request.contains("\"retainDisk\":false"), "{request}");
}

/// The agent replays a stored result for a key it has already seen, so a retry
/// has to arrive under a different key or it changes nothing.
#[test]
fn a_retry_uses_a_fresh_idempotency_key() {
    let target = owner("ac0b56db-8eb1", "k8labs-p9f44-0");
    let first = release_request(&target);
    let retry = release_request_with_key(&target, "ac0b56db-8eb1-release-42");
    assert!(retry.contains("\"idempotencyKey\":\"ac0b56db-8eb1-release-42\""));
    assert_ne!(first, retry, "the retry must not reuse the first key");
    assert!(
        retry.contains("\"uid\":\"ac0b56db-8eb1\""),
        "the retry still names the same owner: {retry}"
    );
}

#[test]
fn inventory_path_sits_below_the_agent_state_directory() {
    let root = Path::new("/config/k8labs/host-agent");
    assert_eq!(
        inventory_path(root),
        Path::new("/config/k8labs/host-agent/state/inventory.db")
    );
}

#[test]
fn a_missing_inventory_reads_as_no_reservations() {
    let directory = tempfile::tempdir().expect("temp dir");
    let missing = directory.path().join("absent.db");
    assert_eq!(
        recorded_reservations(&missing, "k8labs").expect("missing inventory"),
        Vec::new()
    );
    assert_eq!(rows_for(&missing, "k8labs", "uid"), 0);
}

/// The descriptor is mounted from the staged host directory, not from the
/// in-container path of the same name.
///
/// `podman run` resolves a `-v` source on the host, so mounting `/pki/proto`
/// as the source failed with `statfs /pki/proto: no such file or directory`
/// and every release was refused.
#[test]
fn the_proto_mount_source_is_a_host_directory() {
    let directory = tempfile::tempdir().expect("temp dir");
    let argv = proxy_command(
        directory.path(),
        "{}",
        DELETE_VM,
        "docker.io/fullstorydev/grpcurl@sha256:00",
    )
    .expect("argv");
    let mount = argv
        .windows(2)
        .find(|pair| pair[0] == "--volume" && pair[1].ends_with(&format!("{PROTO_DIR}:ro")))
        .map(|pair| pair[1].clone())
        .expect("the descriptor is mounted");
    let source = mount
        .trim_end_matches(&format!("{PROTO_DIR}:ro"))
        .trim_end_matches(':')
        .to_string();
    assert_eq!(
        source,
        directory.path().join(PROTO_STAGING).display().to_string(),
        "the mount source must be the staged host directory: {mount}"
    );
    assert!(
        !source.starts_with(PROTO_DIR),
        "the mount source must not be the in-container path: {mount}"
    );
    assert!(
        directory
            .path()
            .join(PROTO_STAGING)
            .join(PROTO_FILE)
            .is_file(),
        "the descriptor is staged under the source"
    );
}

/// `grpcurl` must not be repeated on the command line, and the descriptor must
/// be named relative to a working directory inside its mount.
///
/// The image's entrypoint is already `/bin/grpcurl`, so a bare `grpcurl`
/// argument became the dial target. And grpcurl has no `-import-path` (that is
/// a `protoc` flag): with an absolute `-proto` it demands an import path it
/// cannot honour, and with `-import-path` supplied it rejects the whole argv as
/// `Too many arguments`.
#[test]
fn grpcurl_is_not_repeated_and_the_proto_is_relative() {
    let directory = tempfile::tempdir().expect("temp dir");
    let image = "docker.io/fullstorydev/grpcurl@sha256:00";
    let argv = proxy_command(directory.path(), "{}", DELETE_VM, image).expect("argv");
    let image_index = argv.iter().position(|item| item == image).expect("image");

    assert!(
        !argv.iter().any(|item| item == "grpcurl"),
        "the entrypoint must not be repeated: {argv:?}"
    );
    assert!(
        !argv.iter().any(|item| item == "-import-path"),
        "grpcurl does not implement -import-path: {argv:?}"
    );

    let proto_index = argv
        .iter()
        .position(|item| item == "-proto")
        .expect("-proto");
    assert_eq!(
        argv.get(proto_index + 1).map(String::as_str),
        Some(PROTO_FILE),
        "the descriptor is named relative to the working directory: {argv:?}"
    );
    let workdir_index = argv
        .iter()
        .position(|item| item == "--workdir")
        .expect("--workdir");
    assert_eq!(
        argv.get(workdir_index + 1).map(String::as_str),
        Some(PROTO_DIR),
        "the working directory is the descriptor's mount: {argv:?}"
    );
    assert!(
        workdir_index < image_index,
        "--workdir is a podman flag and must precede the image: {argv:?}"
    );
}

/// The descriptor is readable by the container, which runs as another user.
///
/// Staged `0600` like a key, grpcurl could not open it and every release failed
/// with `open agent.proto: permission denied`; the descriptor is a schema, not
/// a secret.
#[test]
fn the_staged_proto_is_readable_by_the_container() {
    use std::os::unix::fs::PermissionsExt as _;

    let directory = tempfile::tempdir().expect("temp dir");
    proxy_command(
        directory.path(),
        "{}",
        DELETE_VM,
        "docker.io/fullstorydev/grpcurl@sha256:00",
    )
    .expect("argv");
    let staged = directory.path().join(PROTO_STAGING).join(PROTO_FILE);
    let mode = std::fs::metadata(&staged)
        .expect("staged descriptor")
        .permissions()
        .mode()
        & 0o777;
    assert_eq!(mode, 0o644, "grpcurl must be able to read the descriptor");
}

/// Every staged file the container mounts is world-readable.
///
/// `write_private` was applied to `manager.crt` too, and the proxy answered
/// `could not load client key pair: open /pki/manager.crt: permission denied`.
/// None of these files is secret: the certificate and CA are public, and the
/// key lives in a `0700` directory that is removed when the call ends.
#[test]
fn the_staged_identity_is_readable_by_the_container() {
    use std::os::unix::fs::PermissionsExt as _;

    let staged = StagedIdentity::create().expect("staging directory");
    let directory = staged.directory();
    for name in ["manager.crt", "manager.key", "ca.crt"] {
        let path = directory.join(name);
        write_public(&path, b"staged").expect("staged");
        let mode = std::fs::metadata(&path)
            .expect("metadata")
            .permissions()
            .mode()
            & 0o777;
        assert_eq!(mode, 0o644, "{name} must be readable by the container");
    }
    let directory_mode = std::fs::metadata(directory)
        .expect("metadata")
        .permissions()
        .mode()
        & 0o777;
    assert_eq!(
        directory_mode, 0o700,
        "the staging directory stays private to this user"
    );
}

/// The `-d` payload is the object alone, with no argument glued to it.
///
/// The request used to be built with one closing brace too few, so the format
/// string ran into the next array element and `-d` became
/// `"{"mutation":...}}"10.89.0.2:9444`. grpcurl reported
/// `invalid character '}' looking for beginning of value`, which names the JSON
/// and not the real problem.
#[test]
fn the_request_argument_is_exactly_one_json_object() {
    let directory = tempfile::tempdir().expect("temp dir");
    let request = release_request(&owner(
        "227ee677-ee4e-47af-9ba1-8e1545926a54",
        "k8labs-9jr4x-0",
    ));
    let argv = proxy_command(
        directory.path(),
        &request,
        DELETE_VM,
        "docker.io/fullstorydev/grpcurl@sha256:00",
    )
    .expect("argv");
    let index = argv.iter().position(|item| item == "-d").expect("-d");
    let payload = argv.get(index + 1).expect("payload").clone();

    assert!(
        payload.ends_with('}'),
        "the payload must end with the JSON object: {payload}"
    );
    assert!(
        !payload.contains(AGENT_ENDPOINT),
        "the endpoint must be its own argument: {payload}"
    );
    let parsed: serde_json::Value = serde_json::from_str(&payload)
        .unwrap_or_else(|error| panic!("valid JSON ({error}): {payload:?}"));
    let mutation = parsed.get("mutation").expect("mutation");
    assert_eq!(
        mutation
            .get("generation")
            .and_then(serde_json::Value::as_u64),
        Some(1),
        "generation belongs to mutation: {payload}"
    );
    assert_eq!(
        argv.get(index + 2).map(String::as_str),
        Some(AGENT_ENDPOINT),
        "the endpoint follows the payload"
    );
}

/// The release asks for the reservation, not only for the VM.
///
/// `DeleteVM` returns early — before `DeletePort` — when the owner has no
/// `vms` row, which is exactly the state a half-provisioned machine leaves
/// behind. Its `network_resources` row then holds the port name forever and
/// the provider rejects the next cluster's machine with
/// `port "<name>" is owned by "<old uid>"`.
#[test]
fn the_release_calls_delete_port_as_well_as_delete_vm() {
    let directory = tempfile::tempdir().expect("temp dir");
    let image = "docker.io/fullstorydev/grpcurl@sha256:00";

    let port = proxy_command(directory.path(), "{}", DELETE_PORT, image).expect("argv");
    assert_eq!(
        port.last().map(String::as_str),
        Some("k8labs.agent.v1.HostAgent/DeletePort"),
        "the method is the last argument: {port:?}"
    );

    let vm = proxy_command(directory.path(), "{}", DELETE_VM, image).expect("argv");
    assert_eq!(
        vm.last().map(String::as_str),
        Some("k8labs.agent.v1.HostAgent/DeleteVM"),
        "{vm:?}"
    );
}

/// Both methods exist in the descriptor the proxy compiles against.
#[test]
fn the_descriptor_declares_the_reservation_methods() {
    assert!(PROGRESS_PROTO.contains("rpc DeletePort(MutationRequest)"));
    assert!(PROGRESS_PROTO.contains("rpc DeleteVM(MutationRequest)"));
}
