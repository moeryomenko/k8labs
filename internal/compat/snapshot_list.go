package compat

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/moeryomenko/k8labs/internal/config"
	"github.com/moeryomenko/k8labs/internal/snapshot"
)

type snapshotSummary struct {
	ID       string   `json:"id"`
	Created  uint64   `json:"created_at"`
	Current  bool     `json:"current"`
	Size     uint64   `json:"size_bytes"`
	Status   *string  `json:"status"`
	Problems []string `json:"problems"`
}
type snapshotEntry struct {
	ID              string   `json:"id"`
	Created         uint64   `json:"created_at"`
	Age             uint64   `json:"age_seconds"`
	Size            uint64   `json:"size_bytes"`
	Status          *string  `json:"status"`
	Current         bool     `json:"current"`
	JournalComplete bool     `json:"journal_complete"`
	JournalPhase    *string  `json:"journal_phase"`
	Verified        bool     `json:"verified"`
	Problems        []string `json:"problems"`
	PinnedBy        []string `json:"pinned_by"`
}

type snapshotListReport struct {
	Cluster         string            `json:"cluster"`
	Current         *string           `json:"current"`
	CurrentLink     string            `json:"current_link"`
	Snapshots       []snapshotSummary `json:"snapshots"`
	Entries         []snapshotEntry   `json:"entries"`
	Dangling        []string          `json:"dangling_overlays"`
	OverlayProblems []string          `json:"overlay_problems"`
}

func listSnapshots(cmd *cobra.Command, args []string) error {
	started := time.Now()
	defer timing(cmd, "snapshot list", started)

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

	store, err := resolveLegacyPath(c.Global.SnapshotDir, cwd)
	if err != nil {
		return err
	}

	report, err := buildSnapshotListReport(c, cwd, name, store)
	if err != nil {
		return err
	}

	return writeSnapshotListReport(cmd, report, store)
}

func buildSnapshotListReport(
	c config.Config,
	cwd, name, store string,
) (snapshotListReport, error) {
	clusterDir := filepath.Join(store, name)
	snapDir := filepath.Join(clusterDir, "snapshots")

	if err := checkCurrentPathReadable(clusterDir); err != nil {
		return snapshotListReport{}, err
	}

	ids, err := listPublishedSnapshotIDs(snapDir)
	if err != nil {
		return snapshotListReport{}, err
	}

	current, currentDesc, err := resolveCurrentSnapshot(clusterDir, snapDir, ids)
	if err != nil {
		return snapshotListReport{}, err
	}

	scanPaths := []string{filepath.Join(clusterDir, "overlay")}
	if host, hostErr := resolveLegacyPath(c.Global.AgentConfigDir, cwd); hostErr == nil {
		scanPaths = append(scanPaths, filepath.Join(host, "state", "vms"))
	}

	pins := snapshot.ScanPins(snapDir, scanPaths, ids)
	if pins.Error != nil {
		return snapshotListReport{}, pins.Error
	}

	nowSeconds := time.Now().Unix()

	entries, err := buildSnapshotEntries(name, store, ids, current, pins, nowSeconds)
	if err != nil {
		return snapshotListReport{}, err
	}

	summaries := snapshotListSummaries(entries)
	dangling := snapshotDanglingWarnings(pins)

	return snapshotListReport{name, current, currentDesc, summaries, entries, dangling, pins.Problems}, nil
}

func listPublishedSnapshotIDs(snapDir string) (map[string]bool, error) {
	items, err := os.ReadDir(snapDir)
	if os.IsNotExist(err) {
		items = nil
	} else if err != nil {
		return nil, errors.New(snapshotReadError(snapDir, err))
	}

	ids := map[string]bool{}

	for _, it := range items {
		if _, err := time.Parse("2006-01-02T15-04-05Z", it.Name()); err == nil {
			if !it.IsDir() || it.Type()&os.ModeSymlink != 0 {
				return nil, fmt.Errorf("snapshot error: snapshot %s is not a real directory", it.Name())
			}

			ids[it.Name()] = true
		}
	}

	return ids, nil
}

// checkCurrentPathReadable surfaces a non-directory store or cluster path
// against the current link first, matching legacy inspection error precedence.
func checkCurrentPathReadable(clusterDir string) error {
	link := filepath.Join(clusterDir, "current")

	_, err := os.Lstat(link)
	if err != nil && !os.IsNotExist(err) {
		return errors.New(snapshotReadError(link, err))
	}

	return nil
}

func resolveCurrentSnapshot(
	clusterDir, snapDir string,
	ids map[string]bool,
) (current *string, currentDesc string, resultErr error) {
	currentDesc = "there is no `current` link"

	link := filepath.Join(clusterDir, "current")
	if info, e := os.Lstat(link); e == nil {
		if info.Mode()&os.ModeSymlink == 0 {
			currentDesc = fmt.Sprintf("%s exists but is not a symlink", link)
		} else {
			target, e := os.Readlink(link)
			if e != nil {
				return nil, "", errors.New(snapshotReadError(link, e))
			}

			id := filepath.Base(target)
			if ids[id] && filepath.Clean(filepath.Join(clusterDir, target)) == filepath.Join(snapDir, id) {
				current = &id
				currentDesc = fmt.Sprintf("`current` -> %s (%s)", target, id)
			} else {
				currentDesc = danglingCurrentDescription(clusterDir, snapDir, target, id)
			}
		}
	} else if !os.IsNotExist(e) {
		return nil, "", errors.New(snapshotReadError(link, e))
	}

	return current, currentDesc, nil
}

func buildSnapshotEntries(
	name, store string,
	ids map[string]bool,
	current *string,
	pins snapshot.PinScan,
	nowSeconds int64,
) ([]snapshotEntry, error) {
	if nowSeconds < 0 {
		return nil, fmt.Errorf("system time precedes Unix epoch")
	}

	now := uint64(nowSeconds)

	entries := make([]snapshotEntry, 0, len(ids))
	for id := range ids {
		entry := newSnapshotEntry(id, current, pins)
		t, _ := time.Parse("2006-01-02T15-04-05Z", id)

		created := t.Unix()
		if created < 0 {
			created = 0
		}

		entry.Created = uint64(created)

		inspected, err := inspectPublishedSnapshot(name, store, now, id, entry)
		if err != nil {
			return nil, err
		}

		entries = append(entries, inspected)
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].ID > entries[j].ID })

	return entries, nil
}

func danglingCurrentDescription(clusterDir, snapDir, target, id string) string {
	if _, err := time.Parse("2006-01-02T15-04-05Z", id); err != nil {
		return fmt.Sprintf("`current` is dangling: %s (%q is not a snapshot id)", target, id)
	}

	info, err := os.Stat(filepath.Join(clusterDir, target))
	switch {
	case err == nil && !info.IsDir():
		return fmt.Sprintf("`current` is dangling: %s (the target is not a directory)", target)
	case os.IsNotExist(err):
		return fmt.Sprintf("`current` is dangling: %s (%s is not published under %s)", target, id, snapDir)
	default:
		return fmt.Sprintf("`current` is dangling: %s (%q is not a published snapshot)", target, id)
	}
}

func newSnapshotEntry(id string, current *string, pins snapshot.PinScan) snapshotEntry {
	entry := snapshotEntry{ID: id, Current: current != nil && *current == id, Problems: []string{}, PinnedBy: []string{}}
	for _, pin := range pins.Pins {
		if pin.Snapshot == id {
			entry.PinnedBy = append(entry.PinnedBy, pin.Overlay)
		}
	}

	return entry
}

func snapshotListSummaries(entries []snapshotEntry) []snapshotSummary {
	summaries := make([]snapshotSummary, 0, len(entries))
	for _, e := range entries {
		summaries = append(summaries, snapshotSummary{e.ID, e.Created, e.Current, e.Size, e.Status, e.Problems})
	}

	return summaries
}

func snapshotDanglingWarnings(pins snapshot.PinScan) []string {
	dangling := make([]string, 0, len(pins.Dangling))
	for _, p := range pins.Dangling {
		dangling = append(dangling, fmt.Sprintf("%s -> %s (no published snapshot)", p.Overlay, p.Backing))
	}

	return dangling
}

func writeSnapshotListReport(cmd *cobra.Command, report snapshotListReport, store string) error {
	output, _ := cmd.Flags().GetString("output")

	wantJSON, _ := cmd.Flags().GetBool(jsonFormat)
	if output != "" && output != tableFormat && output != jsonFormat {
		return fmt.Errorf("invalid output %q", output)
	}

	if output == jsonFormat || wantJSON {
		return encodeSnapshotListReport(cmd, report)
	}

	return printSnapshotListReport(cmd, report, store)
}

func encodeSnapshotListReport(cmd *cobra.Command, report snapshotListReport) error {
	encoder := json.NewEncoder(cmd.OutOrStdout())
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)

	return encoder.Encode(report)
}

func printSnapshotListReport(cmd *cobra.Command, report snapshotListReport, store string) error {
	if len(report.Entries) == 0 {
		return printEmptySnapshotList(cmd, report, store)
	}

	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%d snapshot(s) for %s under %s\n", len(report.Entries), report.Cluster, store); err != nil {
		return err
	}

	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "    %-21s  %-18s  %10s  %10s  NOTES\n", "SNAPSHOT", "STATUS", "SIZE", "AGE"); err != nil {
		return err
	}

	for _, e := range report.Entries {
		status := "unreadable"

		status = snapshotEntryStatus(e, status)
		if err := printSnapshotEntry(cmd, e, status); err != nil {
			return err
		}
	}

	return printSnapshotListFooter(cmd, report)
}

func printEmptySnapshotList(cmd *cobra.Command, report snapshotListReport, store string) error {
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "no snapshots for %s under %s\n", report.Cluster, store); err != nil {
		return err
	}

	if report.Current != nil || report.CurrentLink != "there is no `current` link" {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  warning: %s\n", report.CurrentLink); err != nil {
			return err
		}
	}

	return nil
}

func printSnapshotListFooter(cmd *cobra.Command, report snapshotListReport) error {
	if _, err := fmt.Fprintln(cmd.OutOrStdout(), "* marks the restore point `current` names"); err != nil {
		return err
	}

	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  %s\n", report.CurrentLink); err != nil {
		return err
	}

	for _, p := range append(report.Dangling, report.OverlayProblems...) {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  warning: overlay %s\n", p); err != nil {
			return err
		}
	}

	return nil
}

func inspectPublishedSnapshot(
	name, store string,
	now uint64,
	id string,
	entry snapshotEntry,
) (snapshotEntry, error) {
	directory := filepath.Join(store, name, "snapshots", id)

	root, err := os.OpenRoot(directory)
	if err != nil {
		return entry, errors.New(snapshotReadError(directory, err))
	}

	defer func() { _ = root.Close() }()

	if journal, problem := loadSnapshotJournal(root, filepath.Join(directory, snapshotJournalName), name, id); problem != "" {
		entry.Problems = append(entry.Problems, "journal: "+problem)
	} else {
		phase := journal.Phase
		entry.JournalPhase = &phase

		entry.JournalComplete = snapshotJournalComplete(journal)
		if !entry.JournalComplete {
			entry.Problems = append(entry.Problems, journalIncompleteProblem(journal))
		}
	}

	inspectSnapshotMetadata(name, store, id, root, directory, &entry)

	if entry.Created < now {
		entry.Age = now - entry.Created
	}

	return entry, nil
}

func inspectSnapshotMetadata(
	name, store, id string,
	root *os.Root,
	directory string,
	entry *snapshotEntry,
) {
	metadata, problem := loadSnapshotMetadata(root, filepath.Join(directory, snapshotMetadataName))
	if problem != "" {
		entry.Problems = append(entry.Problems, problem)
		entry.Size = snapshotFootprint(directory)

		return
	}

	entry.Created = metadata.CreatedAt
	status := metadata.Status

	entry.Status = &status
	for _, file := range metadata.Files {
		entry.Size += file.Size
	}

	if metadata.Status != statusComplete {
		entry.Problems = append(entry.Problems, fmt.Sprintf("metadata: status is %s, not complete", metadata.Status))
	}

	if metadata.ID != id {
		entry.Problems = append(entry.Problems, fmt.Sprintf("metadata: id %s does not match %s", metadata.ID, id))
	}

	if metadata.Cluster != name {
		entry.Problems = append(entry.Problems, fmt.Sprintf("metadata: cluster %s does not match %s", metadata.Cluster, name))
	}

	fileProblems := snapshotFileProblems(root, metadata)
	entry.Problems = append(entry.Problems, fileProblems...)

	entry.Verified = len(fileProblems) == 0
}

func snapshotEntryStatus(e snapshotEntry, status string) string {
	if e.Status != nil {
		status = *e.Status
		if status == statusComplete && (!e.JournalComplete || !e.Verified || len(e.Problems) > 0) {
			status += " (untrusted)"
		}
	}

	return status
}

func printSnapshotEntry(cmd *cobra.Command, e snapshotEntry, status string) error {
	var notes []string

	mark := " "
	if e.Current {
		mark = "*"

		notes = append(notes, "current")
	}

	if len(e.PinnedBy) > 0 {
		notes = append(notes, fmt.Sprintf("pinned by %d overlay(s)", len(e.PinnedBy)))
	}

	if !e.JournalComplete {
		if e.JournalPhase == nil {
			notes = append(notes, "journal unreadable")
		} else {
			notes = append(notes, "journal "+*e.JournalPhase)
		}
	}

	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  %s %-21s  %-18s  %10s  %10s  %s\n", mark, e.ID, status, formatBytes(e.Size), formatAge(e.Age), strings.Join(notes, ", ")); err != nil {
		return err
	}

	for _, p := range e.Problems {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "        - %s\n", p); err != nil {
			return err
		}
	}

	return nil
}

func formatAge(s uint64) string {
	if s >= 86400 {
		return fmt.Sprintf("%dd %dh", s/86400, (s%86400)/3600)
	}

	if s >= 3600 {
		return fmt.Sprintf("%dh %dm", s/3600, (s%3600)/60)
	}

	if s >= 60 {
		return fmt.Sprintf("%dm %ds", s/60, s%60)
	}

	return fmt.Sprintf("%ds", s)
}

func formatBytes(n uint64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}

	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	v := float64(n)

	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}

	return fmt.Sprintf("%.1f %s", v, units[i])
}
