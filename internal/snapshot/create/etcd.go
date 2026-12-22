package create

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
)

const (
	// NodeShell is the shell used inside the Kind node container.
	NodeShell = "sh"
	// EtcdUTL is the etcd restore utility path inside the etcd image.
	EtcdUTL = "/usr/local/bin/etcdutl"
	// EtcdColumnHash is the diagnostic HASH column title.
	EtcdColumnHash = "HASH"
	// EtcdColumnRevision is the snapshot revision column title.
	EtcdColumnRevision = "REVISION"
	// EtcdColumnTotalKeys is the snapshot key count column title.
	EtcdColumnTotalKeys = "TOTAL KEYS"
	// EtcdColumnTotalSize is the snapshot byte size column title.
	EtcdColumnTotalSize = "TOTAL SIZE"
	// EtcdContainerIDCommand finds the etcd container inside a Kind node.
	EtcdContainerIDCommand = "crictl ps -q --name etcd"
	// EtcdManifestPath is the etcd static pod manifest inside the node.
	EtcdManifestPath = "/etc/kubernetes/manifests/etcd.yaml"
)

// RequiredEtcdColumns returns the columns etcdutl status must report.
func RequiredEtcdColumns() []string {
	return []string{EtcdColumnRevision, EtcdColumnTotalKeys, EtcdColumnTotalSize}
}

// EtcdAuth is the etcd client authentication inside a Kind node.
type EtcdAuth struct {
	Endpoint string
	CACert   string
	Cert     string
	Key      string
}

// DefaultEtcdAuth returns the kubeadm static-pod etcd client paths.
func DefaultEtcdAuth() EtcdAuth {
	return EtcdAuth{
		Endpoint: "https://127.0.0.1:2379",
		CACert:   "/etc/kubernetes/pki/etcd/ca.crt",
		Cert:     "/etc/kubernetes/pki/etcd/server.crt",
		Key:      "/etc/kubernetes/pki/etcd/server.key",
	}
}

// Flags returns the etcdctl authentication flags in command order.
func (a EtcdAuth) Flags() []string {
	return []string{
		"--endpoints", a.Endpoint,
		"--cacert", a.CACert,
		"--cert", a.Cert,
		"--key", a.Key,
	}
}

// EtcdContainerSpec returns `podman exec <node> crictl ps -q --name etcd`.
func EtcdContainerSpec(node, podman string) CommandSpec {
	return CommandSpec{
		Program: podman,
		Args:    []string{commandExec, node, "crictl", "ps", "-q", "--name", "etcd"},
	}
}

// EtcdInspectSpec returns `podman exec <node> crictl inspect <container>`.
func EtcdInspectSpec(node, podman, container string) CommandSpec {
	return CommandSpec{
		Program: podman,
		Args:    []string{commandExec, node, "crictl", "inspect", container},
	}
}

// EtcdManifestSpec returns `podman exec <node> cat .../etcd.yaml`.
func EtcdManifestSpec(node, podman string) CommandSpec {
	return CommandSpec{
		Program: podman,
		Args:    []string{commandExec, node, "cat", EtcdManifestPath},
	}
}

// NodeShellSpec returns `podman exec <node> sh -c <script>`.
func NodeShellSpec(node, podman, script string) CommandSpec {
	return CommandSpec{
		Program: podman,
		Args:    []string{commandExec, node, NodeShell, "-c", script},
	}
}

// CopyIntoSpec returns `podman cp <source> <node>:<path>`.
func CopyIntoSpec(node, podman, source, path string) CommandSpec {
	return CommandSpec{
		Program: podman,
		Args:    []string{"cp", source, node + ":" + path},
	}
}

// CopyOutSpec returns `podman cp <node>:<path> <destination>`.
func CopyOutSpec(node, podman, path, destination string) CommandSpec {
	return CommandSpec{
		Program: podman,
		Args:    []string{"cp", node + ":" + path, destination},
	}
}

// SnapshotSaveScript saves an etcd snapshot inside the etcd mount namespace.
func SnapshotSaveScript(etcdPID uint32, auth EtcdAuth, path string) string {
	return fmt.Sprintf(
		"nsenter -t %d -m -- etcdctl %s snapshot save %s",
		etcdPID,
		strings.Join(auth.Flags(), " "),
		ShellQuote(path),
	)
}

// SnapshotStatusScript reads the saved snapshot revision and size.
func SnapshotStatusScript(etcdPID uint32, path string) string {
	return fmt.Sprintf(
		"nsenter -t %d -m -- %s snapshot status %s -w table",
		etcdPID,
		EtcdUTL,
		ShellQuote(path),
	)
}

// EtcdUTLPath returns the etcdutl path visible in the etcd namespace.
func EtcdUTLPath(_ uint32) string {
	return EtcdUTL
}

// EtcdStatus is the parsed etcdutl snapshot status table.
type EtcdStatus struct {
	Hash     string
	Revision uint64
	Keys     uint64
	Size     uint64
}

// ParseStatusTable parses `etcdutl snapshot status -w table` output.
func ParseStatusTable(document string) (EtcdStatus, error) {
	rows := statusRows(document)
	if len(rows) == 0 {
		return EtcdStatus{}, errors.New("etcdutl snapshot status printed no table")
	}

	if len(rows) < 2 {
		return EtcdStatus{}, errors.New("etcdutl snapshot status printed no row")
	}

	header, value := rows[0], rows[1]

	for _, name := range RequiredEtcdColumns() {
		if indexOfCell(header, name) < 0 {
			return EtcdStatus{}, fmt.Errorf(
				"etcdutl snapshot status did not report the %s column: %s",
				name,
				document,
			)
		}
	}

	revision, err := numericColumn(header, value, document, EtcdColumnRevision)
	if err != nil {
		return EtcdStatus{}, err
	}

	keys, err := numericColumn(header, value, document, EtcdColumnTotalKeys)
	if err != nil {
		return EtcdStatus{}, err
	}

	return EtcdStatus{
		Hash:     cellValue(header, value, EtcdColumnHash),
		Revision: revision,
		Keys:     keys,
		Size:     ParseSize(cellValue(header, value, EtcdColumnTotalSize)),
	}, nil
}

func statusRows(document string) [][]string {
	var rows [][]string

	for line := range strings.SplitSeq(document, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "│") && !strings.HasPrefix(line, "|") {
			continue
		}

		trimmed := strings.Trim(line, "│|")
		parts := strings.FieldsFunc(trimmed, func(character rune) bool {
			return character == '│' || character == '|'
		})

		row := make([]string, 0, len(parts))

		for _, part := range parts {
			part = strings.TrimSpace(part)
			if part != "" {
				row = append(row, part)
			}
		}

		if len(row) > 0 {
			rows = append(rows, row)
		}
	}

	return rows
}

func indexOfCell(row []string, name string) int {
	for index, cell := range row {
		if cell == name {
			return index
		}
	}

	return -1
}

func cellValue(header, value []string, name string) string {
	index := indexOfCell(header, name)
	if index < 0 || index >= len(value) {
		return ""
	}

	return value[index]
}

func numericColumn(header, value []string, document, name string) (uint64, error) {
	raw := cellValue(header, value, name)
	if raw == "" && indexOfCell(header, name) >= 0 &&
		indexOfCell(header, name) >= len(value) {
		return 0, fmt.Errorf("missing %s column in %s", name, document)
	}

	number, err := strconv.ParseUint(strings.ReplaceAll(raw, ",", ""), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s %q is not a number in %s", name, raw, document)
	}

	return number, nil
}

// ParseSize parses etcdutl byte strings such as `1.1 MB`.
func ParseSize(value string) uint64 {
	value = strings.TrimSpace(value)
	index := strings.IndexFunc(value, func(character rune) bool {
		return (character < '0' || character > '9') && character != '.'
	})

	if index < 0 {
		number, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			return 0
		}

		return number
	}

	number, err := strconv.ParseFloat(value[:index], 64)
	if err != nil {
		return 0
	}

	product := number * sizeMultiplier(strings.TrimSpace(value[index:]))
	if product <= 0 || math.IsNaN(product) || math.IsInf(product, 0) {
		return 0
	}

	if product >= math.MaxUint64 {
		return math.MaxUint64
	}

	return uint64(product)
}

func sizeMultiplier(unit string) float64 {
	switch unit {
	case "", "B":
		return 1
	case "kB":
		return 1_000
	case "MB":
		return 1_000_000
	case "GB":
		return 1_000_000_000
	case "TB":
		return 1_000_000_000_000
	case "KiB":
		return 1024
	case "MiB":
		return 1_048_576
	case "GiB":
		return 1_073_741_824
	case "TiB":
		return 1_099_511_627_776
	default:
		return 1
	}
}

// ParseEtcdPID returns the last parseable pid in crictl inspect output.
func ParseEtcdPID(document string) (uint32, bool) {
	const marker = `"pid":`

	var (
		pid   uint32
		found bool
	)

	for index := 0; index < len(document); {
		offset := strings.Index(document[index:], marker)
		if offset < 0 {
			break
		}

		start := index + offset + len(marker)
		rest := strings.TrimLeftFunc(document[start:], unicode.IsSpace)

		end := 0
		for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
			end++
		}

		if end > 0 {
			if parsed, err := strconv.ParseUint(rest[:end], 10, 32); err == nil {
				pid = uint32(parsed) // #nosec G115 -- ParseUint with bitSize 32 fits uint32.
				found = true
			}
		}

		index = start
	}

	return pid, found
}

// ParseMemberName reads `--name=` from an etcd static pod manifest.
func ParseMemberName(manifest string) (string, bool) {
	for line := range strings.SplitSeq(manifest, "\n") {
		title := strings.TrimSpace(line)

		value, ok := cutExactPrefix(title, "- --name=")
		if ok && value != "" {
			return value, true
		}
	}

	return "", false
}

// ParsePeerURL reads `--initial-advertise-peer-urls=` from an etcd manifest.
func ParsePeerURL(manifest string) (string, bool) {
	for line := range strings.SplitSeq(manifest, "\n") {
		title := strings.TrimSpace(line)

		value, ok := cutExactPrefix(title, "- --initial-advertise-peer-urls=")
		if ok && value != "" {
			return value, true
		}
	}

	return "", false
}

func cutExactPrefix(value, prefix string) (string, bool) {
	if !strings.HasPrefix(value, prefix) {
		return "", false
	}

	return strings.TrimSpace(strings.TrimPrefix(value, prefix)), true
}

// ParseServerVersion reads the `Server version` trailer from snapshot save.
func ParseServerVersion(document string) (string, bool) {
	for line := range strings.SplitSeq(document, "\n") {
		value, ok := cutExactPrefix(strings.TrimSpace(line), "Server version ")
		if ok && value != "" {
			return value, true
		}
	}

	return "", false
}
