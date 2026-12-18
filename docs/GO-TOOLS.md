# Go workspace and development tools

The workspace uses Go 1.27.5 and includes the application module and the
separate `github.com/moeryomenko/k8labs/tools` module. Use `go tool` from
the repository root; the workspace resolves the tools without installing
executables globally. For example:

```sh
go tool golangci-lint version
go tool golangci-lint run ./...
go tool -n goimports
go tool -n golines
go tool -n gofumpt
go tool -n gotestsum
```

The tool module pins these direct dependencies; `tools/go.sum` and
`go.work.sum` contain the checksums for their resolved graphs. Licenses here
refer to the named projects; their dependencies retain their own licenses.

| Tool | Version | Upstream source | License |
| --- | --- | --- | --- |
| golangci-lint | v2.16.0 | https://github.com/golangci/golangci-lint | GPL-3.0 |
| golines | v0.13.0 | https://github.com/segmentio/golines | MIT |
| goimports | x/tools v0.54.0 | https://go.googlesource.com/tools | BSD-3-Clause |
| gotestsum | v1.13.0 | https://github.com/gotestyourself/gotestsum | Apache-2.0 |
| gofumpt | v0.12.0 | https://github.com/mvdan/gofumpt | BSD-3-Clause |

Run `make help` to list the development targets. `make build` writes the
three binaries to `bin/`; `make test` runs race-enabled tests and writes
`coverage.out`. Set `TEST`, `COUNT`, `TIMEOUT`, `RACE_DETECTOR`, or
`COVER_FILE` to change the test selection and options. `make cover` also
writes `coverage.html`. `make lint` reads the tree; `make lint-fix` and
`make fmt` modify source. `make tidy` updates both module graphs, and
`make verify` runs the full verification, parity and install fixtures.
Install only to a chosen destination with `make install PREFIX=/path`.
`make clean` removes only its named binaries and coverage files.

The workspace replaces an old transitive `google.golang.org/genproto` parent
module with a newer version from the same upstream. The old module still
contained packages now supplied by the separately versioned RPC module and
otherwise causes ambiguous imports when the tool and application graphs are
combined. The application dependency graph selects the same versions with
and without the workspace; check it again after changing either graph.

The application uses Kubernetes v0.37.4 modules to match the v1.37 lab and
the current controller-runtime series, while keeping the existing
Reconciler.io revision. Its CAPH Go client module is v0.3.19. The
`api/agent/v1` files in v0.3.19 and the locked v0.3.17 provider source are
byte-identical; this changes neither `versions.lock.yaml` nor the provider
deployed to a lab. The locked provider remains the authority for deployment.
The normal Go module checksum verification applies to both modules.

HostAgent OpenSSH key generation uses `golang.org/x/crypto` v0.61.0 from
https://go.googlesource.com/crypto (commit
`f33c338f61b1cad377791ecdce4b6579c668a2cc`), under the BSD 3-Clause license.
Its module checksum is `h1:+NM0C+V6ik1W6g+IfnOCluS/oMe9xRcsUPWL5QRmLqU=`.
