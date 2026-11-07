//! Overlay disks and the snapshot bases they keep alive.
//!
//! A workload VM can run on a qcow2 *overlay* whose backing file is a disk copy
//! inside a published snapshot. The overlay stores only the extents written
//! since the snapshot; every other read lands on the backing file. Deleting the
//! snapshot would therefore corrupt every overlay built on it, so retention has
//! to know, before it removes anything, which snapshots are still referenced.
//!
//! Two independent sources say that:
//!
//! 1. **the disk itself** — a qcow2 header records `backing_file` (and
//!    optionally `backing_file_format`). The header is decoded here, not read
//!    through `qemu-img`, so the check works on a host without qemu, and it is
//!    exact for the raw qcow2 v2 and v3 formats written by Cloud Hypervisor and
//!    `qemu-img create -b`;
//! 2. **the metadata** — a snapshot's `metadata.json` carries
//!    [`super::DependencyRecord`] entries naming the machine and the snapshot id
//!    its overlay was built from. That record covers an overlay that moved or
//!    was renamed after it was created, which a path in a header no longer
//!    resolves.
//!
//! Both are consulted, and a snapshot named by either is *pinned*. The module
//! also scans the two places overlays are written — `<cluster>/overlay/` and
//! the HostAgent's `vms/` directory — so an overlay anywhere the lab writes one
//! is found.
//!
//! ```text
//! <snapshot_dir>/<cluster>/overlay/<machine>.qcow2
//!                                  │ backing_file: ../snapshots/<id>/vm-<machine>.qcow2
//!                                  ▼
//! <snapshot_dir>/<cluster>/snapshots/<id>/vm-<machine>.qcow2
//! ```

use std::collections::BTreeMap;
use std::ffi::OsStr;
use std::fs;
use std::path::{Path, PathBuf};

use serde::{Deserialize, Serialize};

use super::{is_snapshot_id, SnapshotLayout, SNAPSHOTS_DIR, VM_PREFIX, VM_SUFFIX};
use crate::error::{Error, IoOp};

/// Magic bytes every qcow2 image starts with.
pub const QCOW2_MAGIC: [u8; 4] = [0x51, 0x46, 0x49, 0xfb];
/// Qcow2 format version 2 (qemu 0.10 and later).
pub const QCOW2_VERSION_2: u32 = 2;
/// Qcow2 format version 3 (qemu 2.0 and later, the default).
pub const QCOW2_VERSION_3: u32 = 3;
/// Bytes read from the head of a qcow2 image.
///
/// A version 3 header is 104 bytes (`backing_file_offset` at 8,
/// `backing_file_size` at 16, the incompatible/refcount features, and the
/// extended-header offset at 88). Reading [`QCOW2_HEADER_BYTES`] therefore
/// covers every fixed field with room to spare; the backing path itself lives
/// after the header.
pub const QCOW2_HEADER_BYTES: usize = 128;
/// Extension of a qcow2 image.
pub const QCOW2_EXTENSION: &str = "qcow2";
/// Size of the fixed part of a version 3 header; the backing path follows it.
pub const QCOW2_VERSION_3_HEADER_BYTES: usize = 104;

/// The fields of a qcow2 header this module needs.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Qcow2Header {
    /// Format version, 2 or 3.
    pub version: u32,
    /// Path recorded in the header, exactly as stored.
    pub backing_file: Option<String>,
    /// Format recorded for the backing file, when the image has one.
    pub backing_format: Option<String>,
}

/// Why an image could not be read as qcow2.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Qcow2Problem {
    /// The file is shorter than a qcow2 header.
    TooShort {
        /// The length that was read.
        length: usize,
    },
    /// The first four bytes are not the qcow2 magic.
    NotQcow2,
    /// The header names a format version this module does not decode.
    UnsupportedVersion {
        /// The version the header names.
        version: u32,
    },
    /// A recorded offset or length points outside the bytes that were read.
    Malformed {
        /// What the header field names.
        field: &'static str,
    },
}

impl Qcow2Problem {
    /// One operator-facing line.
    #[must_use]
    pub fn render(self) -> String {
        match self {
            Self::TooShort { length } => {
                format!("shorter than a qcow2 header ({length} bytes read)")
            }
            Self::NotQcow2 => "not a qcow2 image (bad magic)".to_string(),
            Self::UnsupportedVersion { version } => {
                format!("qcow2 format version {version} is not supported")
            }
            Self::Malformed { field } => format!("qcow2 header has a malformed {field} field"),
        }
    }
}

impl std::fmt::Display for Qcow2Problem {
    fn fmt(&self, formatter: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        formatter.write_str(&self.render())
    }
}

/// Parse the head of a qcow2 image.
///
/// The header is big-endian. Version 2 records the backing path at byte 8 and
/// nothing about its format; version 3 adds a 32-bit `backing_file_offset` and
/// `backing_file_size` at bytes 8 and 12 and stores the format string at the
/// extended offset given by byte 88, as a four-byte length followed by the text.
///
/// # Errors
///
/// Returns the [`Qcow2Problem`] that explains why `bytes` is not a header this
/// module can decode.
pub fn parse_header(bytes: &[u8]) -> Result<Qcow2Header, Qcow2Problem> {
    if bytes.len() < QCOW2_HEADER_BYTES {
        return Err(Qcow2Problem::TooShort {
            length: bytes.len(),
        });
    }
    if bytes[0..4] != QCOW2_MAGIC {
        return Err(Qcow2Problem::NotQcow2);
    }
    let version = be_u32(bytes, 4);
    match version {
        QCOW2_VERSION_2 => Ok(Qcow2Header {
            version,
            backing_file: c_string(&bytes[8..]).filter(|name| !name.is_empty()),
            backing_format: None,
        }),
        QCOW2_VERSION_3 => {
            let offset = be_u64(bytes, 8);
            let size = be_u32(bytes, 16) as usize;
            // An offset of zero means the image has no backing file; the size
            // is then meaningless. A size of zero with a non-zero offset would
            // describe an empty name, which is treated as no backing file too.
            let backing_file = if offset == 0 || size == 0 {
                None
            } else {
                let start = usize::try_from(offset).map_err(|_| Qcow2Problem::Malformed {
                    field: "backing_file_offset",
                })?;
                let end = start.checked_add(size).ok_or(Qcow2Problem::Malformed {
                    field: "backing_file_size",
                })?;
                // The offset is inside the file, but this module is only given
                // the head of it. A caller that reads [`QCOW2_HEADER_BYTES`]
                // therefore gets a clear error instead of a truncated path. The
                // path itself starts after the fixed 104-byte header.
                if end > bytes.len() || start < QCOW2_VERSION_3_HEADER_BYTES {
                    return Err(Qcow2Problem::Malformed {
                        field: "backing_file_offset",
                    });
                }
                let name = String::from_utf8_lossy(&bytes[start..end])
                    .trim_end_matches('\0')
                    .to_string();
                (!name.is_empty()).then_some(name)
            };
            let backing_format = backing_format(bytes)?;
            Ok(Qcow2Header {
                version,
                backing_file,
                backing_format,
            })
        }
        version => Err(Qcow2Problem::UnsupportedVersion { version }),
    }
}

/// The `backing_file_format` string of a version 3 header.
fn backing_format(bytes: &[u8]) -> Result<Option<String>, Qcow2Problem> {
    // Byte 88 holds the offset of the *extended* header, which starts with a
    // 32-bit features word, a 32-bit format-name length, and the format name.
    let offset = be_u64(bytes, 88);
    if offset == 0 {
        return Ok(None);
    }
    let start = usize::try_from(offset).map_err(|_| Qcow2Problem::Malformed {
        field: "extended_header",
    })?;
    let length_end = start.checked_add(8).ok_or(Qcow2Problem::Malformed {
        field: "extended_header",
    })?;
    if length_end > bytes.len() {
        return Err(Qcow2Problem::Malformed {
            field: "extended_header",
        });
    }
    let length = be_u32(bytes, start + 4) as usize;
    let text_end = length_end
        .checked_add(length)
        .ok_or(Qcow2Problem::Malformed {
            field: "backing_file_format",
        })?;
    if text_end > bytes.len() {
        return Err(Qcow2Problem::Malformed {
            field: "backing_file_format",
        });
    }
    let name = String::from_utf8_lossy(&bytes[length_end..text_end]).to_string();
    Ok((!name.is_empty()).then_some(name))
}

fn be_u32(bytes: &[u8], at: usize) -> u32 {
    u32::from_be_bytes([bytes[at], bytes[at + 1], bytes[at + 2], bytes[at + 3]])
}

fn be_u64(bytes: &[u8], at: usize) -> u64 {
    let mut value = [0_u8; 8];
    value.copy_from_slice(&bytes[at..at + 8]);
    u64::from_be_bytes(value)
}

/// The bytes before the first NUL as UTF-8.
fn c_string(bytes: &[u8]) -> Option<String> {
    let end = bytes.iter().position(|byte| *byte == 0)?;
    Some(String::from_utf8_lossy(&bytes[..end]).to_string())
}

/// Read a qcow2 header from `path`.
///
/// Returns `Ok(None)` for a file that is not a qcow2 image at all, which is not
/// an error: a `.qcow2` name beside a raw file is somebody else's disk, not an
/// overlay that pins a snapshot.
///
/// # Errors
///
/// Returns [`Error::Io`] when the file cannot be read and [`Error::Snapshot`]
/// when it starts like qcow2 but cannot be decoded.
pub fn read_header(path: &Path) -> Result<Option<Qcow2Header>, Error> {
    let bytes = fs::read(path).map_err(|source| Error::io(IoOp::Read, path, source))?;
    if bytes.len() < QCOW2_MAGIC.len() || bytes[0..4] != QCOW2_MAGIC {
        return Ok(None);
    }
    if bytes.len() < QCOW2_HEADER_BYTES {
        return Err(Error::Snapshot(format!(
            "{} is {}",
            path.display(),
            Qcow2Problem::TooShort {
                length: bytes.len()
            }
            .render()
        )));
    }
    parse_header(&bytes)
        .map(Some)
        .map_err(|problem| Error::Snapshot(format!("{}: {}", path.display(), problem.render())))
}

/// One overlay disk and the snapshot base its backing file resolved to.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct OverlayReference {
    /// Overlay image.
    pub overlay: PathBuf,
    /// Backing file as recorded in the header or the metadata record.
    pub backing: String,
    /// The published snapshot the backing file belongs to.
    pub snapshot: String,
    /// `header` when the header named it, `metadata` when only a dependency
    /// record did.
    pub source: OverlaySource,
}

/// Where an overlay reference was found.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum OverlaySource {
    /// The qcow2 header's `backing_file`.
    Header,
    /// A snapshot's `metadata.json` dependency record.
    Metadata,
}

impl OverlaySource {
    /// Lower-case name used in reports.
    #[must_use]
    pub fn display(self) -> &'static str {
        match self {
            Self::Header => "header",
            Self::Metadata => "metadata",
        }
    }
}

/// An overlay that could not be read, kept so the report is not silent.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct OverlayProblem {
    /// File that could not be used.
    pub path: PathBuf,
    /// Why.
    pub detail: String,
}

/// The snapshot id a backing path names, when it names one at all.
///
/// A backing file is resolved against the directory of the overlay, and then
/// relative paths are stripped: an absolute path
/// (`/var/lib/k8labs/k8labs/snapshots/<id>/vm-x.qcow2`) and a relative one
/// (`../snapshots/<id>/vm-x.qcow2`) both end with the same two components. The
/// parent component must be [`SNAPSHOTS_DIR`] and the id must be a well-formed
/// snapshot id; a backing file that is not a snapshot copy yields `None`.
#[must_use]
pub fn snapshot_from_backing(backing: &str, overlay: &Path) -> Option<String> {
    if backing.is_empty() {
        return None;
    }
    let recorded = Path::new(backing);
    let resolved = if recorded.is_absolute() {
        recorded.to_path_buf()
    } else {
        overlay
            .parent()
            .unwrap_or_else(|| Path::new("."))
            .join(recorded)
    };
    let normalised = normalise(&resolved);
    let components: Vec<&OsStr> = normalised.iter().map(OsStr::new).collect();
    if components.len() < 3 {
        return None;
    }
    let id = components[components.len() - 2].to_str()?;
    let parent = components[components.len() - 3].to_str()?;
    (parent == SNAPSHOTS_DIR && is_snapshot_id(id)).then(|| id.to_string())
}

/// Resolve `.` and `..` components without touching the filesystem.
///
/// The filesystem is not consulted because a backing file may legitimately be
/// missing (that is exactly the damage this module reports), and a symlinked
/// parent such as `/var/lib` -> `/usr/lib` would otherwise change the answer.
fn normalise(path: &Path) -> PathBuf {
    let mut parts: Vec<&OsStr> = Vec::new();
    let mut root = false;
    for component in path.components() {
        match component {
            std::path::Component::CurDir => {}
            std::path::Component::ParentDir => {
                parts.pop();
            }
            std::path::Component::RootDir => root = true,
            other => parts.push(other.as_os_str()),
        }
    }
    let joined: PathBuf = parts.iter().collect();
    if root {
        Path::new("/").join(joined)
    } else {
        joined
    }
}

/// A machine name from a VM disk or overlay file name.
///
/// `vm-<machine>.qcow2` and `<machine>-root.qcow2` both name a machine; a file
/// that matches neither keeps its stem, so a bespoke name is still reported by
/// it.
#[must_use]
pub fn machine_from_file(path: &Path) -> Option<String> {
    let name = path.file_name()?.to_str()?;
    let stem = name.strip_suffix(VM_SUFFIX).unwrap_or(name);
    let machine = stem
        .strip_prefix(VM_PREFIX)
        .or_else(|| stem.strip_suffix("-root"))
        .unwrap_or(stem);
    (!machine.is_empty()).then(|| machine.to_string())
}

/// Discover the overlays under `layout` and report what they pin.
#[derive(Debug, Clone)]
pub struct OverlayScanner<'a> {
    /// Directories scanned for qcow2 images, in order.
    pub directories: Vec<PathBuf>,
    layout: &'a SnapshotLayout,
}

impl<'a> OverlayScanner<'a> {
    /// A scanner over `<cluster>/overlay`.
    #[must_use]
    pub fn new(layout: &'a SnapshotLayout) -> Self {
        Self {
            directories: vec![layout.overlay.clone()],
            layout,
        }
    }

    /// Also scan `directory`, which is where the HostAgent keeps its disks.
    #[must_use]
    pub fn with_directory(mut self, directory: impl Into<PathBuf>) -> Self {
        self.directories.push(directory.into());
        self
    }

    /// Every overlay and the snapshot each one pins.
    ///
    /// A file whose backing file does not resolve to a published snapshot is
    /// still reported: an overlay whose base is already gone is damage an
    /// operator has to see, and it must not be mistaken for a disk that pins
    /// nothing. Unreadable files go to the problems list rather than failing
    /// the scan, so one corrupt overlay cannot stop a prune from protecting the
    /// others.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Io`] when a scan directory cannot be listed.
    pub fn scan(&self) -> Result<OverlayScan, Error> {
        let mut scan = OverlayScan::default();
        for directory in &self.directories {
            self.scan_directory(directory, &mut scan)?;
        }
        self.scan_metadata(&mut scan)?;
        scan.dangling = scan
            .references
            .iter()
            .filter(|reference| reference.snapshot.is_empty())
            .cloned()
            .collect();
        scan.references.sort_by(|left, right| {
            left.snapshot
                .cmp(&right.snapshot)
                .then_with(|| left.overlay.cmp(&right.overlay))
        });
        scan.problems
            .sort_by(|left, right| left.path.cmp(&right.path));
        scan.dangling
            .sort_by(|left, right| left.overlay.cmp(&right.overlay));
        Ok(scan)
    }

    fn scan_directory(&self, directory: &Path, scan: &mut OverlayScan) -> Result<(), Error> {
        let entries = match fs::read_dir(directory) {
            Ok(entries) => entries,
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(()),
            Err(source) => return Err(Error::io(IoOp::Read, directory, source)),
        };
        for entry in entries {
            let entry = entry.map_err(|source| Error::io(IoOp::Read, directory, source))?;
            let path = entry.path();
            if path.extension() != Some(OsStr::new(QCOW2_EXTENSION)) || !path.is_file() {
                continue;
            }
            match read_header(&path) {
                Ok(Some(header)) => match header.backing_file {
                    Some(backing) if !backing.is_empty() => {
                        scan.references
                            .push(self.reference(&path, &backing, OverlaySource::Header))
                    }
                    // A standalone qcow2 disk is not an overlay; it pins
                    // nothing.
                    _ => {}
                },
                Ok(None) => {}
                Err(error) => scan.problems.push(OverlayProblem {
                    path,
                    detail: error.report(),
                }),
            }
        }
        Ok(())
    }

    /// Add the references the published snapshots record about themselves.
    fn scan_metadata(&self, scan: &mut OverlayScan) -> Result<(), Error> {
        let entries = match fs::read_dir(&self.layout.snapshots) {
            Ok(entries) => entries,
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(()),
            Err(source) => return Err(Error::io(IoOp::Read, &self.layout.snapshots, source)),
        };
        for entry in entries {
            let entry =
                entry.map_err(|source| Error::io(IoOp::Read, &self.layout.snapshots, source))?;
            let Ok(id) = entry.file_name().into_string() else {
                continue;
            };
            if !is_snapshot_id(&id) || !entry.path().is_dir() {
                continue;
            }
            // A snapshot whose metadata does not parse is reported by the
            // listing and by verification; retention treats it as untrusted on
            // its own, so recording the error here would only repeat it.
            let Ok(metadata) = super::SnapshotMetadata::read(&entry.path()) else {
                continue;
            };
            for dependency in &metadata.dependencies {
                if !is_snapshot_id(&dependency.snapshot) {
                    continue;
                }
                let overlay = PathBuf::from(&dependency.overlay);
                let overlay = if overlay.is_absolute() {
                    overlay
                } else {
                    self.layout.cluster_dir.join(&overlay)
                };
                scan.references.push(OverlayReference {
                    overlay,
                    backing: format!(
                        "{SNAPSHOTS_DIR}/{}/{}",
                        dependency.snapshot,
                        super::create::vm_file_name(&dependency.machine)
                    ),
                    snapshot: dependency.snapshot.clone(),
                    source: OverlaySource::Metadata,
                });
            }
        }
        Ok(())
    }

    /// Build the reference for `overlay`, resolving `backing`.
    fn reference(&self, overlay: &Path, backing: &str, source: OverlaySource) -> OverlayReference {
        // The path is resolved against the overlay's own directory first, which
        // is what qemu does; when that names nothing (a relative header written
        // against another working directory), the same id is searched for in
        // the snapshot directory, so a header that moved with its tree still
        // protects its base.
        let snapshot =
            snapshot_from_backing(backing, overlay).or_else(|| self.find_by_file_name(backing));
        OverlayReference {
            overlay: overlay.to_path_buf(),
            backing: backing.to_string(),
            snapshot: snapshot.unwrap_or_default(),
            source,
        }
    }

    /// The snapshot id whose directory holds a file named like `backing`.
    ///
    /// This is the fallback for a backing path that does not resolve: a header
    /// written on a host whose snapshot root has since moved still names
    /// `vm-<machine>.qcow2`, and a machine name is unique inside the store, so
    /// the id is recovered from the file name. When several snapshots hold the
    /// same machine the newest is used, because it is the one the disk was most
    /// plausibly built on; the older ones then follow the normal retention
    /// rules.
    fn find_by_file_name(&self, backing: &str) -> Option<String> {
        let machine = machine_from_file(Path::new(backing))?;
        let file = format!("{VM_PREFIX}{machine}{VM_SUFFIX}");
        let mut matching: Vec<String> = Vec::new();
        for entry in fs::read_dir(&self.layout.snapshots).ok()?.flatten() {
            let Ok(id) = entry.file_name().into_string() else {
                continue;
            };
            if is_snapshot_id(&id) && entry.path().join(&file).is_file() {
                matching.push(id);
            }
        }
        matching.sort();
        matching.pop()
    }
}

/// What a scan found.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct OverlayScan {
    /// Every overlay and the snapshot it names.
    pub references: Vec<OverlayReference>,
    /// Overlays whose base is not a published snapshot.
    pub dangling: Vec<OverlayReference>,
    /// Files that could not be read as qcow2.
    pub problems: Vec<OverlayProblem>,
}

impl OverlayScan {
    /// Snapshot ids an overlay pins, deduplicated.
    #[must_use]
    pub fn pinned(&self) -> BTreeMap<String, Vec<PathBuf>> {
        let mut pinned: BTreeMap<String, Vec<PathBuf>> = BTreeMap::new();
        for reference in &self.references {
            if reference.snapshot.is_empty() {
                continue;
            }
            pinned
                .entry(reference.snapshot.clone())
                .or_default()
                .push(reference.overlay.clone());
        }
        pinned
    }

    /// Whether `id` is pinned by any overlay.
    #[must_use]
    pub fn pins(&self, id: &str) -> bool {
        self.references
            .iter()
            .any(|reference| reference.snapshot == id && !reference.snapshot.is_empty())
    }

    /// The overlays that pin `id`.
    #[must_use]
    pub fn overlays_for(&self, id: &str) -> Vec<&Path> {
        self.references
            .iter()
            .filter(|reference| reference.snapshot == id)
            .map(|reference| reference.overlay.as_path())
            .collect()
    }
}

/// Scan the cluster's overlay directories for references.
///
/// # Errors
///
/// Returns [`Error::Io`] when a directory cannot be listed.
pub fn scan(layout: &SnapshotLayout, host_state: Option<&Path>) -> Result<OverlayScan, Error> {
    let mut scanner = OverlayScanner::new(layout);
    if let Some(host_state) = host_state {
        scanner = scanner.with_directory(host_state.join("vms"));
    }
    scanner.scan()
}

#[cfg(test)]
pub(crate) mod fixtures;
#[cfg(test)]
mod tests;
