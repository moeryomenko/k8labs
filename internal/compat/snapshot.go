package compat

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
	var ids []string
	if len(args) == 1 {
		id := args[0]
		if err := validateSnapshotSelection(name, store, id); err != nil {
			return err
		}
		ids = []string{id}
	} else {
		entries, err := os.ReadDir(filepath.Join(store, name, "snapshots"))
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		for _, entry := range entries {
			if _, err := time.Parse("2006-01-02T15-04-05Z", entry.Name()); err == nil {
				if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
					return fmt.Errorf("snapshot error: snapshot %s is not a real directory", entry.Name())
				}
				ids = append(ids, entry.Name())
			}
		}
	}
	lines := make([]verifyLine, 0, len(ids))
	var damaged []string
	for _, id := range ids {
		err := snapshot.VerifySnapshot(store, name, id)
		line := verifyLine{Snapshot: id, OK: err == nil, Verified: err == nil, Problems: []string{}}
		if err != nil {
			line.Problems = append(line.Problems, err.Error())
			damaged = append(damaged, id)
		}
		lines = append(lines, line)
	}
	var damageErr error
	if len(damaged) > 0 {
		damageErr = fmt.Errorf("snapshot error: %d damaged snapshot(s): %s", len(damaged), strings.Join(damaged, ", "))
	}
	jsonMode, _ := cmd.Flags().GetBool(jsonFormat)
	if jsonMode {
		b, err := json.MarshalIndent(lines, "", "  ")
		if err != nil {
			return errors.Join(damageErr, err)
		}
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), string(b)); err != nil {
			return errors.Join(damageErr, err)
		}
	} else {
		for _, line := range lines {
			status := "verified"
			if !line.OK {
				status = "DAMAGED"
			}
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s: %s\n", line.Snapshot, status); err != nil {
				return errors.Join(damageErr, err)
			}
			for _, problem := range line.Problems {
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  - %s\n", problem); err != nil {
					return errors.Join(damageErr, err)
				}
			}
		}
	}
	if len(damaged) == 0 {
		snapshotInfo(cmd, len(lines))
	}
	if len(damaged) > 0 {
		return damageErr
	}
	return nil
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
