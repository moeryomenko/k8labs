//! `k8labs image`: build the workload image and inspect what is on disk.
//!
//! The build is the same one `Taskfile.yml` ran by hand: prepare the ESP
//! source, then run Packer inside the rootless bake container, which is the
//! only place `/dev/kvm`, the tap device, and the Cloud Hypervisor plugin are
//! guaranteed to exist. Keeping the bake container means the CLI never needs
//! host privileges and the plugin version stays pinned by the image.

use std::path::{Path, PathBuf};
use std::time::Duration;

use k8labs_core::config::BuildConfig;
use k8labs_core::error::Error;
use k8labs_core::exec::{CommandSpec, ExecOptions};

use crate::cli::{ImageBuildArgs, ImageListArgs, ImageStatusArgs};
use k8labs_core::cluster::{CommandRunner, SystemRunner};

use crate::dispatch::Context;

/// The bake reads and writes through these mounts; the boundary matters
/// because the container is unprivileged.
const BAKE_MOUNTS: [&str; 3] = ["build", "packer", "extensions"];
/// The runner every bake step goes through, so tests can record the argv.
fn runner() -> SystemRunner {
    SystemRunner::new()
}

/// Wall-clock ceiling for one bake. A cold bake of this image takes minutes,
/// not hours; the ceiling exists so a wedged QEMU cannot hang a CI run.
const BAKE_TIMEOUT: Duration = Duration::from_secs(3600);
/// `k8labs image build`.
///
/// # Errors
///
/// Returns [`Error::Cluster`] when the bake container or an input is missing,
/// and [`Error::Exec`] when the prepare script or Packer fails.
pub fn build(context: &Context, args: &ImageBuildArgs) -> Result<(), Error> {
    let config = &context.loaded.config.global;
    let build = &config.build;

    if !args.reuse_base {
        let base = context.resolve(&config.base_image)?;
        if base.is_file() {
            println!("base image already present: {}", base.display());
            println!("  pass --rebase to rebuild it");
            return Ok(());
        }
    }

    ensure_bake_image(context, build)?;

    if let Some(script) = build.prepare.as_deref() {
        run_prepare(context, script)?;
    }

    run_bake(context, build, args)?;
    report_output(context, config.base_image.clone())
}

/// Fail early when the bake container was never built.
fn ensure_bake_image(context: &Context, build: &BuildConfig) -> Result<(), Error> {
    let spec = CommandSpec::new(
        "podman",
        [
            std::ffi::OsString::from("image"),
            std::ffi::OsString::from("exists"),
            std::ffi::OsString::from(&build.bake_image),
        ],
    );
    match runner().run(&spec, None, &ExecOptions::default()) {
        Ok(_) => Ok(()),
        Err(_) => Err(Error::Cluster(format!(
            "the bake container {} does not exist; build it with\n  podman build -t {} {}",
            build.bake_image,
            build.bake_image,
            context.working_dir.join("bake").display()
        ))),
    }
}

/// Run the ESP preparation script the bake consumes.
fn run_prepare(context: &Context, script: &Path) -> Result<(), Error> {
    let path = context.resolve(script)?;
    if !path.is_file() {
        return Err(Error::Cluster(format!(
            "the bake preparation script is missing: {}",
            path.display()
        )));
    }
    let spec = CommandSpec::new(
        "bash",
        [path.as_os_str().to_owned()]
            .into_iter()
            .collect::<Vec<_>>(),
    );
    runner().run(
        &spec,
        None,
        &ExecOptions::default().with_timeout(BAKE_TIMEOUT),
    )?;
    Ok(())
}

/// Run Packer inside the bake container.
fn run_bake(context: &Context, build: &BuildConfig, args: &ImageBuildArgs) -> Result<(), Error> {
    let root = &context.working_dir;
    let mut argv: Vec<std::ffi::OsString> = vec![
        "run".into(),
        "--rm".into(),
        "--device".into(),
        "/dev/kvm".into(),
        "--device".into(),
        "/dev/net/tun".into(),
        "--cap-add".into(),
        "NET_ADMIN,NET_RAW".into(),
        "--sysctl".into(),
        "net.ipv4.ip_forward=1".into(),
    ];
    for mount in BAKE_MOUNTS {
        let host = root.join(mount);
        argv.push("-v".into());
        argv.push(format!("{}:/src/{mount}", host.display()).into());
    }
    argv.push("-w".into());
    argv.push("/src/packer".into());
    argv.push(build.bake_image.clone().into());
    argv.push("packer".into());
    argv.push("build".into());

    let var_file = match &args.var_file {
        Some(path) => path
            .file_name()
            .map(|name| name.to_string_lossy().into_owned())
            .unwrap_or_else(|| build.var_file.display().to_string()),
        None => build.var_file.display().to_string(),
    };
    argv.push(format!("-var-file={var_file}").into());
    // The bake container holds one builder (`cloud-hypervisor.base`); the
    // kernel build is a separate pipeline, so both flags select the same one.
    argv.push(format!("-only={}", build.only).into());
    argv.push(".".into());

    println!("running the bake in {}", build.bake_image);
    runner().run(
        &CommandSpec::new("podman", argv),
        None,
        &ExecOptions::default().with_timeout(BAKE_TIMEOUT),
    )?;
    Ok(())
}

/// Print where the bake left its artifact.
fn report_output(context: &Context, base_image: PathBuf) -> Result<(), Error> {
    let base = context.resolve(&base_image)?;
    if base.is_file() {
        let size = std::fs::metadata(&base)
            .map(|metadata| metadata.len())
            .unwrap_or_default();
        println!("built {} ({size} bytes)", base.display());
        Ok(())
    } else {
        Err(Error::Cluster(format!(
            "the bake finished but {} was not produced; check the Packer output",
            base.display()
        )))
    }
}

/// `k8labs image list`.
///
/// # Errors
///
/// Returns [`Error::Io`] when the image directory cannot be read.
pub fn list(context: &Context, _args: &ImageListArgs) -> Result<(), Error> {
    let base = context.resolve(&context.loaded.config.global.base_image)?;
    let directory = base.parent().unwrap_or(Path::new("."));
    let entries = std::fs::read_dir(directory)
        .map_err(|source| Error::io(k8labs_core::error::IoOp::Read, directory, source))?;
    let mut images: Vec<PathBuf> = entries
        .filter_map(Result::ok)
        .map(|entry| entry.path())
        .filter(|path| {
            path.extension()
                .is_some_and(|extension| extension == "qcow2")
        })
        .collect();
    images.sort();
    if images.is_empty() {
        println!("no images under {}", directory.display());
        return Ok(());
    }
    for path in images {
        let size = std::fs::metadata(&path)
            .map(|metadata| metadata.len())
            .unwrap_or_default();
        println!("{} ({size} bytes)", path.display());
    }
    Ok(())
}

/// `k8labs image status`.
///
/// # Errors
///
/// Returns the same errors as [`list`].
pub fn status(context: &Context, _args: &ImageStatusArgs) -> Result<(), Error> {
    let base = context.resolve(&context.loaded.config.global.base_image)?;
    let firmware = context.resolve(&context.loaded.config.global.firmware)?;
    println!("base image: {} ({})", base.display(), present(&base));
    println!(
        "firmware:   {} ({})",
        firmware.display(),
        present(&firmware)
    );
    let bake = &context.loaded.config.global.build.bake_image;
    println!("bake image: {bake}");
    Ok(())
}

/// `present` or `missing`, for the status report.
fn present(path: &Path) -> &'static str {
    if path.is_file() {
        "present"
    } else {
        "missing"
    }
}
