package evidence

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/moeryomenko/k8labs/experiment/dsl"
)

type ObserverStatus struct {
	Name       string `json:"name"`
	Complete   bool   `json:"complete"`
	LostEvents uint64 `json:"lost_events"`
}
type Artifact struct {
	Name     string
	Observer string
	SHA256   string
	Data     []byte
}

// ValidateRequired verifies required observers, artifact coverage and checksums.
// Callers must separately verify provenance and bind the observations to a cell.
func ValidateRequired(protocol dsl.Protocol, statuses []ObserverStatus, artifacts []Artifact) error {
	observers, observersErr := validateObservers(protocol, statuses)
	if observersErr != nil {
		return observersErr
	}

	found := map[string]string{}

	for _, artifact := range artifacts {
		if invalidEvidenceArtifact(observers, artifact) {
			return errors.New("invalid evidence artifact")
		}

		if _, exists := found[artifact.Name]; exists {
			return errors.New("duplicate evidence artifact")
		}

		digest := sha256.Sum256(artifact.Data)
		if artifact.SHA256 != hex.EncodeToString(digest[:]) {
			return fmt.Errorf("checksum mismatch for %s", artifact.Name)
		}

		found[artifact.Name] = artifact.Observer
	}

	for _, requirement := range protocol.RequiredEvidence {
		if !observers[requirement.Observer] || found[requirement.Name] != requirement.Observer {
			return fmt.Errorf("missing required evidence %s", requirement.Name)
		}
	}

	return nil
}

func invalidEvidenceArtifact(observers map[string]bool, artifact Artifact) bool {
	return artifact.Name == "" || path.IsAbs(artifact.Name) || path.Clean(artifact.Name) != artifact.Name ||
		artifact.Name == ".." ||
		strings.HasPrefix(artifact.Name, "../") ||
		strings.ContainsAny(artifact.Name, "\\\x00") ||
		artifact.Observer == "" ||
		!observers[artifact.Observer] ||
		len(artifact.Data) == 0
}

func validateObservers(protocol dsl.Protocol, statuses []ObserverStatus) (map[string]bool, error) {
	if len(protocol.Observers) == 0 || len(protocol.RequiredEvidence) == 0 {
		return nil, errors.New("protocol has no required evidence")
	}

	observers := map[string]bool{}

	for _, status := range statuses {
		if status.Name == "" {
			return nil, errors.New("empty observer")
		}

		if _, exists := observers[status.Name]; exists {
			return nil, errors.New("duplicate observer status")
		}

		observers[status.Name] = status.Complete && status.LostEvents == 0
	}

	for _, required := range protocol.Observers {
		if required.Required && !observers[required.Name] {
			return nil, fmt.Errorf("required observer %s incomplete or lossy", required.Name)
		}
	}

	return observers, nil
}
