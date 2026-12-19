package run

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/moeryomenko/k8labs/internal/experiment/attempt"
	"github.com/moeryomenko/k8labs/internal/experiment/binding"
	"github.com/moeryomenko/k8labs/internal/experiment/evidence"
	"github.com/moeryomenko/k8labs/internal/experiment/placement"
	"github.com/moeryomenko/k8labs/internal/ownership"
)

type Inspection struct {
	Run              string `json:"run"`
	Block            string `json:"block"`
	Attempt          int    `json:"attempt"`
	State            string `json:"state"`
	Synthetic        bool   `json:"synthetic"`
	CompleteVerified bool   `json:"complete_verified"`
	RecoveryRequired bool   `json:"recovery_required"`
	ResumeEligible   bool   `json:"resume_eligible"`
	VerdictAllowed   bool   `json:"verdict_allowed"`
}

// Inspect reads a synthetic attempt without altering it or verifying live state.
func Inspect(dir string) (Inspection, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return Inspection{}, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Inspection{}, err
	}
	defer root.Close()
	descPath := filepath.Join(dir, "descriptor.json")
	d, err := evidence.ReadDescriptor(descPath)
	if err != nil {
		return Inspection{}, err
	}
	if filepath.Clean(d.Directory) != dir || filepath.Clean(d.Fixture) != filepath.Join(dir, "fixture.json") {
		return Inspection{}, errors.New("descriptor path mismatch")
	}
	desc, err := root.ReadFile("descriptor.json")
	if err != nil {
		return Inspection{}, err
	}
	design, err := root.ReadFile("design.json")
	if err != nil || evidence.Hash(design) != d.DesignHash {
		return Inspection{}, errors.New("design digest mismatch")
	}
	fixture, err := root.ReadFile("fixture.json")
	if err != nil || evidence.Hash(fixture) != d.FixtureHash {
		return Inspection{}, errors.New("fixture digest mismatch")
	}
	sim, err := placement.PrepareSimulation(fixture)
	if err != nil {
		return Inspection{}, err
	}
	expected := binding.Simulated(d.DesignHash, d.FixtureHash, sim.Workers)
	bound, bindingHash, err := binding.Freeze(expected)
	if err != nil {
		return Inspection{}, err
	}
	actual, err := root.ReadFile("binding.json")
	if err != nil || !bytes.Equal(actual, bound) {
		return Inspection{}, errors.New("binding mismatch")
	}
	raw, err := root.ReadFile("attempt.json")
	if err != nil {
		return Inspection{}, err
	}
	var a attempt.Attempt
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return Inspection{}, err
	}
	var extra any
	if err = dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return Inspection{}, errors.New("trailing attempt data")
	}
	if err := attempt.Validate(a, []string{firstProfileID, secondProfileID}); err != nil {
		return Inspection{}, err
	}
	out, outErr := inspectAttemptIdentity(&d, bindingHash, &a)
	if outErr != nil {
		return Inspection{}, outErr
	}
	if a.State != statusComplete {
		return out, nil
	}
	report, reportErr := readVerifiedReport(dir, root, d)
	if reportErr != nil {
		return Inspection{}, reportErr
	}
	if err := validateReport(report, evidence.Hash(desc)); err != nil {
		return Inspection{}, err
	}
	return inspectCellManifests(root, d, fixture, out)
}

func inspectAttemptIdentity(d *evidence.Descriptor, bindingHash string, a *attempt.Attempt) (Inspection, error) {
	if a.RunID != d.Run || a.BlockID != d.Block || a.AttemptID != fmt.Sprint(d.Attempt) ||
		a.DesignDigest != d.DesignHash ||
		a.BindingDigest != bindingHash {
		return Inspection{}, errors.New("attempt identity mismatch")
	}
	out := Inspection{
		Run:              d.Run,
		Block:            d.Block,
		Attempt:          d.Attempt,
		State:            a.State,
		Synthetic:        true,
		RecoveryRequired: a.State == "started" || a.State == statusDirty || !a.CleanupVerified,
	}
	return out, nil
}

func readVerifiedReport(dir string, root *os.Root, d evidence.Descriptor) ([]byte, error) {
	journal := ownership.Store{Path: filepath.Join(dir, "fixture-journal.json")}
	records, dirty, err := journal.Read()
	if err != nil || dirty || len(records) != 2 {
		return nil, errors.New("cleanup journal invalid")
	}
	for i := range records {
		r := &records[i]
		if r.Key != d.Cells[i].ID || r.Action != simulatedProfileLabel || r.Cleanup != "verified" ||
			r.Owner.Installation != modeSimulated {
			return nil, errors.New("cleanup not verified")
		}
	}
	report, err := root.ReadFile("report.json")
	if err != nil {
		return nil, err
	}
	return report, nil
}

func inspectCellManifests(root *os.Root, d evidence.Descriptor, fixture []byte, out Inspection) (Inspection, error) {
	for _, cell := range d.Cells {
		marker, err := root.ReadFile(cell.ID + ".started")
		if err != nil {
			return Inspection{}, err
		}
		expected, err := evidence.StartDescriptor(d, cell)
		if err != nil || !bytes.Equal(marker, expected) {
			return Inspection{}, errors.New("start marker mismatch")
		}
		raw, err := root.ReadFile(cell.ID + ".json")
		if err != nil {
			return Inspection{}, err
		}
		var m evidence.Manifest
		if err := json.Unmarshal(raw, &m); err != nil {
			return Inspection{}, err
		}
		if err := validateManifest(m, d, cell); err != nil {
			return Inspection{}, err
		}
		if err := evidence.ValidatePlacementForFixture(m.Result, fixture); err != nil {
			return Inspection{}, err
		}
	}
	out.CompleteVerified = true
	return out, nil
}
