//! Unit tests for the k8netd user-unit argv and state reporting.

use std::fs;
use std::path::PathBuf;

use super::*;

#[test]
fn argv_uses_the_user_manager() {
    let k8netd = K8netd::new("/run/user/1000");
    assert_eq!(
        k8netd.start_args(),
        vec!["--user", "start", "k8netd.service"]
    );
    assert_eq!(k8netd.stop_args(), vec!["--user", "stop", "k8netd.service"]);
    assert_eq!(
        k8netd.is_active_args(),
        vec!["--user", "is-active", "--quiet", "k8netd.service"]
    );
    assert_eq!(k8netd.unit, "k8netd.service");
}

#[test]
fn runtime_paths_follow_xdg_layout() {
    let k8netd = K8netd::new("/run/user/1000");
    assert_eq!(k8netd.directory(), PathBuf::from("/run/user/1000/k8snet"));
    assert_eq!(
        k8netd.socket(),
        PathBuf::from("/run/user/1000/k8snet/control.sock")
    );
}

#[test]
fn configured_unit_name_is_honoured() {
    let k8netd = K8netd::from_environment(Some("k8netd-lab.service"));
    assert_eq!(k8netd.unit, "k8netd-lab.service");
    assert_eq!(k8netd.start_args()[2], "k8netd-lab.service");
}

#[test]
fn start_and_stop_run_systemctl() {
    use crate::exec::MockRecorder;
    use std::cell::RefCell;
    use std::rc::Rc;

    #[derive(Clone, Default)]
    struct Recorder(Rc<RefCell<MockRecorder>>);

    impl CommandRunner for Recorder {
        fn output(&self, spec: &CommandSpec) -> Result<String, Error> {
            self.0.borrow_mut().record(
                spec,
                &crate::exec::ExecOptions::new().into_spec(spec.clone()),
            );
            Ok(String::new())
        }
    }

    let recorder = Recorder::default();
    let k8netd = K8netd::new("/run/user/1000");
    k8netd.start(&recorder).expect("start");
    k8netd.stop(&recorder).expect("stop");
    let argv = recorder.0.borrow().argv();
    assert_eq!(argv[0], vec!["--user", "start", "k8netd.service"]);
    assert_eq!(argv[1], vec!["--user", "stop", "k8netd.service"]);
    // The recorder answers every invocation with success, so the unit reads
    // as active; the inactive case is covered below.
    assert!(k8netd.is_active(&recorder));
}

#[test]
fn status_reports_the_socket_it_finds() {
    #[derive(Clone, Default)]
    struct Active;

    impl CommandRunner for Active {
        fn output(&self, _spec: &CommandSpec) -> Result<String, Error> {
            Ok(String::new())
        }
    }

    let directory = tempfile::tempdir().expect("temp dir");
    let k8netd = K8netd::new(directory.path());
    let status = k8netd.status(&Active);
    assert!(status.active);
    assert!(!status.socket_present);
    assert!(
        !status.healthy(),
        "an active unit without a socket is not ready"
    );

    let runtime = directory.path().join(RUNTIME_DIRECTORY);
    fs::create_dir_all(&runtime).expect("runtime directory");
    fs::write(runtime.join(CONTROL_SOCKET), b"").expect("control socket");
    let status = k8netd.status(&Active);
    assert!(status.socket_present);
    assert!(status.healthy());
    assert_eq!(status.directory(), Some(runtime.as_path()));
}

/// `CommandRunner` that always fails, modelling `systemctl is-active` on an
/// inactive unit.
#[derive(Clone, Default)]
struct Inactive;

impl CommandRunner for Inactive {
    fn output(&self, spec: &CommandSpec) -> Result<String, Error> {
        Err(Error::Exec(crate::exec::ExecError::Exit {
            command: spec.redacted(),
            status: "exit code 3".to_string(),
            code: Some(3),
            captured: String::new(),
        }))
    }
}

#[test]
fn inactive_unit_is_reported() {
    let directory = tempfile::tempdir().expect("temp dir");
    let k8netd = K8netd::new(directory.path());
    let status = k8netd.status(&Inactive);
    assert!(!status.active);
    assert!(!status.healthy());
    let error = k8netd
        .stop(&Inactive)
        .expect_err("a failing stop is reported");
    assert!(
        error.to_string().contains("failed to stop k8netd.service"),
        "{error}"
    );
    assert!(k8netd.start(&Inactive).is_err());
}
