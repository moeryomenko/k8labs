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

	return inspectRoot(dir, root)
}

func inspectRoot(dir string, root *os.Root) (Inspection, error) {
	d, desc, fixture, err := readInspectionInputs(dir, root)
	if err != nil {
		return Inspection{}, err
	}

	bindingHash, err := verifyInspectionBinding(root, &d, fixture)
	if err != nil {
		return Inspection{}, err
	}

	a, err := readInspectionAttempt(root)
	if err != nil {
		return Inspection{}, err
	}

	out, err := inspectAttemptIdentity(&d, bindingHash, &a)
	if err != nil {
		return Inspection{}, err
	}

	if a.State != statusComplete {
		return out, nil
	}

	report, err := readVerifiedReport(dir, root, d)
	if err != nil {
		return Inspection{}, err
	}

	if err := validateReport(report, evidence.Hash(desc)); err != nil {
		return Inspection{}, err
	}

	return inspectCellManifests(root, d, fixture, out)
}

func readInspectionInputs(
	dir string,
	root *os.Root,
) (descriptor evidence.Descriptor, desc, fixture []byte, err error) {
	descPath := filepath.Join(dir, "descriptor.json")

	d, err := evidence.ReadDescriptor(descPath)
	if err != nil {
		return evidence.Descriptor{}, nil, nil, err
	}

	if filepath.Clean(d.Directory) != dir || filepath.Clean(d.Fixture) != filepath.Join(dir, "fixture.json") {
		return evidence.Descriptor{}, nil, nil, errors.New("descriptor path mismatch")
	}

	desc, err = root.ReadFile("descriptor.json")
	if err != nil {
		return evidence.Descriptor{}, nil, nil, err
	}

	if err := verifyRootFileDigest(root, "design.json", d.DesignHash, "design digest mismatch"); err != nil {
		return evidence.Descriptor{}, nil, nil, err
	}

	fixture, err = root.ReadFile("fixture.json")
	if err != nil || evidence.Hash(fixture) != d.FixtureHash {
		return evidence.Descriptor{}, nil, nil, errors.New("fixture digest mismatch")
	}

	return d, desc, fixture, nil
}

func verifyRootFileDigest(root *os.Root, name, want, message string) error {
	data, err := root.ReadFile(name)
	if err != nil || evidence.Hash(data) != want {
		return errors.New(message)
	}

	return nil
}

func verifyInspectionBinding(root *os.Root, d *evidence.Descriptor, fixture []byte) (string, error) {
	sim, err := placement.PrepareSimulation(fixture)
	if err != nil {
		return "", err
	}

	expected := binding.Simulated(d.DesignHash, d.FixtureHash, sim.Workers)

	bound, bindingHash, err := binding.Freeze(expected)
	if err != nil {
		return "", err
	}

	actual, err := root.ReadFile("binding.json")
	if err != nil || !bytes.Equal(actual, bound) {
		return "", errors.New("binding mismatch")
	}

	return bindingHash, nil
}

func readInspectionAttempt(root *os.Root) (attempt.Attempt, error) {
	raw, err := root.ReadFile("attempt.json")
	if err != nil {
		return attempt.Attempt{}, err
	}

	var a attempt.Attempt

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()

	if err := dec.Decode(&a); err != nil {
		return attempt.Attempt{}, err
	}

	var extra any
	if err = dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return attempt.Attempt{}, errors.New("trailing attempt data")
	}

	if err := attempt.Validate(a, []string{firstProfileID, secondProfileID}); err != nil {
		return attempt.Attempt{}, err
	}

	return a, nil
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
