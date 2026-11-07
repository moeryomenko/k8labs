//! Byte-exact qcow2 writers and a minimal store, shared by the tests of the
//! overlay, prune, and retention modules.
//!
//! The headers are built the way qemu builds them — v2 stores a fixed-size
//! path at byte 8, v3 stores the path and the backing format in the extended
//! area — so the decoder is exercised on the real layout.

use std::fs;

use super::QCOW2_MAGIC;
use crate::snapshot::create::vm_file_name;
use crate::snapshot::SnapshotManager;

/// A qcow2 v2 header with a fixed-size backing path at byte 8.
pub(crate) fn qcow2_v2(backing: &str) -> Vec<u8> {
    let mut bytes = vec![0_u8; 512];
    bytes[0..4].copy_from_slice(&QCOW2_MAGIC);
    bytes[4..8].copy_from_slice(&2_u32.to_be_bytes());
    let name = backing.as_bytes();
    assert!(name.len() < 100, "v2 backing path must fit");
    bytes[8..8 + name.len()].copy_from_slice(name);
    bytes
}

/// A qcow2 v3 header with the backing path and format in the extended area.
pub(crate) fn qcow2_v3(backing: &str, format: &str) -> Vec<u8> {
    let mut bytes = vec![0_u8; 512];
    bytes[0..4].copy_from_slice(&QCOW2_MAGIC);
    bytes[4..8].copy_from_slice(&3_u32.to_be_bytes());
    // The header is 104 bytes for v3; the backing path follows it.
    let backing_offset = 104_u64;
    bytes[8..16].copy_from_slice(&backing_offset.to_be_bytes());
    bytes[16..20].copy_from_slice(&(backing.len() as u32).to_be_bytes());
    let start = backing_offset as usize;
    bytes[start..start + backing.len()].copy_from_slice(backing.as_bytes());
    // The extended header follows the backing name, eight-byte aligned.
    let extended = ((start + backing.len()).div_ceil(8) * 8) as u64;
    bytes[88..96].copy_from_slice(&extended.to_be_bytes());
    let extended_start = extended as usize;
    bytes[extended_start..extended_start + 4].copy_from_slice(&1_u32.to_be_bytes());
    bytes[extended_start + 4..extended_start + 8]
        .copy_from_slice(&(format.len() as u32).to_be_bytes());
    let text = extended_start + 8;
    bytes[text..text + format.len()].copy_from_slice(format.as_bytes());
    bytes
}

/// A qcow2 v3 header for a standalone image: no backing file at all.
pub(crate) fn qcow2_v3_standalone() -> Vec<u8> {
    let mut bytes = vec![0_u8; 512];
    bytes[0..4].copy_from_slice(&QCOW2_MAGIC);
    bytes[4..8].copy_from_slice(&3_u32.to_be_bytes());
    bytes
}

/// A manager with the overlay directory created.
pub(crate) fn manager() -> (tempfile::TempDir, SnapshotManager) {
    let root = tempfile::tempdir().expect("temp dir");
    let manager = SnapshotManager::new(root.path(), "k8labs");
    manager.ensure_layout().expect("layout");
    (root, manager)
}

/// Create a published snapshot directory holding one VM disk copy.
pub(crate) fn snapshot_with_disk(manager: &SnapshotManager, id: &str, machine: &str) {
    let directory = manager.layout().snapshot_dir(id);
    fs::create_dir_all(&directory).expect("snapshot");
    fs::write(directory.join(vm_file_name(machine)), b"backing bytes").expect("disk copy");
}
