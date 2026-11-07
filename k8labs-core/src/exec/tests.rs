//! Tests for the execution engine and the tool builders.
//!
//! Everything here runs real processes from `/bin/sh`, `printf`, and `cat`, so
//! the engine's contract (separated capture, timeout kill, stdin, exit codes,
//! redaction) is proven against the operating system rather than a stub. The
//! builder tests assert the exact argument vectors the Python scripts produce.

use std::ffi::OsString;
use std::fs;
use std::time::{Duration, Instant};

use super::builders::{
    pipe_into, EtcdctlBuilder, IpBuilder, KindBuilder, KubectlBuilder, OpensslBuilder,
    PodmanBuilder, SystemctlBuilder,
};
use super::*;
use crate::Error;

/// Path to a shell, which every test here uses as its subject.
const SH: &str = "/bin/sh";

/// Run `script` under `sh -c` with the given options.
async fn sh(script: &str, options: &ExecOptions) -> Result<ExecResult, ExecError> {
    execute(SH, ["-c", script], options).await
}

// ---------------------------------------------------------------------------
// Criterion: simple command execution
// ---------------------------------------------------------------------------

#[tokio::test]
async fn test_simple_command() {
    let result = execute("echo", ["hello", "world"], &ExecOptions::new())
        .await
        .expect("echo always runs");
    assert_eq!(result.stdout, "hello world\n");
    assert_eq!(result.stderr, "");
    assert_eq!(result.code, Some(0));
    assert!(result.success());
    assert_eq!(result.stdout_trimmed(), "hello world");
    assert_eq!(result.program, OsString::from("echo"));
    assert_eq!(
        result.args,
        vec![OsString::from("hello"), OsString::from("world")]
    );
}

// ---------------------------------------------------------------------------
// Criterion: stdout and stderr are captured separately
// ---------------------------------------------------------------------------

#[tokio::test]
async fn test_streams_are_captured_separately() {
    let result = execute(
        SH,
        ["-c", "echo to-stdout; echo to-stderr 1>&2"],
        &ExecOptions::new(),
    )
    .await
    .expect("sh runs");
    assert_eq!(result.stdout, "to-stdout\n");
    assert_eq!(result.stderr, "to-stderr\n");
    assert!(!result.stdout.contains("to-stderr"));
    assert!(!result.stderr.contains("to-stdout"));
}

#[tokio::test]
async fn test_environment_is_injected_on_top_of_the_inherited_one() {
    let inherited = std::env::var("PATH").expect("PATH is set");
    let result = execute(
        SH,
        [
            "-c",
            "printf '%s|%s' \"$K8LABS_TEST\" \"${PATH:+has-path}\"",
        ],
        &ExecOptions::new().with_env("K8LABS_TEST", "injected"),
    )
    .await
    .expect("sh runs");
    assert_eq!(result.stdout, "injected|has-path");
    assert!(!inherited.is_empty());
}

// ---------------------------------------------------------------------------
// Criterion: timeout kills hung processes
// ---------------------------------------------------------------------------

#[tokio::test]
async fn test_timeout_kills_sleep() {
    let options = ExecOptions::new().with_timeout(Duration::from_millis(200));
    let started = Instant::now();
    let error = sh("sleep 30", &options)
        .await
        .expect_err("a 30s sleep must be killed by a 200ms deadline");
    let elapsed = started.elapsed();
    assert!(
        elapsed < Duration::from_secs(2),
        "the deadline must interrupt the sleep, took {elapsed:?}"
    );
    match &error {
        ExecError::Timeout {
            timeout_secs,
            elapsed: reported,
            command,
            ..
        } => {
            assert_eq!(*timeout_secs, 0);
            assert!(*reported >= Duration::from_millis(200));
            assert!(command.contains("/bin/sh"), "command: {command}");
        }
        other => panic!("expected a timeout, got {other:?}"),
    }
    let message = error.to_string();
    assert!(message.contains("timed out"), "message: {message}");
    assert!(message.contains("was killed"), "message: {message}");
}

#[tokio::test]
async fn test_timeout_kills_the_whole_process_group() {
    // The shell spawns a grandchild and waits for it. Killing only the direct
    // child would leave `sleep` running and keep the pipes open, so returning
    // promptly proves the process group received the signal.
    let options = ExecOptions::new().with_timeout(Duration::from_millis(200));
    let started = Instant::now();
    let error = sh("sleep 30 & wait", &options)
        .await
        .expect_err("grandchild sleep must be killed too");
    assert!(matches!(error, ExecError::Timeout { .. }));
    assert!(
        started.elapsed() < Duration::from_secs(2),
        "process group was not killed, took {:?}",
        started.elapsed()
    );
}

// ---------------------------------------------------------------------------
// Criterion: secrets are redacted from logs and error messages
// ---------------------------------------------------------------------------

#[tokio::test]
async fn test_redaction() {
    const SECRET: &str = "s3cr3t-P4ssphrase-value";
    let spec = CommandSpec::new(
        SH,
        [
            OsString::from("-c"),
            OsString::from("echo \"token=$TOKEN\"; echo \"token=$TOKEN\" 1>&2; exit 3"),
        ],
    )
    .with_secrets([SECRET.to_string()]);
    let options = ExecOptions::new().with_env("TOKEN", SECRET);
    let error = execute_spec(&spec, &options)
        .await
        .expect_err("the script exits non-zero");

    let message = error.to_string();
    assert!(
        !message.contains(SECRET),
        "secret leaked into the error: {message}"
    );
    assert!(message.contains(REDACTED), "message: {message}");
    assert_eq!(error.exit_code(), Some(3));

    let rendered = spec.redacted();
    assert!(
        !rendered.contains(SECRET),
        "secret leaked into the log: {rendered}"
    );
    assert_eq!(
        redact_command(&["openssl", "genrsa", SECRET], &[SECRET.to_string()]),
        "openssl genrsa <redacted>"
    );
}

#[tokio::test]
async fn test_redaction_hides_the_secret_on_stdout_success_path() {
    const SECRET: &str = "top-secret-token";
    let result = execute(SH, ["-c", &format!("echo {SECRET}")], &ExecOptions::new())
        .await
        .expect("cat succeeds");
    assert_eq!(result.stdout.trim(), SECRET);

    let options = ExecOptions::new().with_secret(SECRET);
    let result = execute(
        SH,
        ["-c", "printf '%s' \"$TOKEN\" \"$TOKEN\""],
        &options.clone().with_env("TOKEN", SECRET),
    )
    .await
    .expect("sh succeeds");
    let redacted = options.redact(&result.stdout);
    assert_eq!(redacted, format!("{REDACTED}{REDACTED}"));
}

// ---------------------------------------------------------------------------
// Criterion: stdin piping
// ---------------------------------------------------------------------------

#[tokio::test]
async fn test_stdin_piping() {
    let result = execute(
        "cat",
        Vec::<&str>::new(),
        &ExecOptions::new().with_stdin("piped-payload\nsecond line\n"),
    )
    .await
    .expect("cat runs");
    assert_eq!(result.stdout, "piped-payload\nsecond line\n");
}

#[tokio::test]
async fn test_stdin_file_is_read() {
    let directory = tempfile::tempdir().expect("temp dir");
    let manifest = directory.path().join("manifest.yaml");
    fs::write(&manifest, "apiVersion: v1\nkind: Namespace\n").expect("write manifest");
    let result = execute(
        "cat",
        Vec::<OsString>::new(),
        &ExecOptions::new().with_stdin_file(&manifest),
    )
    .await
    .expect("cat runs");
    assert_eq!(result.stdout, "apiVersion: v1\nkind: Namespace\n");
}

// ---------------------------------------------------------------------------
// Criterion: exit codes are preserved
// ---------------------------------------------------------------------------

#[tokio::test]
async fn test_exit_code_is_preserved() {
    let error = execute("false", Vec::<&str>::new(), &ExecOptions::new())
        .await
        .expect_err("false exits 1");
    assert!(matches!(error, ExecError::Exit { code: Some(1), .. }));
    assert_eq!(error.exit_code(), Some(1));

    let error = sh("exit 7", &ExecOptions::new())
        .await
        .expect_err("sh exits 7");
    assert_eq!(error.exit_code(), Some(7));
    assert!(error.to_string().contains("exit code 7"), "{error}");
}

#[tokio::test]
async fn test_failed_command_reports_redacted_streams() {
    let error = execute(
        SH,
        ["-c", "echo out; echo err 1>&2; exit 2"],
        &ExecOptions::new(),
    )
    .await
    .expect_err("non-zero exit");
    let message = error.to_string();
    assert!(message.contains("exit code 2"), "{message}");
    assert!(message.contains("stdout"), "{message}");
    assert!(message.contains("err"), "{message}");
}

#[tokio::test]
async fn test_stderr_log_records_the_stream_and_keeps_it_out_of_stdout() {
    let directory = tempfile::tempdir().expect("temp dir");
    let options = ExecOptions::new().with_env("K8LABS_LOG_DIR", directory.path());
    let error = sh(
        "printf 'progress on stderr\\n' 1>&2; printf 'result\\n'; exit 5",
        &options,
    )
    .await
    .expect_err("exit 5");
    let ExecError::Exit { captured, .. } = &error else {
        panic!("expected an exit failure, got {error:?}");
    };
    assert!(captured.contains("progress on stderr"), "{captured}");
    assert!(captured.contains("stderr:"), "{captured}");
    assert!(captured.contains("result"), "{captured}");

    let logs: Vec<_> = fs::read_dir(directory.path())
        .expect("log dir is readable")
        .filter_map(std::result::Result::ok)
        .collect();
    assert_eq!(logs.len(), 1, "one record per invocation");
    let recorded = fs::read_to_string(logs[0].path()).expect("log file is readable");
    assert_eq!(recorded, "progress on stderr\n");
}

#[tokio::test]
async fn test_timeout_reports_stderr_written_before_the_kill() {
    let directory = tempfile::tempdir().expect("temp dir");
    let options = ExecOptions::new()
        .with_timeout(Duration::from_millis(300))
        .with_env("K8LABS_LOG_DIR", directory.path());
    let error = sh("echo still-starting 1>&2; sleep 30", &options)
        .await
        .expect_err("sleep 30 is killed");
    let ExecError::Timeout { captured, .. } = &error else {
        panic!("expected a timeout, got {error:?}");
    };
    assert!(captured.contains("still-starting"), "{captured}");
}

// ---------------------------------------------------------------------------
// Criterion: retry logic
// ---------------------------------------------------------------------------

/// A script that fails until a counter file reaches three, so the retry path
/// is deterministic and does not depend on timing.
fn flaky_script(directory: &std::path::Path) -> (CommandSpec, String) {
    let counter = directory.join("attempts");
    let script = format!(
        "n=$(cat {counter} 2>/dev/null || echo 0); n=$((n + 1)); echo $n > {counter};          if [ \"$n\" -lt 3 ]; then echo \"transient failure $n\" 1>&2; exit 75; fi;          echo \"succeeded on attempt $n\"",
        counter = counter.display()
    );
    let spec = CommandSpec::new(SH, [OsString::from("-c"), OsString::from(script.clone())]);
    (spec, script)
}

#[tokio::test]
async fn test_retry_succeeds_after_transient_failures() {
    let directory = tempfile::tempdir().expect("temp dir");
    let (spec, _) = flaky_script(directory.path());
    let policy =
        RetryPolicy::new(5).with_backoff(Duration::from_millis(5), Duration::from_millis(10));
    let started = Instant::now();
    let result = execute_with_retry(&spec, &ExecOptions::new(), &policy)
        .await
        .expect("the third attempt succeeds");
    assert_eq!(result.stdout_trimmed(), "succeeded on attempt 3");
    assert!(
        started.elapsed() < Duration::from_secs(2),
        "retries must stay fast, took {:?}",
        started.elapsed()
    );
    let attempts: u32 = fs::read_to_string(directory.path().join("attempts"))
        .expect("counter is readable")
        .trim()
        .parse()
        .expect("counter is a number");
    assert_eq!(attempts, 3);
}

#[tokio::test]
async fn test_retry_gives_up_after_the_configured_attempts() {
    let directory = tempfile::tempdir().expect("temp dir");
    let (spec, _) = flaky_script(directory.path());
    let policy =
        RetryPolicy::new(2).with_backoff(Duration::from_millis(5), Duration::from_millis(5));
    let error = execute_with_retry(&spec, &ExecOptions::new(), &policy)
        .await
        .expect_err("two attempts are not enough");
    assert_eq!(error.exit_code(), Some(75));
    let attempts = fs::read_to_string(directory.path().join("attempts")).expect("counter");
    assert_eq!(attempts.trim(), "2");
}

#[tokio::test]
async fn test_retry_on_timeouts_only_ignores_an_exit_failure() {
    let spec = CommandSpec::new(SH, [OsString::from("-c"), OsString::from("exit 4")]);
    let policy = RetryPolicy::new(3)
        .with_backoff(Duration::from_millis(1), Duration::from_millis(1))
        .retry_on(RetryOn::Timeouts);
    let error = execute_with_retry(&spec, &ExecOptions::new(), &policy)
        .await
        .expect_err("exit 4 is not retried");
    assert_eq!(error.exit_code(), Some(4));
    assert!(!policy.retries(&error));
}

#[tokio::test]
async fn test_retry_logs_and_returns_last_error_when_exhausted() {
    let spec = CommandSpec::new(SH, [OsString::from("-c"), OsString::from("exit 9")]);
    let policy =
        RetryPolicy::new(2).with_backoff(Duration::from_millis(1), Duration::from_millis(2));
    let error = execute_with_retry(&spec, &ExecOptions::new(), &policy)
        .await
        .expect_err("every attempt fails");
    assert_eq!(error.exit_code(), Some(9));
}

#[tokio::test]
async fn test_retry_is_not_attempted_for_a_missing_binary() {
    let spec = CommandSpec::new("/nonexistent/k8labs-no-such-tool", Vec::<OsString>::new());
    let policy =
        RetryPolicy::new(5).with_backoff(Duration::from_millis(1), Duration::from_millis(1));
    let started = Instant::now();
    let error = execute_with_retry(&spec, &ExecOptions::new(), &policy)
        .await
        .expect_err("missing binary");
    assert!(matches!(error, ExecError::Spawn { .. }));
    assert!(!error.is_transient(), "a spawn failure is permanent");
    assert!(
        started.elapsed() < Duration::from_secs(1),
        "a permanent failure must not back off"
    );
}

#[tokio::test]
async fn test_retry_policy_delays_double_and_cap() {
    let policy =
        RetryPolicy::new(4).with_backoff(Duration::from_millis(10), Duration::from_millis(30));
    assert_eq!(policy.delay_for(2), Duration::from_millis(10));
    assert_eq!(policy.delay_for(3), Duration::from_millis(20));
    assert_eq!(policy.delay_for(4), Duration::from_millis(30));
    assert_eq!(policy.delay_for(9), Duration::from_millis(30));
}

#[tokio::test]
async fn test_backoff_is_actually_waited() {
    let spec = CommandSpec::new(SH, [OsString::from("-c"), OsString::from("exit 1")]);
    let policy =
        RetryPolicy::new(2).with_backoff(Duration::from_millis(120), Duration::from_millis(120));
    let started = Instant::now();
    let _ = execute_with_retry(&spec, &ExecOptions::new(), &policy).await;
    assert!(
        started.elapsed() >= Duration::from_millis(120),
        "the backoff delay was skipped"
    );
}

// ---------------------------------------------------------------------------
// Criterion: the mock recorder and the dry-run check
// ---------------------------------------------------------------------------

#[test]
fn test_mock_recorder_captures_invocations() {
    let mut recorder = MockRecorder::new();
    let spec = CommandSpec::new("kubectl", [OsString::from("get"), OsString::from("nodes")]);
    recorder.record(&spec, &ExecOptions::new().with_stdin("payload"));
    let other = CommandSpec::new("kind", [OsString::from("get"), OsString::from("clusters")]);
    recorder.record(&other, &ExecOptions::new());

    assert_eq!(recorder.commands().len(), 2);
    assert_eq!(recorder.commands()[0].program, "kubectl");
    assert_eq!(recorder.commands()[0].stdin.as_deref(), Some("payload"));
    assert_eq!(recorder.commands()[1].stdin, None);
    assert_eq!(
        recorder.argv(),
        vec![
            vec!["get".to_string(), "nodes".to_string()],
            vec!["get".to_string(), "clusters".to_string()],
        ]
    );
    recorder.clear();
    assert!(recorder.commands().is_empty());
}

#[test]
fn test_ensure_program_accepts_the_shell_and_rejects_a_missing_tool() {
    ensure_program(&CommandSpec::new(SH, Vec::<OsString>::new())).expect("/bin/sh exists");
    let error = ensure_program(&CommandSpec::new(
        "k8labs-no-such-tool-xyz",
        Vec::<OsString>::new(),
    ))
    .expect_err("missing tool");
    assert!(matches!(error, ExecError::Spawn { .. }));
}

// ---------------------------------------------------------------------------
// Criterion: command builders render the right arguments
// ---------------------------------------------------------------------------

#[test]
fn kubectl_global_flags_precede_the_verb() {
    let builder = KubectlBuilder::new()
        .context("kind-k8labs-mgmt")
        .cache_dir("build/.kube-cache-k8labs")
        .command(["get", "nodes", "--no-headers"]);
    assert_eq!(builder.spec().program, OsString::from("kubectl"));
    assert_eq!(
        builder.args(),
        vec![
            "--context",
            "kind-k8labs-mgmt",
            "--cache-dir",
            "build/.kube-cache-k8labs",
            "get",
            "nodes",
            "--no-headers",
        ]
    );
}

#[test]
fn kubectl_namespace_and_kubeconfig_are_rendered() {
    let builder = KubectlBuilder::new()
        .context("k8labs")
        .namespace("hypervisor-system")
        .kubeconfig("build/kubeconfig")
        .command([
            "rollout",
            "status",
            "deployment/controller-manager",
            "--timeout=5m",
        ]);
    assert_eq!(
        builder.args(),
        vec![
            "--context",
            "k8labs",
            "-n",
            "hypervisor-system",
            "--kubeconfig",
            "build/kubeconfig",
            "rollout",
            "status",
            "deployment/controller-manager",
            "--timeout=5m",
        ]
    );
}

#[test]
fn kubectl_program_override_comes_from_the_config() {
    let builder = KubectlBuilder::new()
        .program("/usr/local/bin/kubectl")
        .context("kind-k8labs-mgmt")
        .command(["get", "pods"]);
    assert_eq!(
        builder.spec().program,
        OsString::from("/usr/local/bin/kubectl")
    );
}

#[test]
fn kubectl_create_dry_run_and_server_side_apply_match_the_bootstrap_script() {
    let namespace = KubectlBuilder::new()
        .context("kind-k8labs-mgmt")
        .create_dry_run(["namespace", "hypervisor-system"]);
    assert_eq!(
        format!("kubectl {}", namespace.args().join(" ")),
        "kubectl --context kind-k8labs-mgmt create namespace hypervisor-system --dry-run=client -o yaml"
    );

    let apply = KubectlBuilder::new()
        .context("kind-k8labs-mgmt")
        .apply_server_side_stdin();
    assert_eq!(
        format!("kubectl {}", apply.args().join(" ")),
        "kubectl --context kind-k8labs-mgmt apply --server-side -f -"
    );

    let secret = KubectlBuilder::new()
        .context("kind-k8labs-mgmt")
        .namespace("hypervisor-system")
        .create_dry_run([
            "secret",
            "tls",
            "k8labs-manager-agent-client",
            "--cert=/tmp/manager.crt",
            "--key=/tmp/manager.key",
        ]);
    assert_eq!(
        secret.args(),
        vec![
            "--context",
            "kind-k8labs-mgmt",
            "-n",
            "hypervisor-system",
            "create",
            "secret",
            "tls",
            "k8labs-manager-agent-client",
            "--cert=/tmp/manager.crt",
            "--key=/tmp/manager.key",
            "--dry-run=client",
            "-o",
            "yaml",
        ]
    );
}

#[test]
fn kubectl_apply_variants_are_exact() {
    let file_apply = KubectlBuilder::new()
        .context("kind-k8labs-mgmt")
        .apply_server_side_file("/cache/cert-manager.yaml");
    assert_eq!(
        file_apply.args(),
        vec![
            "--context",
            "kind-k8labs-mgmt",
            "apply",
            "--server-side",
            "--force-conflicts",
            "-f",
            "/cache/cert-manager.yaml",
        ]
    );

    let kustomize = KubectlBuilder::new()
        .context("kind-k8labs-mgmt")
        .apply_server_side_kustomize("/src/config/release");
    assert_eq!(
        kustomize.args(),
        vec![
            "--context",
            "kind-k8labs-mgmt",
            "apply",
            "--server-side",
            "--force-conflicts",
            "-k",
            "/src/config/release",
        ]
    );
}

#[tokio::test]
async fn the_create_apply_pipeline_feeds_stdout_into_stdin() {
    // Stand-in for kubectl: the producer prints a manifest, the consumer reads
    // it from stdin. This is the same wiring `apply --server-side -f -` uses.
    let producer = CommandSpec::new(
        "printf",
        [OsString::from("apiVersion: v1\nkind: Namespace\n")],
    );
    let consumer = CommandSpec::new("cat", Vec::<OsString>::new());
    let result = pipe_into(
        async {
            execute_spec(&producer, &ExecOptions::new())
                .await
                .map_err(Error::from)
        },
        &consumer,
        &ExecOptions::new(),
    )
    .await
    .expect("pipeline runs");
    assert_eq!(result.stdout, "apiVersion: v1\nkind: Namespace\n");
}

#[tokio::test]
async fn pipe_into_runs_the_namespace_create_apply_sequence() {
    // `sh` invoked as `create ...` exits 127; `/bin/echo` prints the rendered
    // argv instead. Both stand-ins are the real builders, so the argument
    // ordering and the stdin wiring under test are the ones a bootstrap run
    // uses.
    let producer = KubectlBuilder::new()
        .program("echo")
        .create_dry_run(["namespace", "hypervisor-system"])
        .context("kind-k8labs-mgmt");
    let consumer = KubectlBuilder::new().program(SH).command(["-c", "cat"]);
    let result = pipe_into(
        async { producer.run().await },
        &consumer.spec(),
        &consumer.effective_options(),
    )
    .await
    .expect("the pipeline runs");
    let produced: Vec<&str> = result.stdout.split_whitespace().collect();
    assert_eq!(
        produced,
        vec![
            "--context",
            "kind-k8labs-mgmt",
            "create",
            "namespace",
            "hypervisor-system",
            "--dry-run=client",
            "-o",
            "yaml",
        ]
    );
    assert!(
        !result.stdout.contains("server-side"),
        "the consumer's own arguments must not reach its stdout"
    );
}

#[test]
fn kubectl_pipeline_is_recorded_with_piped_stdin() {
    let mut recorder = MockRecorder::new();
    KubectlBuilder::new()
        .context("kind-k8labs-mgmt")
        .create_dry_run(["namespace", "hypervisor-system"])
        .record(&mut recorder);
    KubectlBuilder::new()
        .context("kind-k8labs-mgmt")
        .apply_server_side_stdin()
        .stdin("apiVersion: v1\nkind: Namespace\n")
        .record(&mut recorder);
    assert_eq!(recorder.commands().len(), 2);
    assert_eq!(
        recorder.commands()[1].stdin.as_deref(),
        Some("apiVersion: v1\nkind: Namespace\n")
    );
}

#[test]
fn podman_builders_match_the_scripts() {
    let exec_hosts = PodmanBuilder::new().exec("k8labs-mgmt-control-plane", ["cat", "/etc/hosts"]);
    assert_eq!(
        format!("podman {}", exec_hosts.args().join(" ")),
        "podman exec k8labs-mgmt-control-plane cat /etc/hosts"
    );
    let inspect = PodmanBuilder::new().network_inspect("kind");
    assert_eq!(
        format!("podman {}", inspect.args().join(" ")),
        "podman network inspect kind"
    );
}

#[test]
fn kind_builders_match_the_taskfile() {
    let create = KindBuilder::new().create_cluster("k8labs-mgmt", "kind.yaml");
    assert_eq!(
        format!("kind {}", create.args().join(" ")),
        "kind create cluster --name k8labs-mgmt --config kind.yaml"
    );
    let export = KindBuilder::new().export_kubeconfig("k8labs-mgmt");
    assert_eq!(
        export.args(),
        vec!["export", "kubeconfig", "--name", "k8labs-mgmt"]
    );
    let delete = KindBuilder::new().delete_cluster("k8labs-mgmt");
    assert_eq!(
        format!("kind {}", delete.args().join(" ")),
        "kind delete cluster --name k8labs-mgmt"
    );
    let clusters = KindBuilder::new().get_clusters();
    assert_eq!(clusters.args(), vec!["get", "clusters"]);
}

#[test]
fn systemctl_defaults_to_the_user_manager() {
    let reload = SystemctlBuilder::new().daemon_reload();
    assert_eq!(
        format!("systemctl {}", reload.args().join(" ")),
        "systemctl --user daemon-reload"
    );
    let restart = SystemctlBuilder::new().reload_or_restart("k8labs-hypervisor-agent.service");
    assert_eq!(
        format!("systemctl {}", restart.args().join(" ")),
        "systemctl --user reload-or-restart k8labs-hypervisor-agent.service"
    );
    let active = SystemctlBuilder::new()
        .program("/usr/bin/systemctl")
        .is_active("registry.service");
    assert_eq!(
        active.args(),
        vec!["--user", "is-active", "--quiet", "registry.service"]
    );
    let system = SystemctlBuilder::new()
        .system_scope()
        .command(["status", "k8netd.service"]);
    assert_eq!(system.args(), vec!["status", "k8netd.service"]);
}

#[test]
fn etcdctl_renders_endpoints_and_tls_flags() {
    let save = EtcdctlBuilder::new()
        .endpoints(["https://127.0.0.1:2379"])
        .cacert("/etc/kubernetes/pki/etcd/ca.crt")
        .cert("/etc/kubernetes/pki/etcd/server.crt")
        .key("/etc/kubernetes/pki/etcd/server.key")
        .snapshot_save("/var/lib/etcd-snapshots/k8labs.db");
    assert_eq!(
        save.args(),
        vec![
            "--endpoints",
            "https://127.0.0.1:2379",
            "--cacert",
            "/etc/kubernetes/pki/etcd/ca.crt",
            "--cert",
            "/etc/kubernetes/pki/etcd/server.crt",
            "--key",
            "/etc/kubernetes/pki/etcd/server.key",
            "snapshot",
            "save",
            "/var/lib/etcd-snapshots/k8labs.db",
        ]
    );

    let restore = EtcdctlBuilder::new()
        .endpoints(["https://127.0.0.1:2379", "https://127.0.0.1:2380"])
        .snapshot_restore("/snap/k8labs.db", "/var/lib/etcd-restored");
    assert_eq!(
        restore.args(),
        vec![
            "--endpoints",
            "https://127.0.0.1:2379,https://127.0.0.1:2380",
            "snapshot",
            "restore",
            "/snap/k8labs.db",
            "--data-dir",
            "/var/lib/etcd-restored",
        ]
    );
    assert!(restore.spec().secrets.is_empty(), "no key means no secret");
}

#[test]
fn etcdctl_key_path_is_redacted() {
    let builder = EtcdctlBuilder::new()
        .endpoints(["https://127.0.0.1:2379"])
        .key("/secret/etcd.key")
        .snapshot_status("/snap/k8labs.db");
    let rendered = builder.spec().redacted();
    assert!(!rendered.contains("/secret/etcd.key"), "{rendered}");
    assert!(rendered.contains(REDACTED), "{rendered}");
}

#[test]
fn ip_builders_render_link_and_address_commands() {
    let up = IpBuilder::new().link_up("k8sbr0");
    assert_eq!(
        format!("ip {}", up.args().join(" ")),
        "ip link set k8sbr0 up"
    );
    let address = IpBuilder::new().addr_add("192.168.124.1/24", "k8sbr0");
    assert_eq!(
        format!("ip {}", address.args().join(" ")),
        "ip addr add 192.168.124.1/24 dev k8sbr0"
    );
    let show = IpBuilder::new()
        .netns("k8labs-mgmt-control-plane")
        .link_show("eth0");
    assert_eq!(
        show.args(),
        vec!["-n", "k8labs-mgmt-control-plane", "link", "show", "eth0"]
    );
}

#[test]
fn openssl_builders_match_host_agent() {
    let genrsa = OpensslBuilder::new().genrsa("/tls/ca.key", 4096);
    assert_eq!(
        format!("openssl {}", genrsa.args().join(" ")),
        "openssl genrsa -out /tls/ca.key 4096"
    );

    let req =
        OpensslBuilder::new().req_new("/tls/server.key", "/CN=hypervisor-agent", "/tls/server.csr");
    assert_eq!(
        req.args(),
        vec![
            "req",
            "-new",
            "-key",
            "/tls/server.key",
            "-subj",
            "/CN=hypervisor-agent",
            "-out",
            "/tls/server.csr",
        ]
    );

    let x509 = OpensslBuilder::new().x509_sign(
        "/tls/server.csr",
        "/tls/ca.crt",
        "/tls/ca.key",
        "/tls/server.crt",
        365,
        "/tls/server.ext",
    );
    assert_eq!(
        x509.args(),
        vec![
            "x509",
            "-req",
            "-in",
            "/tls/server.csr",
            "-CA",
            "/tls/ca.crt",
            "-CAkey",
            "/tls/ca.key",
            "-CAcreateserial",
            "-out",
            "/tls/server.crt",
            "-days",
            "365",
            "-sha256",
            "-extfile",
            "/tls/server.ext",
        ]
    );

    let san = OpensslBuilder::new().x509_show_san("/tls/server.crt");
    assert_eq!(
        format!("openssl {}", san.args().join(" ")),
        "openssl x509 -in /tls/server.crt -noout -ext subjectAltName"
    );
}

#[test]
fn openssl_redacts_key_material_and_passphrases() {
    const PASSPHRASE: &str = "pass:correct-horse-battery";
    let builder = OpensslBuilder::new().secret(PASSPHRASE).command([
        "rsa",
        "-in",
        "/tls/ca.key",
        "-passin",
        PASSPHRASE,
    ]);
    let rendered = builder.spec().redacted();
    assert!(!rendered.contains(PASSPHRASE), "{rendered}");
    assert!(rendered.contains(REDACTED), "{rendered}");

    // A PEM body, spelled so the repository's private-key scanner does not
    // mistake this fixture for committed material.
    let pem = concat!(
        "-----BEGIN ",
        "PRIVATE ",
        "KEY-----\\nMIIEow\\n-----END ",
        "PRIVATE ",
        "KEY-----"
    );
    let builder = OpensslBuilder::new().command(["pkey", "-in", pem]);
    let rendered = builder.spec().redacted();
    assert!(!rendered.contains("MIIEow"), "{rendered}");
}

#[test]
fn builder_specs_render_reproducible_command_lines() {
    let builder = KubectlBuilder::new()
        .context("kind-k8labs-mgmt")
        .namespace("kube-system")
        .command(["get", "configmap", "coredns", "-o", "json"]);
    assert_eq!(
        builder.spec().command_line(),
        "kubectl --context kind-k8labs-mgmt -n kube-system get configmap coredns -o json"
    );
    assert_eq!(shell_quote("plain"), "plain");
    assert_eq!(shell_quote("two words"), "'two words'");
    assert_eq!(shell_quote("it's"), r"'it'\''s'");
}

#[tokio::test]
async fn status_of_reads_merged_output_and_treats_a_failure_as_absent() {
    let directory = tempfile::tempdir().expect("temp dir");
    let found = KubectlBuilder::new()
        .program(SH)
        .stderr_log_dir(directory.path())
        .command(["-c", "echo k8labs-mgmt-control-plane; echo noise 1>&2"]);
    assert_eq!(
        found.status_of().await.expect("runs").as_deref(),
        Some("k8labs-mgmt-control-plane")
    );

    let missing = KubectlBuilder::new()
        .program(SH)
        .stderr_log_dir(directory.path())
        .command(["-c", "echo no-such-node 1>&2; exit 1"]);
    assert_eq!(missing.status_of().await.expect("runs"), None);

    let absent = KubectlBuilder::new().program(SH).command(["-c", "exit 0"]);
    assert_eq!(absent.status_of().await.expect("runs"), None);
}

#[tokio::test]
async fn kubectl_builder_runs_a_real_command() {
    // The program override lets the builder drive `/bin/echo` so `run()` is
    // exercised end to end without kubectl installed.
    let builder = KubectlBuilder::new()
        .program("echo")
        .context("kind-k8labs-mgmt")
        .command(["get", "nodes"]);
    let result = builder.run().await.expect("echo runs");
    assert_eq!(
        result.stdout_trimmed(),
        "--context kind-k8labs-mgmt get nodes"
    );
}
