package attempt

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/binding"
	"github.com/moeryomenko/k8labs/internal/ownership"
)

// BaselineObserver must freshly verify treatment cleanup and all binding
// identities under the acquired lease. No production observer is registered.
type BaselineObserver interface {
	ObserveRestored(context.Context) (binding.Binding, ownership.Identity, error)
}

type Reservation struct {
	Format                string   `json:"format"`
	RunID                 string   `json:"run_id"`
	BlockID               string   `json:"block_id"`
	OriginalAttemptID     string   `json:"original_attempt_id"`
	ReplacementAttemptID  string   `json:"replacement_attempt_id"`
	DesignDigest          string   `json:"design_sha256"`
	BindingDigest         string   `json:"binding_sha256"`
	OriginalAttemptDigest string   `json:"original_attempt_sha256"`
	OriginalJournalDigest string   `json:"original_journal_sha256"`
	OrderedCells          []string `json:"ordered_cells"`
}

type replacementDesign struct {
	Format      string `json:"format"`
	Phase       string `json:"phase"`
	Replacement *struct {
		Rule            string `json:"rule"`
		MaxReplacements int    `json:"max_replacements"`
	} `json:"replacement"`
	Blocks []struct {
		ID           string `json:"id"`
		OrderedCells []struct {
			ID string `json:"id"`
		} `json:"ordered_cells"`
	} `json:"blocks"`
}

func readRegular(root *os.Root, name string) ([]byte, error) {
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()

	st, err := file.Stat()
	if err != nil {
		return nil, err
	}

	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not regular", name)
	}

	data, err := io.ReadAll(io.LimitReader(file, (16<<20)+1))
	if err != nil {
		return nil, err
	}

	if len(data) > 16<<20 {
		return nil, fmt.Errorf("%s exceeds limit", name)
	}

	return data, nil
}

func rejectDuplicateKeys(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))

	var read func(int) error

	read = func(depth int) error {
		if depth > 128 {
			return errors.New("JSON nesting exceeds limit")
		}

		token, err := decoder.Token()
		if err != nil {
			return err
		}

		delim, ok := token.(json.Delim)
		if !ok {
			return nil
		}

		return readJSONContainer(decoder, read, depth, delim)
	}
	if err := read(0); err != nil {
		return err
	}

	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("trailing JSON")
	}

	return nil
}

func readJSONContainer(decoder *json.Decoder, read func(int) error, depth int, delim json.Delim) error {
	switch delim {
	case '{':
		seen := map[string]bool{}

		for decoder.More() {
			keyToken, e := decoder.Token()
			if e != nil {
				return e
			}

			key, ok := keyToken.(string)
			if !ok || seen[key] {
				return errors.New("duplicate JSON field")
			}

			seen[key] = true

			if e := read(depth + 1); e != nil {
				return e
			}
		}
	case '[':
		for decoder.More() {
			if e := read(depth + 1); e != nil {
				return e
			}
		}
	default:
		return errors.New("invalid JSON structure")
	}

	_, err := decoder.Token()

	return err
}

func parseJSON(data []byte, target any) error {
	if err := rejectDuplicateKeys(data); err != nil {
		return err
	}

	d := json.NewDecoder(bytes.NewReader(data))
	if err := d.Decode(target); err != nil {
		return err
	}

	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return errors.New("trailing JSON")
	}

	return nil
}

func parseStrictJSON(data []byte, target any) error {
	if err := rejectDuplicateKeys(data); err != nil {
		return err
	}

	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()

	if err := d.Decode(target); err != nil {
		return err
	}

	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return errors.New("trailing JSON")
	}

	return nil
}
func hashBytes(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func reservationName(runID, blockID string) string {
	key, _ := json.Marshal([]string{runID, blockID})
	h := sha256.Sum256(key)

	return ".replacement-" + hex.EncodeToString(h[:]) + ".json"
}

// ReadReservation reads an existing immutable reservation; it never creates
// one or makes an interrupted attempt eligible to dispatch.
func ReadReservation(rootPath, runID, blockID string) (Reservation, error) {
	var r Reservation
	if !filepath.IsAbs(rootPath) || runID == "" || blockID == "" {
		return r, errors.New("invalid reservation identity")
	}

	if err := verifyReservationRoot(rootPath); err != nil {
		return r, err
	}

	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return r, err
	}

	defer func() { _ = root.Close() }()

	data, err := readRegular(root, reservationName(runID, blockID))
	if err != nil {
		return r, err
	}

	if err := parseStrictJSON(data, &r); err != nil {
		return Reservation{}, err
	}

	if err := validateReservation(r, runID, blockID); err != nil {
		return Reservation{}, err
	}

	return r, nil
}

func verifyReservationRoot(rootPath string) error {
	resolved, err := filepath.EvalSymlinks(rootPath)
	if err != nil {
		return err
	}

	if resolved != filepath.Clean(rootPath) {
		return errors.New("replacement root contains symlink")
	}

	return nil
}

func validateReservation(r Reservation, runID, blockID string) error {
	if !validReservationHeader(r, runID, blockID) || !validReservationDigests(r) {
		return errors.New("invalid replacement reservation")
	}

	if err := validateReplacementAttemptID(r.ReplacementAttemptID); err != nil {
		return err
	}

	return validateReservationCells(r.OrderedCells)
}

func validReservationHeader(r Reservation, runID, blockID string) bool {
	return r.Format == "k8labs.replacement-reservation/v1" && r.RunID == runID && r.BlockID == blockID &&
		r.OriginalAttemptID != "" && r.ReplacementAttemptID != "" &&
		r.ReplacementAttemptID != r.OriginalAttemptID
}

func validReservationDigests(r Reservation) bool {
	return digest(r.DesignDigest) && digest(r.BindingDigest) && digest(r.OriginalAttemptDigest) &&
		digest(r.OriginalJournalDigest) && len(r.OrderedCells) > 0
}

func validateReplacementAttemptID(idText string) error {
	id, err := hex.DecodeString(idText)
	if err != nil || len(id) != 16 || hex.EncodeToString(id) != idText {
		return errors.New("invalid replacement identity")
	}

	return nil
}

func validateReservationCells(cells []string) error {
	seen := map[string]bool{}
	for _, cell := range cells {
		if cell == "" || seen[cell] {
			return errors.New("invalid replacement cells")
		}

		seen[cell] = true
	}

	return nil
}

// ReserveReplacement creates one durable whole-block reservation per run and
// block. The frozen design must predeclare replacement.rule=whole-block-once
// with max_replacements=1 and phase=confirmatory. It never dispatches work or
// alters the old attempt; the observer must be a trusted isolated adapter.
// This prototype accepts only synthetic bindings and has no live CLI route.
func ReserveReplacement(ctx context.Context, originalDir string, observer BaselineObserver) (Reservation, error) {
	var result Reservation
	if observer == nil {
		return result, errors.New("missing baseline observer")
	}

	if _, ok := ctx.Deadline(); !ok {
		return result, errors.New("replacement requires deadline")
	}

	originalDir, rootPath, err := resolveReplacementAttemptDir(originalDir)
	if err != nil {
		return result, err
	}

	locked, err := openLockedReplacementRoot(rootPath, filepath.Base(originalDir))
	if err != nil {
		return result, err
	}
	defer locked.Close()

	attemptFD, err := openLockedAttempt(locked.old)
	if err != nil {
		return result, err
	}
	defer closeLockedAttempt(attemptFD)

	lockDir := filepath.Join(rootPath, ".simulation-locks")

	if err := validateReplacementLockDir(locked.root); err != nil {
		return result, err
	}

	lease, cancel, err := acquireReplacementLease(ctx, rootPath, lockDir)
	if err != nil {
		return result, err
	}
	defer cancel()
	defer lease.Release()

	return reserveReplacementLocked(
		ctx,
		locked.root,
		locked.old,
		originalDir,
		filepath.Base(originalDir),
		observer,
	)
}

func resolveReplacementAttemptDir(originalDir string) (abs, rootPath string, err error) {
	abs, err = filepath.Abs(originalDir)
	if err != nil {
		return "", "", err
	}

	if !strings.HasPrefix(filepath.Base(abs), "attempt-") {
		return "", "", errors.New("invalid attempt directory")
	}

	rootPath, err = filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return "", "", err
	}

	if rootPath != filepath.Clean(filepath.Dir(abs)) {
		return "", "", errors.New("replacement root contains symlink")
	}

	return abs, rootPath, nil
}

type lockedReplacementRoot struct {
	rootLock *os.File
	rootFD   int
	root     *os.Root
	old      *os.Root
}

func (l *lockedReplacementRoot) Close() {
	if l.old != nil {
		_ = l.old.Close()
	}

	if l.root != nil {
		_ = l.root.Close()
	}

	if l.rootLock != nil {
		if l.rootFD >= 0 {
			_ = syscall.Flock(l.rootFD, syscall.LOCK_UN)
			l.rootFD = -1
		}

		_ = l.rootLock.Close()
	}
}

func openLockedReplacementRoot(rootPath, name string) (*lockedReplacementRoot, error) {
	rootFD, err := syscall.Open(rootPath, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}

	locked := &lockedReplacementRoot{rootFD: rootFD, rootLock: os.NewFile(uintptr(rootFD), "replacement-root")}
	if err = syscall.Flock(rootFD, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = locked.rootLock.Close()
		return nil, fmt.Errorf("replacement root busy: %w", err)
	}

	root, err := os.OpenRoot(rootPath)
	if err != nil {
		locked.Close()
		return nil, err
	}

	locked.root = root

	st, err := root.Lstat(name)
	if err != nil {
		locked.Close()
		return nil, err
	}

	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		locked.Close()
		return nil, errors.New("attempt is not a real directory")
	}

	old, err := root.OpenRoot(name)
	if err != nil {
		locked.Close()
		return nil, err
	}

	locked.old = old

	return locked, nil
}

func openLockedAttempt(old *os.Root) (*os.File, error) {
	attemptFD, err := old.OpenFile("lease.lock", os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}

	if err = syscall.Flock(int(attemptFD.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = attemptFD.Close()
		return nil, fmt.Errorf("attempt lease busy: %w", err)
	}

	return attemptFD, nil
}

func closeLockedAttempt(attemptFD *os.File) {
	_ = syscall.Flock(int(attemptFD.Fd()), syscall.LOCK_UN)
	_ = attemptFD.Close()
}

func validateReplacementLockDir(root *os.Root) error {
	lockStat, err := root.Lstat(".simulation-locks")
	if err != nil {
		return err
	}

	if !lockStat.IsDir() || lockStat.Mode()&os.ModeSymlink != 0 {
		return errors.New("missing isolated resource locks")
	}

	return nil
}

func acquireReplacementLease(
	ctx context.Context,
	rootPath, lockDir string,
) (*ownership.Lease, context.CancelFunc, error) {
	scope := "simulation:" + rootPath
	bounded, cancel := context.WithTimeout(ctx, time.Second)

	lease, err := ownership.AcquireLease(
		bounded,
		lockDir,
		[]ownership.Scope{{Level: ownership.Host, Name: scope}, {Level: ownership.Cluster, Name: scope}},
	)
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("resource lease busy: %w", err)
	}

	return lease, cancel, nil
}

type lockedAttemptEvidence struct {
	attempt    Attempt
	attemptRaw []byte
	design     replacementDesign
	designRaw  []byte
	cells      []string
}

func reserveReplacementLocked(
	ctx context.Context,
	root, old *os.Root,
	originalDir, name string,
	observer BaselineObserver,
) (Reservation, error) {
	var result Reservation

	ev, err := loadLockedAttemptEvidence(old, name)
	if err != nil {
		return result, err
	}

	frozen, bindingRaw, err := loadLockedBinding(old, &ev.attempt)
	if err != nil {
		return result, err
	}

	journalRaw, records, err := loadLockedJournal(old, originalDir)
	if err != nil {
		return result, err
	}

	if err := observeReplacementCleanup(ctx, observer, &ev.attempt, ev.cells, records, frozen); err != nil {
		return result, err
	}

	if err := verifyReplacementEvidenceUnchanged(old, ev, bindingRaw, journalRaw); err != nil {
		return result, err
	}

	result, err = buildReplacementReservation(ev, journalRaw)
	if err != nil {
		return result, err
	}

	if err := writeReservationFile(root, ctx, result); err != nil {
		return Reservation{}, err
	}

	return result, nil
}

func loadLockedAttemptEvidence(old *os.Root, name string) (lockedAttemptEvidence, error) {
	var ev lockedAttemptEvidence

	original, attemptRaw, err := loadOriginalAttemptRaw(old, name)
	if err != nil {
		return ev, err
	}

	design, designRaw, err := loadOriginalDesign(old, &original)
	if err != nil {
		return ev, err
	}

	cells, err := frozenBlockCells(&original, &design)
	if err != nil {
		return ev, err
	}

	if err := validateLockedAttemptClosure(original, cells); err != nil {
		return ev, err
	}

	ev.attempt = original
	ev.attemptRaw = attemptRaw
	ev.design = design
	ev.designRaw = designRaw
	ev.cells = cells

	return ev, nil
}

func loadOriginalAttemptRaw(old *os.Root, name string) (Attempt, []byte, error) {
	attemptRaw, err := readRegular(old, attemptJsonFile)
	if err != nil {
		return Attempt{}, nil, err
	}

	var original Attempt
	if err := parseStrictJSON(attemptRaw, &original); err != nil {
		return Attempt{}, nil, err
	}

	if original.RunID != name {
		return Attempt{}, nil, errors.New("attempt directory and run identity differ")
	}

	return original, attemptRaw, nil
}

func loadOriginalDesign(old *os.Root, original *Attempt) (replacementDesign, []byte, error) {
	designRaw, err := readRegular(old, valueDesignJson)
	if err != nil {
		return replacementDesign{}, nil, err
	}

	if hashBytes(designRaw) != original.DesignDigest {
		return replacementDesign{}, nil, errors.New("frozen design digest mismatch")
	}

	var design replacementDesign
	if err := parseJSON(designRaw, &design); err != nil {
		return replacementDesign{}, nil, err
	}

	if !wholeBlockReplacementDesign(design) {
		return replacementDesign{}, nil, errors.New("frozen design does not permit whole-block replacement")
	}

	return design, designRaw, nil
}

func wholeBlockReplacementDesign(design replacementDesign) bool {
	return design.Format == "k8labs.design/v1" && design.Phase == "confirmatory" && design.Replacement != nil &&
		design.Replacement.Rule == "whole-block-once" && design.Replacement.MaxReplacements == 1
}

func validateLockedAttemptClosure(original Attempt, cells []string) error {
	if err := Validate(original, cells); err != nil {
		return err
	}

	if original.AttemptID != "1" || (original.State != statusInterrupted && original.State != valueInvalid) ||
		!original.CleanupVerified {
		return errors.New("original attempt is not cleanly closed")
	}

	return nil
}

func loadLockedBinding(old *os.Root, original *Attempt) (binding.Binding, []byte, error) {
	bindingRaw, err := readRegular(old, valueBindingJson)
	if err != nil {
		return binding.Binding{}, nil, err
	}

	var frozen binding.Binding
	if err := parseStrictJSON(bindingRaw, &frozen); err != nil {
		return binding.Binding{}, nil, err
	}

	canonical, bindingDigest, err := binding.Freeze(frozen)
	if err != nil {
		return binding.Binding{}, nil, err
	}

	if !bytes.Equal(canonical, bindingRaw) || bindingDigest != original.BindingDigest ||
		frozen.DesignDigest != original.DesignDigest ||
		!strings.HasPrefix(frozen.ClusterUID, "simulated-") {
		return binding.Binding{}, nil, errors.New("binding identity mismatch or non-synthetic binding")
	}

	return frozen, bindingRaw, nil
}

func loadLockedJournal(old *os.Root, originalDir string) ([]byte, []ownership.Record, error) {
	journalRaw, err := readRegular(old, "fixture-journal.json")
	if err != nil {
		return nil, nil, err
	}

	records, dirty, err := (ownership.Store{Path: filepath.Join(originalDir, "fixture-journal.json")}).Read()
	if err != nil || dirty || len(records) == 0 {
		return nil, nil, errors.New("fixture cleanup journal missing or dirty")
	}

	return journalRaw, records, nil
}

func observeReplacementCleanup(
	ctx context.Context,
	observer BaselineObserver,
	original *Attempt,
	cells []string,
	records []ownership.Record,
	frozen binding.Binding,
) error {
	observed, owner, err := observer.ObserveRestored(ctx)
	if err != nil {
		return err
	}

	if err := binding.Check(frozen, observed); err != nil {
		return err
	}

	return validateOriginalCleanup(original, cells, records, owner)
}

func verifyReplacementEvidenceUnchanged(
	old *os.Root,
	ev lockedAttemptEvidence,
	bindingRaw, journalRaw []byte,
) error {
	for _, item := range []struct {
		name string
		data []byte
	}{
		{attemptJsonFile, ev.attemptRaw},
		{valueDesignJson, ev.designRaw},
		{valueBindingJson, bindingRaw},
		{"fixture-journal.json", journalRaw},
	} {
		again, e := readRegular(old, item.name)
		if e != nil || !bytes.Equal(again, item.data) {
			return errors.New("original evidence changed during inspection")
		}
	}

	return nil
}

func buildReplacementReservation(ev lockedAttemptEvidence, journalRaw []byte) (Reservation, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return Reservation{}, err
	}

	result := Reservation{
		Format:                "k8labs.replacement-reservation/v1",
		RunID:                 ev.attempt.RunID,
		BlockID:               ev.attempt.BlockID,
		OriginalAttemptID:     ev.attempt.AttemptID,
		ReplacementAttemptID:  hex.EncodeToString(id[:]),
		DesignDigest:          ev.attempt.DesignDigest,
		BindingDigest:         ev.attempt.BindingDigest,
		OriginalAttemptDigest: hashBytes(ev.attemptRaw),
		OriginalJournalDigest: hashBytes(journalRaw),
		OrderedCells:          ev.cells,
	}
	if result.ReplacementAttemptID == ev.attempt.AttemptID {
		return Reservation{}, errors.New("replacement attempt ID collision")
	}

	return result, nil
}

func writeReservationFile(root *os.Root, ctx context.Context, result Reservation) error {
	marker := reservationName(result.RunID, result.BlockID)

	encoded, err := json.Marshal(result)
	if err != nil {
		return err
	}

	encoded = append(encoded, '\n')

	if err := ctx.Err(); err != nil {
		return err
	}

	file, err := root.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("replacement already reserved or unavailable: %w", err)
	}

	if _, err = file.Write(encoded); err == nil {
		err = file.Sync()
	}

	closeErr := file.Close()
	if err == nil {
		err = closeErr
	}

	if err != nil {
		return err
	}

	parent, err := root.Open(".")
	if err != nil {
		return err
	}

	err = errors.Join(parent.Sync(), parent.Close())
	if err != nil {
		return err
	}

	return nil
}

func frozenBlockCells(original *Attempt, design *replacementDesign) ([]string, error) {
	var cells []string

	found := false

	for _, block := range design.Blocks {
		if block.ID != original.BlockID {
			continue
		}

		if found {
			return nil, errors.New("duplicate block identity")
		}

		found = true

		for _, cell := range block.OrderedCells {
			cells = append(cells, cell.ID)
		}
	}

	if !found {
		return nil, errors.New("block missing from frozen design")
	}

	return cells, nil
}

func validateOriginalCleanup(
	original *Attempt,
	cells []string,
	records []ownership.Record,
	owner ownership.Identity,
) error {
	expected := map[string]bool{}
	for _, id := range cells {
		expected[id] = true
	}

	restored := map[string]bool{}

	for i := range records {
		record := &records[i]
		if !expected[record.Key] || record.Action != "simulated-profile" || record.Cleanup != "verified" ||
			record.Owner.Match(owner) != nil {
			return errors.New("fixture cleanup not verified for original block")
		}

		restored[record.Key] = true
	}

	for _, cell := range original.Cells {
		if !restored[cell.ID] {
			return errors.New("started cell lacks verified cleanup")
		}
	}

	return nil
}
