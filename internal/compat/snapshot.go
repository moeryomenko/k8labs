package compat

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/moeryomenko/k8labs/internal/config"
	"github.com/moeryomenko/k8labs/internal/snapshot"
)

type verifyLine struct {
	Snapshot string   `json:"snapshot"`
	OK       bool     `json:"ok"`
	Verified bool     `json:"verified"`
	Problems []string `json:"problems"`
}

func verifySnapshots(cmd *cobra.Command, args []string) error {
	started := time.Now()
	defer timing(cmd, "snapshot verify", started)

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}

	explicit, _ := cmd.Flags().GetString("config")

	c, _, err := config.Discover(explicit, cwd)
	if err != nil {
		return err
	}

	name, err := selectedCluster(cmd, c)
	if err != nil {
		return err
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}

	store := config.ExpandPath(c.Global.SnapshotDir, cwd, home)

	ids, err := verifySnapshotIDs(name, store, args)
	if err != nil {
		return err
	}

	lines, damaged := verifySnapshotLinesResult(store, name, ids)

	damageErr := snapshotDamageError(damaged)
	if err := printSnapshotVerification(cmd, lines, damageErr); err != nil {
		return err
	}

	if len(damaged) == 0 {
		snapshotInfo(cmd, len(lines))
	}

	return damageErr
}

func verifySnapshotIDs(name, store string, args []string) ([]string, error) {
	var ids []string

	if len(args) == 1 {
		id := args[0]
		if err := validateSnapshotSelection(name, store, id); err != nil {
			return nil, err
		}

		ids = []string{id}
	} else {
		entries, err := os.ReadDir(filepath.Join(store, name, "snapshots"))
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}

		for _, entry := range entries {
			if _, err := time.Parse("2006-01-02T15-04-05Z", entry.Name()); err == nil {
				if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
					return nil, fmt.Errorf("snapshot error: snapshot %s is not a real directory", entry.Name())
				}

				ids = append(ids, entry.Name())
			}
		}
	}

	return ids, nil
}

func verifySnapshotLinesResult(store, name string, ids []string) (lines []verifyLine, damaged []string) {
	lines = make([]verifyLine, 0, len(ids))
	for _, id := range ids {
		problems := snapshotVerifyProblems(store, name, id)

		line := verifyLine{
			Snapshot: id,
			OK:       len(problems) == 0,
			Verified: len(problems) == 0,
			Problems: problems,
		}
		if len(problems) > 0 {
			damaged = append(damaged, id)
		}

		lines = append(lines, line)
	}

	return lines, damaged
}

const (
	snapshotMetadataName = "metadata.json"
	snapshotJournalName  = "journal.json"
	snapshotReadLimit    = 4 << 20
)

func snapshotVerifyProblems(store, cluster, id string) []string {
	directory := filepath.Join(store, cluster, "snapshots", id)

	root, err := os.OpenRoot(directory)
	if err != nil {
		return []string{snapshotReadError(filepath.Join(directory, snapshotMetadataName), err)}
	}

	defer func() { _ = root.Close() }()

	metadataPath := filepath.Join(directory, snapshotMetadataName)

	metadata, problem := loadSnapshotMetadata(root, metadataPath)
	if problem != "" {
		return []string{problem}
	}

	if metadata.ID != id || metadata.Cluster != cluster {
		return []string{"invalid snapshot identity or metadata"}
	}

	return snapshotFileProblems(root, metadata)
}

func loadSnapshotMetadata(root *os.Root, path string) (metadata snapshot.Metadata, problem string) {
	metadata = snapshot.Metadata{}

	data, err := snapshotReadFile(root, snapshotMetadataName)
	if err != nil {
		return metadata, snapshotReadError(path, err)
	}

	if err = decodeSnapshotJSON(data, &metadata); err != nil {
		return metadata, fmt.Sprintf("snapshot error: invalid snapshot metadata %s: %v", path, err)
	}

	if err = validateSnapshotMetadata(metadata); err != nil {
		return metadata, "snapshot error: " + err.Error()
	}

	return metadata, ""
}

func decodeSnapshotJSON(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(target); err != nil {
		return err
	}

	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return fmt.Errorf("trailing JSON")
	}

	return nil
}

func validateSnapshotMetadata(metadata snapshot.Metadata) error {
	if invalidMetadataIdentity(metadata) || len(metadata.Kind) == 0 {
		return errors.New("invalid snapshot v2 metadata")
	}

	if err := validateSnapshotNested(metadata); err != nil {
		return err
	}

	if err := validateSnapshotRawRecords(metadata); err != nil {
		return err
	}

	return nil
}

func invalidMetadataIdentity(metadata snapshot.Metadata) bool {
	return metadata.SchemaVersion != 2 || metadata.ID == "" || metadata.Cluster == "" ||
		(metadata.Status != statusComplete && metadata.Status != "failed") ||
		metadata.Paths.Etcd == "" || metadata.Paths.KindConfig == "" ||
		metadata.Paths.CAPIState == "" || metadata.Paths.Journal == "" ||
		len(metadata.Etcd) == 0
}

func validateSnapshotNested(metadata snapshot.Metadata) error {
	if metadata.KindCluster == "" || metadata.ToolVersion == "" {
		return errors.New("missing snapshot identity")
	}

	checks := []struct {
		data json.RawMessage
		keys []string
	}{
		{metadata.Etcd, []string{"file", "member", "peer_url", "endpoint", "revision", "keys", "size", "server_version"}},
		{metadata.Kind, []string{"name", "node", "config_file", "config_sha256"}},
	}
	for _, check := range checks {
		var object map[string]json.RawMessage
		if err := json.Unmarshal(check.data, &object); err != nil || object == nil {
			return errors.New("invalid snapshot object")
		}

		for _, key := range check.keys {
			if _, ok := object[key]; !ok {
				return fmt.Errorf("missing snapshot field %s", key)
			}
		}
	}

	return nil
}

func validateSnapshotRawRecords(metadata snapshot.Metadata) error {
	if hasJSONValue(metadata.KindPKI) {
		var pki struct {
			File string `json:"file"`
		}
		if err := json.Unmarshal(metadata.KindPKI, &pki); err != nil || pki.File == "" ||
			metadata.Paths.KindPKI == nil || *metadata.Paths.KindPKI != pki.File {
			return errors.New("invalid PKI metadata")
		}
	}

	if hasJSONValue(metadata.VMDisks) {
		var disks []struct {
			File string `json:"file"`
		}
		if err := json.Unmarshal(metadata.VMDisks, &disks); err != nil {
			return errors.New("invalid VM disk metadata")
		}
	}

	return nil
}

func hasJSONValue(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && string(trimmed) != "null"
}

func loadSnapshotJournal(root *os.Root, path, cluster, id string) (journal snapshot.Journal, problem string) {
	journal = snapshot.Journal{}

	data, err := snapshotReadFile(root, snapshotJournalName)
	if err != nil {
		return journal, snapshotReadError(path, err)
	}

	if err = decodeSnapshotJSON(data, &journal); err != nil {
		return journal, fmt.Sprintf("snapshot error: invalid journal %s: %v", path, err)
	}

	if journal.SchemaVersion != 1 {
		return journal, fmt.Sprintf(
			"snapshot error: journal %s has schema_version %d; this build requires 1",
			path,
			journal.SchemaVersion,
		)
	}

	if journal.Snapshot == "" || journal.Cluster == "" || journal.Phase == "" ||
		journal.Snapshot != id || journal.Cluster != cluster {
		return journal, fmt.Sprintf("snapshot error: invalid journal %s", path)
	}

	return journal, ""
}

func snapshotJournalComplete(journal snapshot.Journal) bool {
	return journal.Phase == statusComplete && journal.LastCompleted == "completed"
}

func journalIncompleteProblem(journal snapshot.Journal) string {
	return fmt.Sprintf(
		"journal: phase %s at the %s step, so the snapshot was never completed",
		journalPhaseDebug(journal.Phase),
		journal.Current,
	)
}

func journalPhaseDebug(phase string) string {
	switch phase {
	case "running":
		return "Running"
	case statusComplete:
		return "Complete"
	case "failed":
		return "Failed"
	default:
		return phase
	}
}

func snapshotReadFile(root *os.Root, name string) ([]byte, error) {
	if err := rejectSnapshotPath(root, name); err != nil {
		return nil, err
	}

	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}

	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil {
		return nil, err
	}

	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not regular", name)
	}

	data, err := io.ReadAll(io.LimitReader(file, snapshotReadLimit+1))
	if err != nil {
		return nil, err
	}

	if len(data) > snapshotReadLimit {
		return nil, fmt.Errorf("%s exceeds metadata size limit", name)
	}

	return data, nil
}

func rejectSnapshotPath(root *os.Root, name string) error {
	if invalidSnapshotPath(name) {
		return fmt.Errorf("invalid snapshot path %q", name)
	}

	parts := strings.Split(filepath.ToSlash(name), "/")
	for index, part := range parts {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("invalid snapshot path %q", name)
		}

		prefix := strings.Join(parts[:index+1], "/")

		info, err := root.Lstat(prefix)
		if err != nil {
			return err
		}

		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink in snapshot path %s", prefix)
		}
	}

	return nil
}

func invalidSnapshotPath(name string) bool {
	return name == "" || filepath.IsAbs(name) || filepath.Clean(name) != name ||
		name == ".." || strings.HasPrefix(name, "../")
}

func snapshotReadError(path string, err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Sprintf("failed to read %s\n  caused by: No such file or directory (os error 2)", path)
	case errors.Is(err, fs.ErrPermission):
		return fmt.Sprintf("failed to read %s\n  caused by: Permission denied (os error 13)", path)
	default:
		return fmt.Sprintf("failed to read %s\n  caused by: %v", path, err)
	}
}

func snapshotFileProblems(root *os.Root, metadata snapshot.Metadata) []string {
	problems := []string{}

	seen := map[string]bool{}
	for _, file := range metadata.Files {
		if invalidSnapshotFile(file.Name) || seen[file.Name] || file.Size == 0 {
			problems = append(problems, fmt.Sprintf("invalid snapshot file %q", file.Name))
			continue
		}

		seen[file.Name] = true
		if problem, ok := verifySnapshotFile(root, file); !ok {
			problems = append(problems, problem)
		}
	}

	problems = append(problems, missingSnapshotInputs(metadata, seen)...)

	return problems
}

func invalidSnapshotFile(name string) bool {
	return name == "" || filepath.IsAbs(name) || filepath.Clean(name) != name ||
		name == ".." || strings.HasPrefix(name, "../")
}

func verifySnapshotFile(root *os.Root, entry snapshot.File) (string, bool) {
	if err := rejectSnapshotPath(root, entry.Name); err != nil {
		return fmt.Sprintf("%s: recorded but unreadable", entry.Name), false
	}

	file, err := root.OpenFile(entry.Name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Sprintf("%s: recorded but unreadable", entry.Name), false
	}

	info, statErr := file.Stat()
	if statErr != nil || !info.Mode().IsRegular() {
		_ = file.Close()
		return fmt.Sprintf("%s: recorded but unreadable", entry.Name), false
	}

	h := sha256.New()
	n, copyErr := io.Copy(h, file)

	closeErr := file.Close()
	if copyErr != nil || closeErr != nil {
		return fmt.Sprintf("%s: recorded but unreadable", entry.Name), false
	}

	if uint64(n) != entry.Size || //nolint: gosec,gocritic
		hex.EncodeToString(h.Sum(nil)) != entry.SHA256 { // #nosec G115 -- io.Copy never returns a negative byte count.
		return fmt.Sprintf("%s: SHA-256 does not match metadata", entry.Name), false
	}

	return "", true
}

func missingSnapshotInputs(metadata snapshot.Metadata, seen map[string]bool) []string {
	required := []string{
		metadata.Paths.Etcd,
		metadata.Paths.KindConfig,
		metadata.Paths.CAPIState,
		metadata.Paths.Journal,
	}
	if metadata.Paths.KindPKI != nil {
		required = append(required, *metadata.Paths.KindPKI)
	}

	if hasJSONValue(metadata.KindPKI) {
		var pki struct {
			File string `json:"file"`
		}
		if err := json.Unmarshal(metadata.KindPKI, &pki); err == nil && pki.File != "" {
			required = append(required, pki.File)
		}
	}

	var problems []string

	for _, name := range required {
		if !seen[name] {
			problems = append(problems, fmt.Sprintf("%s: required input is not recorded", name))
		}
	}

	return append(problems, snapshotDiskProblems(metadata, seen)...)
}

func snapshotDiskProblems(metadata snapshot.Metadata, seen map[string]bool) []string {
	if !hasJSONValue(metadata.VMDisks) {
		return nil
	}

	var disks []struct {
		File string `json:"file"`
	}
	if err := json.Unmarshal(metadata.VMDisks, &disks); err != nil {
		return []string{"invalid VM disk metadata"}
	}

	var problems []string

	for _, disk := range disks {
		switch {
		case !strings.HasPrefix(disk.File, "vm-") || !strings.HasSuffix(disk.File, ".qcow2"):
			problems = append(problems, fmt.Sprintf("%s: VM disk names must be vm-<machine>.qcow2", disk.File))
		case !seen[disk.File]:
			problems = append(problems, fmt.Sprintf("%s: required input is not recorded", disk.File))
		}
	}

	return problems
}

func snapshotFootprint(directory string) uint64 {
	var total uint64

	err := filepath.WalkDir(directory, func(_ string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return nil
		}

		info, err := entry.Info()
		if err == nil && info.Mode().IsRegular() {
			total += uint64(info.Size()) // #nosec G115 -- FileInfo.Size is nonnegative for a regular file.
		}

		return nil
	})
	if err != nil {
		return 0
	}

	return total
}

func snapshotDamageError(damaged []string) error {
	if len(damaged) == 0 {
		return nil
	}

	return fmt.Errorf("snapshot error: %d damaged snapshot(s): %s", len(damaged), strings.Join(damaged, ", "))
}

func printSnapshotVerification(cmd *cobra.Command, lines []verifyLine, damageErr error) error {
	jsonMode, _ := cmd.Flags().GetBool(jsonFormat)
	if jsonMode {
		return printSnapshotVerificationJSON(cmd, lines, damageErr)
	}

	return printSnapshotVerificationText(cmd, lines, damageErr)
}

func printSnapshotVerificationJSON(cmd *cobra.Command, lines []verifyLine, damageErr error) error {
	b, err := json.MarshalIndent(lines, "", "  ")
	if err != nil {
		return errors.Join(damageErr, err)
	}

	if _, err := fmt.Fprintln(cmd.OutOrStdout(), string(b)); err != nil {
		return errors.Join(damageErr, err)
	}

	return nil
}

func printSnapshotVerificationText(cmd *cobra.Command, lines []verifyLine, damageErr error) error {
	for _, line := range lines {
		status := snapshotVerificationStatus(line.OK)
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s: %s\n", line.Snapshot, status); err != nil {
			return errors.Join(damageErr, err)
		}

		for _, problem := range line.Problems {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  - %s\n", problem); err != nil {
				return errors.Join(damageErr, err)
			}
		}
	}

	return nil
}

func snapshotVerificationStatus(ok bool) string {
	if ok {
		return "verified"
	}

	return "DAMAGED"
}

func validateSnapshotSelection(name, store, id string) error {
	if id == "" || id == "." || id == ".." || filepath.Base(id) != id {
		return fmt.Errorf("invalid snapshot id")
	}

	if _, err := time.Parse("2006-01-02T15-04-05Z", id); err != nil {
		return fmt.Errorf("snapshot error: snapshot %s does not exist", id)
	}

	info, statErr := os.Lstat(filepath.Join(store, name, "snapshots", id))
	if os.IsNotExist(statErr) {
		return fmt.Errorf("snapshot error: snapshot %s does not exist", id)
	}

	if statErr != nil {
		return statErr
	}

	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("snapshot error: snapshot %s is not a real directory", id)
	}

	return nil
}

func snapshotInfo(cmd *cobra.Command, count int) {
	quiet, _ := cmd.Flags().GetBool("quiet")
	if quiet {
		return
	}

	stamp := time.Now().UTC().Format("2006-01-02T15:04:05.000000Z")

	jsonMode, _ := cmd.Flags().GetBool(jsonFormat)
	if jsonMode {
		event := struct {
			Timestamp string `json:"timestamp"`
			Level     string `json:"level"`
			Fields    struct {
				Message string `json:"message"`
				Count   int    `json:"count"`
			} `json:"fields"`
			Target string `json:"target"`
		}{Timestamp: stamp, Level: infoLevel, Target: "k8labs::snapshot"}
		event.Fields.Message = "every snapshot verified"
		event.Fields.Count = count
		b, _ := json.Marshal(event)
		_, _ = fmt.Fprintln(cmd.ErrOrStderr(), string(b))

		return
	}

	_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s  INFO every snapshot verified count=%d\n", stamp, count)
}
