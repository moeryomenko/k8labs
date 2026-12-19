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

	original, err := openOriginalAttempt(root, runID)
	if err != nil {
		return "", err
	}

	defer func() { _ = original.Close() }()

	return materializeReplacementInRoot(root, rootPath, runID, blockID, reserved, original, fault)
}

func openOriginalAttempt(root *os.Root, runID string) (*os.Root, error) {
	st, err := root.Lstat(runID)
	if err != nil {
		return nil, err
	}

	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("original attempt is not a real directory")
	}

	return root.OpenRoot(runID)
}

func materializeReplacementInRoot(
	root *os.Root,
	rootPath, runID, blockID string,
	reserved Reservation,
	original *os.Root,
	fault func(string) error,
) (string, error) {
	dest := "attempt-" + reserved.ReplacementAttemptID
	stage := ".replacement-stage-" + reserved.ReplacementAttemptID

	data, err := loadReplacementEvidence(original, runID, blockID, reserved)
	if err != nil {
		return "", err
	}

	expected, err := replacementExpected(reserved, data, blockID, dest)
	if err != nil {
		return "", err
	}

	if destination, found, err := resolveExistingReplacement(root, rootPath, dest, stage, expected); found {
		return destination, err
	}

	return createReplacement(root, rootPath, dest, stage, expected, fault)
}

func readReplacementEvidenceFiles(original *os.Root, reserved Reservation) (map[string][]byte, error) {
	data := map[string][]byte{}

	for _, item := range []struct{ name, digest string }{
		{attemptJsonFile, reserved.OriginalAttemptDigest},
		{valueDesignJson, reserved.DesignDigest},
		{valueBindingJson, reserved.BindingDigest},
		{"fixture-journal.json", reserved.OriginalJournalDigest},
	} {
		b, e := readRegular(original, item.name)
		if e != nil {
			return nil, e
		}

		if hashBytes(b) != item.digest {
			return nil, fmt.Errorf("original %s changed after reservation", item.name)
		}

		data[item.name] = b
	}

	return data, nil
}

func loadReplacementEvidence(
	original *os.Root,
	runID, blockID string,
	reserved Reservation,
) (map[string][]byte, error) {
	data, err := readReplacementEvidenceFiles(original, reserved)
	if err != nil {
		return nil, err
	}

	if err := validateReplacementEvidence(data, runID, blockID, reserved); err != nil {
		return nil, err
	}

	return data, nil
}

func validateReplacementEvidence(data map[string][]byte, runID, blockID string, reserved Reservation) error {
	var old Attempt
	if err := parseStrictJSON(data[attemptJsonFile], &old); err != nil {
		return err
	}

	if err := validateOriginalAttempt(runID, blockID, &reserved, &old); err != nil {
		return err
	}

	var design replacementDesign
	if err := parseJSON(data[valueDesignJson], &design); err != nil {
		return err
	}

	if !replacementDesignPermitsReplacement(design) {
		return errors.New("frozen design does not permit replacement")
	}

	if err := validateReservedBlockOrder(blockID, &reserved, &design); err != nil {
		return err
	}

	return Validate(old, reserved.OrderedCells)
}

func replacementDesignPermitsReplacement(design replacementDesign) bool {
	return design.Format == "k8labs.design/v1" && design.Phase == "confirmatory" && design.Replacement != nil &&
		design.Replacement.Rule == "whole-block-once" && design.Replacement.MaxReplacements == 1
}

func replacementExpected(
	reserved Reservation,
	data map[string][]byte,
	blockID, dest string,
) (map[string][]byte, error) {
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
		return nil, err
	}

	attemptBytes, err := json.Marshal(next)
	if err != nil {
		return nil, err
	}

	attemptBytes = append(attemptBytes, '\n')

	reservationBytes, err := json.Marshal(reserved)
	if err != nil {
		return nil, err
	}

	reservationBytes = append(reservationBytes, '\n')

	cellsBytes, err := json.Marshal(reserved.OrderedCells)
	if err != nil {
		return nil, err
	}

	cellsBytes = append(cellsBytes, '\n')

	return map[string][]byte{
		attemptJsonFile:      attemptBytes,
		valueDesignJson:      data[valueDesignJson],
		valueBindingJson:     data[valueBindingJson],
		"reservation.json":   reservationBytes,
		"ordered-cells.json": cellsBytes,
	}, nil
}

func resolveExistingReplacement(
	root *os.Root,
	rootPath, dest, stage string,
	expected map[string][]byte,
) (destination string, found bool, err error) {
	if _, err := root.Lstat(dest); err == nil {
		if _, e := root.Lstat(stage); e == nil {
			return "", true, errors.New("ambiguous replacement staging")
		} else if !os.IsNotExist(e) {
			return "", true, e
		}

		if err := verifyReplacementDir(root, expected, dest, true); err != nil {
			return "", true, err
		}

		return filepath.Join(rootPath, dest), true, nil
	} else if !os.IsNotExist(err) {
		return "", true, err
	}

	return "", false, nil
}

func createReplacement(
	root *os.Root,
	rootPath, dest, stage string,
	expected map[string][]byte,
	fault func(string) error,
) (string, error) {
	if err := prepareReplacementStage(root, stage, expected, fault); err != nil {
		return "", err
	}

	s, err := root.OpenRoot(stage)
	if err != nil {
		return "", err
	}

	defer func() { _ = s.Close() }()

	if err := writeReplacementStage(s, expected, fault); err != nil {
		return "", err
	}

	if err := verifyReplacementDir(root, expected, stage, true); err != nil {
		return "", err
	}

	if err := syncReplacementStage(s); err != nil {
		return "", err
	}

	parent, err := root.Open(".")
	if err != nil {
		return "", err
	}

	defer func() { _ = parent.Close() }()

	if err := publishReplacementStage(parent, stage, dest, fault); err != nil {
		return "", err
	}

	if err := verifyReplacementDir(root, expected, dest, true); err != nil {
		return "", err
	}

	return filepath.Join(rootPath, dest), nil
}

func prepareReplacementStage(root *os.Root, stage string, expected map[string][]byte, fault func(string) error) error {
	if err := root.Mkdir(stage, 0o700); err != nil && !os.IsExist(err) {
		return err
	}

	if err := verifyReplacementDir(root, expected, stage, false); err != nil {
		return err
	}

	return faultAt(fault, "stage")
}

func verifyReplacementDir(root *os.Root, expected map[string][]byte, name string, complete bool) error {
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

	entries, e := readRootDirEntries(dir)
	if e != nil {
		return e
	}

	count, e := verifyReplacementEntries(dir, expected, entries)
	if e != nil {
		return e
	}

	if complete && count != len(expected) {
		return errors.New("replacement attempt incomplete")
	}

	return nil
}

func readRootDirEntries(dir *os.Root) ([]os.DirEntry, error) {
	f, e := dir.Open(".")
	if e != nil {
		return nil, e
	}

	entries, e := f.ReadDir(-1)
	_ = f.Close()

	if e != nil {
		return nil, e
	}

	return entries, nil
}

func verifyReplacementEntries(
	dir *os.Root,
	expected map[string][]byte,
	entries []os.DirEntry,
) (int, error) {
	seen := map[string]bool{}

	for _, entry := range entries {
		want, ok := expected[entry.Name()]
		if !ok {
			return 0, fmt.Errorf("unknown replacement artifact %s", entry.Name())
		}

		actual, e := readRegular(dir, entry.Name())
		if e != nil {
			return 0, e
		}

		if !bytes.Equal(actual, want) {
			return 0, fmt.Errorf("replacement artifact changed: %s", entry.Name())
		}

		seen[entry.Name()] = true
	}

	return len(seen), nil
}

func writeReplacementStage(s *os.Root, expected map[string][]byte, fault func(string) error) error {
	for _, name := range []string{attemptJsonFile, valueDesignJson, valueBindingJson, "reservation.json", "ordered-cells.json"} {
		want := expected[name]

		existing, e := readRegular(s, name)
		if e == nil {
			if !bytes.Equal(existing, want) {
				return fmt.Errorf("replacement artifact changed: %s", name)
			}

			continue
		}

		if !os.IsNotExist(e) {
			return e
		}

		if err := writeReplacementFile(s, name, want); err != nil {
			return err
		}

		if err := faultAt(fault, name); err != nil {
			return err
		}
	}

	return nil
}

func writeReplacementFile(s *os.Root, name string, want []byte) error {
	f, e := s.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if e != nil {
		return e
	}

	_, e = f.Write(want)
	if e == nil {
		e = f.Sync()
	}

	ce := f.Close()
	if e == nil {
		e = ce
	}

	return e
}

func syncReplacementStage(s *os.Root) error {
	d, err := s.Open(".")
	if err != nil {
		return err
	}

	return errors.Join(d.Sync(), d.Close())
}

func publishReplacementStage(parent *os.File, stage, dest string, fault func(string) error) error {
	if err := unix.Renameat2(int(parent.Fd()), stage, int(parent.Fd()), dest, unix.RENAME_NOREPLACE); err != nil {
		return err
	}

	if err := parent.Sync(); err != nil {
		return err
	}

	return faultAt(fault, "renamed")
}

func faultAt(fault func(string) error, point string) error {
	if fault != nil {
		return fault(point)
	}

	return nil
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
