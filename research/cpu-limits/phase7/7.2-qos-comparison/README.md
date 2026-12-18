# Phase 7.2 historical workload

Print the preserved workload design with
`go run ./cmd/cpu-phase7-workloads --plan --topic 7.2`. Analyze a supplied
historical JSON artifact with `go run ./cmd/cpu-phase7-workloads --input FILE`.
The output is descriptive and unqualified. The Go entry point does not create
Pods, change a node or generate live campaign traffic. Original recorded
measurements remain identified in ../STATUS.md.
