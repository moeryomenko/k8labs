package labcli

const (
	trueText = "true"
)

const (
	commandCluster  = "cluster"
	deleteAction    = "delete"
	pruneCommand    = "prune"
	commandSnapshot = "snapshot"
)

const (
	outputTable = "table"
	outputJSON  = "json"
)

const (
	restorePrompt  = "prompt"
	restoreRestore = "restore"
	restoreFresh   = "fresh"
)

const (
	restorePathEtcd         = "etcd"
	restorePathCheck        = "check"
	restorePathKindRecreate = "kind-recreate"
)

const (
	defaultRetentionKeep = 3
	zeroKeepError        = "validation error: --keep must be greater than zero; use `snapshot delete <id>` to remove a specific snapshot"
)

const (
	jsonPreviewUnavailable    = "JSON preview unavailable"
	invalidOutputFormatError  = "invalid output format"
	invalidSnapshotIDError    = "invalid snapshot ID"
	contradictoryRestoreError = "contradictory restore options"
	invalidRestoreModeError   = "invalid restore mode"
	invalidRestorePathError   = "invalid restore path"
	explicitEmptyClusterError = "validation error: explicit cluster is empty"
)
