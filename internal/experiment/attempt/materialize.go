package attempt

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// MaterializeReplacement creates a non-executable reserved attempt from an
// existing durable reservation. It does not dispatch, restore, or accept a
// replacement rule from the caller. Repeated calls only accept exact artifacts.
// The simulation layout uses the attempt directory as its RunID, so the new
// directory has a fresh RunID; reservation.json links it to the original run.
func MaterializeReplacement(rootPath, runID, blockID string) (string, error) {
	return materializeReplacement(rootPath, runID, blockID, nil)
}

func materializeReplacement(rootPath, runID, blockID string, fault func(string) error) (string, error) {
	if !filepath.IsAbs(rootPath) || filepath.Base(runID) != runID || !strings.HasPrefix(runID, "attempt-") {
		return "", errors.New("invalid original attempt path")
	}
	reserved, err := ReadReservation(rootPath, runID, blockID)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	st, err := root.Lstat(runID)
	if err != nil {
		return "", err
	}
	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("original attempt is not a real directory")
	}
	original, err := root.OpenRoot(runID)
	if err != nil {
		return "", err
	}
	defer func() { _ = original.Close() }()
	data := map[string][]byte{}
	for _, item := range []struct{ name, digest string }{{attemptJsonFile, reserved.OriginalAttemptDigest}, {valueDesignJson, reserved.DesignDigest}, {valueBindingJson, reserved.BindingDigest}, {"fixture-journal.json", reserved.OriginalJournalDigest}} {
		b, e := readRegular(original, item.name)
		if e != nil {
			return "", e
		}
		if hashBytes(b) != item.digest {
			return "", fmt.Errorf("original %s changed after reservation", item.name)
		}
		data[item.name] = b
	}
	var old Attempt
	if err := parseStrictJSON(data[attemptJsonFile], &old); err != nil {
		return "", err
	}
	if err := validateOriginalAttempt(runID, blockID, &reserved, &old); err != nil {
		return "", err
	}
	var design replacementDesign
	if err := parseJSON(data[valueDesignJson], &design); err != nil {
		return "", err
	}
	if design.Format != "k8labs.design/v1" || design.Phase != "confirmatory" || design.Replacement == nil ||
		design.Replacement.Rule != "whole-block-once" ||
		design.Replacement.MaxReplacements != 1 {
		return "", errors.New("frozen design does not permit replacement")
	}
	if err := validateReservedBlockOrder(blockID, &reserved, &design); err != nil {
		return "", err
	}
	if err := Validate(old, reserved.OrderedCells); err != nil {
		return "", err
	}
	dest := "attempt-" + reserved.ReplacementAttemptID
	stage := ".replacement-stage-" + reserved.ReplacementAttemptID
	next := Attempt{
		Format:        attemptSchemaV1,
		RunID:         dest,
		BlockID:       blockID,
		AttemptID:     reserved.ReplacementAttemptID,
		DesignDigest:  reserved.DesignDigest,
		BindingDigest: reserved.BindingDigest,
		State:         statusReserved,
		Cells:         []Cell{},
	}
	if err := Validate(next, reserved.OrderedCells); err != nil {
		return "", err
	}
	attemptBytes, err := json.Marshal(next)
	if err != nil {
		return "", err
	}
	attemptBytes = append(attemptBytes, '\n')
	reservationBytes, err := json.Marshal(reserved)
	if err != nil {
		return "", err
	}
	reservationBytes = append(reservationBytes, '\n')
	cellsBytes, err := json.Marshal(reserved.OrderedCells)
	if err != nil {
		return "", err
	}
	cellsBytes = append(cellsBytes, '\n')
	expected := map[string][]byte{
		attemptJsonFile:      attemptBytes,
		valueDesignJson:      data[valueDesignJson],
		valueBindingJson:     data[valueBindingJson],
		"reservation.json":   reservationBytes,
		"ordered-cells.json": cellsBytes,
	}
	verifyDir := func(name string, complete bool) error {
		st, e := root.Lstat(name)
		if e != nil {
			return e
		}
		if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return errors.New("replacement path is not a real directory")
		}
		dir, e := root.OpenRoot(name)
		if e != nil {
			return e
		}
		defer func() { _ = dir.Close() }()
		f, e := dir.Open(".")
		if e != nil {
			return e
		}
		entries, e := f.ReadDir(-1)
		_ = f.Close()
		if e != nil {
			return e
		}
		seen := map[string]bool{}
		for _, entry := range entries {
			want, ok := expected[entry.Name()]
			if !ok {
				return fmt.Errorf("unknown replacement artifact %s", entry.Name())
			}
			actual, e := readRegular(dir, entry.Name())
			if e != nil {
				return e
			}
			if !bytes.Equal(actual, want) {
				return fmt.Errorf("replacement artifact changed: %s", entry.Name())
			}
			seen[entry.Name()] = true
		}
		if complete && len(seen) != len(expected) {
			return errors.New("replacement attempt incomplete")
		}
		return nil
	}
	if _, err = root.Lstat(dest); err == nil {
		if _, e := root.Lstat(stage); e == nil {
			return "", errors.New("ambiguous replacement staging")
		} else if !os.IsNotExist(e) {
			return "", e
		}
		if err := verifyDir(dest, true); err != nil {
			return "", err
		}
		return filepath.Join(rootPath, dest), nil
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if err = root.Mkdir(stage, 0o700); err != nil && !os.IsExist(err) {
		return "", err
	}
	if err := verifyDir(stage, false); err != nil {
		return "", err
	}
	if fault != nil {
		if err := fault("stage"); err != nil {
			return "", err
		}
	}
	s, err := root.OpenRoot(stage)
	if err != nil {
		return "", err
	}
	defer func() { _ = s.Close() }()
	for _, name := range []string{attemptJsonFile, valueDesignJson, valueBindingJson, "reservation.json", "ordered-cells.json"} {
		want := expected[name]
		existing, e := readRegular(s, name)
		if e == nil {
			if !bytes.Equal(existing, want) {
				return "", fmt.Errorf("replacement artifact changed: %s", name)
			}
			continue
		}
		if !os.IsNotExist(e) {
			return "", e
		}
		f, e := s.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
		if e != nil {
			return "", e
		}
		_, e = f.Write(want)
		if e == nil {
			e = f.Sync()
		}
		ce := f.Close()
		if e == nil {
			e = ce
		}
		if e != nil {
			return "", e
		}
		if fault != nil {
			if e := fault(name); e != nil {
				return "", e
			}
		}
	}
	if err := verifyDir(stage, true); err != nil {
		return "", err
	}
	d, err := s.Open(".")
	if err != nil {
		return "", err
	}
	err = errors.Join(d.Sync(), d.Close())
	if err != nil {
		return "", err
	}
	parent, err := root.Open(".")
	if err != nil {
		return "", err
	}
	defer func() { _ = parent.Close() }()
	if err := unix.Renameat2(int(parent.Fd()), stage, int(parent.Fd()), dest, unix.RENAME_NOREPLACE); err != nil {
		return "", err
	}
	if err := parent.Sync(); err != nil {
		return "", err
	}
	if fault != nil {
		if err := fault("renamed"); err != nil {
			return "", err
		}
	}
	if err := verifyDir(dest, true); err != nil {
		return "", err
	}
	return filepath.Join(rootPath, dest), nil
}

func validateReservedBlockOrder(blockID string, reserved *Reservation, design *replacementDesign) error {
	var ordered []string
	found := false
	for _, block := range design.Blocks {
		if block.ID != blockID {
			continue
		}
		if found {
			return errors.New("duplicate block identity")
		}
		found = true
		for _, cell := range block.OrderedCells {
			ordered = append(ordered, cell.ID)
		}
	}
	if !found || !reflect.DeepEqual(ordered, reserved.OrderedCells) {
		return errors.New("reservation order differs from frozen design")
	}
	return nil
}

func validateOriginalAttempt(runID, blockID string, reserved *Reservation, old *Attempt) error {
	if old.RunID != runID || old.BlockID != blockID || old.AttemptID != reserved.OriginalAttemptID ||
		old.DesignDigest != reserved.DesignDigest ||
		old.BindingDigest != reserved.BindingDigest {
		return errors.New("original identity changed")
	}
	if old.AttemptID != "1" || !old.CleanupVerified || (old.State != statusInterrupted && old.State != valueInvalid) {
		return errors.New("original attempt is not cleanly closed")
	}
	return nil
}
