//go:build linux

package tuning

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

// Files accesses only a configured debugfs mode file and CPU-mask file within
// a pre-opened root. The caller must hold the exclusive tuning lease. Owner
// and Boot must read current verified identities, not cached values.
type Files struct {
	Root               *os.Root
	ModePath, MaskPath string
	ExpectedOwner      ownership.Identity
	ExpectedBoot       string
	Owner              func(context.Context) (ownership.Identity, error)
	Boot               func(context.Context) (string, error)
	FenceWork          func(context.Context) error
}

func (f Files) path(r Resource) (string, error) {
	if f.Root == nil || r.Name != "" {
		return "", errors.New("invalid file resource")
	}

	var p string

	switch r.Kind {
	case Mode:
		p = f.ModePath
	case CPUMask:
		p = f.MaskPath
	default:
		return "", errors.New("unsupported file resource")
	}

	if p == "" || filepath.IsAbs(p) || filepath.Clean(p) != p || p == ".." || strings.HasPrefix(p, "../") {
		return "", errors.New("invalid tuning path")
	}

	return p, nil
}

func readBounded(root *os.Root, p string) (string, error) {
	f, err := root.Open(p)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()

	b, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil {
		return "", err
	}

	if len(b) > 4096 {
		return "", errors.New("tuning value too large")
	}

	return strings.TrimSpace(string(b)), nil
}

func modeValue(text string) (string, error) {
	active := ""
	count := 0

	for part := range strings.FieldsSeq(text) {
		if strings.HasPrefix(part, "(") && strings.HasSuffix(part, ")") {
			active = strings.TrimSuffix(strings.TrimPrefix(part, "("), ")")
			count++
		}
	}

	if count == 1 {
		return active, nil
	}

	if count > 1 {
		return "", errors.New("multiple active scheduler modes")
	}

	if !strings.ContainsAny(text, " \t\r\n") {
		return text, nil
	}

	return "", errors.New("missing active scheduler mode")
}

func (f Files) Inspect(ctx context.Context, r Resource) (Observed, error) {
	var o Observed
	if f.Owner == nil || f.Boot == nil {
		return o, errors.New("missing identity readers")
	}

	if err := ctx.Err(); err != nil {
		return o, err
	}

	return inspectFile(f, ctx, r)
}

func inspectFile(f Files, ctx context.Context, r Resource) (Observed, error) {
	var o Observed

	p, err := f.path(r)
	if err != nil {
		return o, err
	}

	o.Owner, err = f.Owner(ctx)
	if err != nil {
		return o, err
	}

	o.BootID, err = f.Boot(ctx)
	if err != nil {
		return o, err
	}

	if err := f.ExpectedOwner.Match(o.Owner); err != nil {
		return o, err
	}

	if f.ExpectedBoot == "" || o.BootID != f.ExpectedBoot {
		return o, errors.New("boot identity changed")
	}

	value, err := readBounded(f.Root, p)
	if err != nil {
		return o, err
	}

	if r.Kind == Mode {
		value, err = modeValue(value)
		if err != nil {
			return o, err
		}
	}

	o.Value, err = json.Marshal(value)

	return o, err
}

func (f Files) Write(ctx context.Context, r Resource, expected, desired json.RawMessage, _ string) error {
	p, err := f.path(r)
	if err != nil {
		return err
	}

	if err := valid(r, desired); err != nil {
		return err
	}

	current, err := f.Inspect(ctx, r)
	if err != nil {
		return err
	}

	if !equal(current.Value, expected) {
		return errors.New("tuning value changed")
	}

	var value string
	if err := json.Unmarshal(desired, &value); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	info, err := f.Root.Lstat(p)
	if err != nil {
		return err
	}

	if !info.Mode().IsRegular() {
		return errors.New("tuning path is not a regular file")
	}

	file, err := f.Root.OpenFile(p, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}

	_, err = file.WriteString(value + "\n")

	return verifyWrittenTuning(f, ctx, r, desired, err, file)
}

func verifyWrittenTuning(
	f Files,
	ctx context.Context,
	r Resource,
	desired json.RawMessage,
	err error,
	file *os.File,
) error {
	closeErr := file.Close()

	if err != nil {
		return err
	}

	if closeErr != nil {
		return closeErr
	}

	actual, err := f.Inspect(ctx, r)
	if err != nil {
		return err
	}

	if !equal(actual.Value, desired) {
		return errors.New("tuning readback mismatch")
	}

	return nil
}

func (f Files) Fence(ctx context.Context) error {
	if f.FenceWork == nil {
		return errors.New("missing process fence")
	}

	return f.FenceWork(ctx)
}
