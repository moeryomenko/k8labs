package singleplacement

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/moeryomenko/k8labs/internal/experiment/evidence"
)

// WriteFailure writes only fixed diagnostic codes, never error details or credentials.
// The directory must already exist and the evidence file is never overwritten.
func WriteFailure(dir, stage string) error {
	return writeFailure(dir, stage, true)
}

func writeFailure(dir, stage string, requireEmpty bool) error {
	switch stage {
	case "settings",
		"session",
		"deadline",
		"artifacts",
		"lease",
		nodesLabel,
		fieldNamespace,
		"default-scheduler",
		capacityLabel,
		"binding",
		"scheduler-start",
		leastLabel,
		valueMost,
		"restore":
	default:
		return errors.New("unknown qualification failure stage")
	}

	if invalidFailureDirectory(dir) {
		return errors.New("invalid artifact directory")
	}

	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("artifact directory must be an existing real directory")
	}

	if requireEmpty {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}

		if len(entries) != 0 {
			return errors.New("artifact directory must be empty")
		}
	}

	record := struct {
		Format          string `json:"format"`
		Stage           string `json:"stage"`
		Success         bool   `json:"success"`
		CleanupVerified bool   `json:"cleanup_verified"`
	}{"k8labs.single-placement-failure/v1", stage, false, false}

	data, err := json.Marshal(record)
	if err != nil {
		return err
	}

	return evidence.WriteNewBytes(filepath.Join(dir, "failure.json"), append(data, '\n'))
}

func invalidFailureDirectory(dir string) bool {
	return !filepath.IsAbs(dir) || filepath.Clean(dir) != dir
}
