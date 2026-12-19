// Package evidence defines the simulated block handoff.
package evidence

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/moeryomenko/k8labs/internal/release"
)

type Cell struct {
	ID      string `json:"id"`
	Profile string `json:"profile"`
}
type Design struct {
	Format   string `json:"format"`
	Case     string `json:"case"`
	Revision int    `json:"revision"`
	Phase    string `json:"phase"`
	Analysis struct {
		AllowVerdict bool `json:"allow_verdict"`
	} `json:"analysis"`
	Blocks []struct {
		ID    string `json:"id"`
		Cells []Cell `json:"ordered_cells"`
	} `json:"blocks"`
}
type Descriptor struct {
	Release     release.Manifest `json:"release"`
	Version     string           `json:"version"`
	Run         string           `json:"run"`
	Block       string           `json:"block"`
	Attempt     int              `json:"attempt"`
	DesignHash  string           `json:"design_sha256"`
	FixtureHash string           `json:"fixture_sha256"`
	Fixture     string           `json:"fixture"`
	Directory   string           `json:"directory"`
	Cells       []Cell           `json:"cells"`
}
type Manifest struct {
	Version         string          `json:"version"`
	Run             string          `json:"run"`
	Block           string          `json:"block"`
	Attempt         int             `json:"attempt"`
	Cell            Cell            `json:"cell"`
	DesignHash      string          `json:"design_sha256"`
	FixtureHash     string          `json:"fixture_sha256"`
	ResultHash      string          `json:"result_sha256"`
	Simulated       bool            `json:"simulated"`
	CleanupVerified bool            `json:"cleanup_verified"`
	Result          json.RawMessage `json:"result"`
}

func Hash(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
func ReadDescriptor(path string) (Descriptor, error) {
	var d Descriptor

	b, e := os.ReadFile(path)
	if e != nil {
		return d, e
	}

	e = json.Unmarshal(b, &d)
	if e != nil {
		return d, e
	}

	if e := release.Verify(d.Release); e != nil {
		return d, e
	}

	if invalidSimulationDescriptor(&d) {
		return d, fmt.Errorf("invalid descriptor")
	}

	return d, nil
}

func invalidSimulationDescriptor(d *Descriptor) bool {
	return d.Version != "k8labs.simulation/v1" || d.Run == "" || d.Block != "b001" || d.Attempt != 1 ||
		len(d.Cells) != 2 ||
		d.Cells[0] != (Cell{ID: "p01", Profile: "least-allocated"}) ||
		d.Cells[1] != (Cell{ID: "p02", Profile: "most-allocated"})
}

func WriteJSON(path string, v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}

	return WriteBytes(path, append(b, 10))
}

// WriteBytes publishes a complete file and syncs its directory.
func WriteBytes(path string, b []byte) error {
	dir := filepath.Dir(path)

	f, e := os.CreateTemp(dir, ".evidence-*")
	if e != nil {
		return e
	}

	name := f.Name()
	defer func() { _ = os.Remove(name) }()

	if e = f.Chmod(0o600); e != nil {
		_ = f.Close()
		return e
	}

	if _, e = f.Write(b); e != nil {
		_ = f.Close()
		return e
	}

	if e = f.Sync(); e != nil {
		_ = f.Close()
		return e
	}

	if e := f.Close(); e != nil {
		return e
	}

	if e := os.Rename(name, path); e != nil {
		return e
	}

	d, e := os.Open(dir)
	if e != nil {
		return e
	}

	defer func() { _ = d.Close() }()

	return d.Sync()
}

// StartDescriptor binds the durable dispatch marker to an attempt and cell.
func StartDescriptor(d Descriptor, cell Cell) ([]byte, error) {
	return json.Marshal(struct {
		Run         string `json:"run"`
		Block       string `json:"block"`
		Attempt     int    `json:"attempt"`
		DesignHash  string `json:"design_sha256"`
		FixtureHash string `json:"fixture_sha256"`
		Cell        Cell   `json:"cell"`
		Simulated   bool   `json:"simulated"`
	}{d.Run, d.Block, d.Attempt, d.DesignHash, d.FixtureHash, cell, true})
}

// WriteNewBytes publishes immutable content without replacing any destination.
func WriteNewBytes(path string, b []byte) error {
	dir := filepath.Dir(path)

	f, err := os.CreateTemp(dir, ".freeze-*")
	if err != nil {
		return err
	}

	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()

	if err = f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}

	if _, err = f.Write(b); err != nil {
		_ = f.Close()
		return err
	}

	if err = f.Sync(); err != nil {
		_ = f.Close()
		return err
	}

	if err := f.Close(); err != nil {
		return err
	}

	if err := os.Link(tmp, path); err != nil {
		return err
	}

	d, err := os.Open(dir)
	if err != nil {
		return err
	}

	defer func() { _ = d.Close() }()

	return d.Sync()
}
