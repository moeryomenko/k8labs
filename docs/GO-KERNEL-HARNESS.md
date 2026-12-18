# Kernel build harness qualification

`scripts/build-kernel.sh` calls the Go kernel build harness. The harness checks
its config, immutable source and image pins, Git LFS availability and rules,
release policy, reproducible recipe, recorded NVR, and present hash-pinned
artifacts. It does not build or sign a kernel. The wrapper still requires two
clean builds and an operator-approved HSM-signed release outside this script.

The current checkout is blocked from this historical release: the normalized
`configs/fedora-44-kernel.config-fragment` SHA256 is
`10439acae69a6977f7e621f5b4a6368de14af04b4b14e0da824552c718e6ede8`, while
`kernel_build_lock.yaml` records
`46c58e1ac6d6a7162a38f31d42ffeda13e5820e800add2dff49dd03505b59497`.
The recorded NVR uses the latter digest. `--check` now rejects this drift;
the historical lock and evidence were not rewritten. Resolve it through a
separately reviewed build and release process before relying on the harness.

Run the isolated tests with:

```sh
go test -count=1 ./cmd/kernel-build-harness
```
