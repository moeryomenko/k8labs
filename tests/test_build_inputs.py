"""Contracts for the inputs the retired Taskfile workflow depended on.

The Taskfile is gone: the lifecycle is the `k8labs` binary. Two invariants it
guarded are still real, because the CLI and the bake container read the same
files, so they are checked here against their new owners:

* the Kind node image is digest-pinned in `kind.yaml` and in the lock, never a
  mutable tag;
* the bake container builds the Cloud Hypervisor Packer plugin from the exact
  commit the lock pins, by fetching that commit and re-checking `HEAD`.

The Python lifecycle modules this workflow used to call are covered by their own
tests; the Rust CLI has its own suite (`cargo test`).
"""

from __future__ import annotations

from pathlib import Path

import yaml

ROOT = Path(__file__).parents[1]
KIND_CONFIG = (ROOT / "kind.yaml").read_text(encoding="utf-8")
BAKE_CONTAINERFILE = (ROOT / "bake" / "Containerfile").read_text(encoding="utf-8")
LOCK = yaml.safe_load((ROOT / "versions.lock.yaml").read_text(encoding="utf-8"))


def test_kind_node_image_is_digest_pinned() -> None:
    assert "kindest/node:v1.37.0@sha256:" in KIND_CONFIG
    assert "@sha256:" in LOCK["kind"]["node_image"]


def test_kind_config_names_the_owned_management_cluster() -> None:
    assert "name: k8labs-mgmt" in KIND_CONFIG


def test_bake_container_fetches_and_verifies_the_locked_plugin_commit() -> None:
    assert "ARG PACKER_PLUGIN_REF" in BAKE_CONTAINERFILE
    assert 'git fetch --depth 1 origin "${PACKER_PLUGIN_REF}"' in BAKE_CONTAINERFILE
    assert 'test "$(git rev-parse HEAD)" = "${PACKER_PLUGIN_REF}"' in BAKE_CONTAINERFILE
    assert "git clone --depth 1 --branch" not in BAKE_CONTAINERFILE


def test_the_bake_container_pins_the_cloud_hypervisor_release() -> None:
    assert "ARG CH_VERSION=" in BAKE_CONTAINERFILE
    assert LOCK["cloud_hypervisor"]["version"] in BAKE_CONTAINERFILE


def test_no_root_taskfile_remains() -> None:
    assert not (ROOT / "Taskfile.yml").exists(), (
        "the root Taskfile is retired; the lifecycle is the k8labs binary"
    )
