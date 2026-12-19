// Package binding defines immutable experiment identity snapshots. Callers must
// independently verify the supplied observations under the owning lease.
package binding

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
)

type Worker struct {
	Name   string `json:"name"`
	UID    string `json:"uid"`
	BootID string `json:"boot_id"`
	Kernel string `json:"kernel"`
	CPUSet string `json:"cpu_set"`
}
type Binding struct {
	Format         string            `json:"format"`
	DesignDigest   string            `json:"design_sha256"`
	ClusterUID     string            `json:"cluster_uid"`
	Workers        []Worker          `json:"workers"`
	Images         map[string]string `json:"images"`
	Tools          map[string]string `json:"tools"`
	ClockSource    string            `json:"clock_source"`
	ClockPrecision string            `json:"clock_precision"`
}

func validDigest(s string) bool {
	if len(s) != 64 {
		return false
	}

	_, err := hex.DecodeString(s)

	return err == nil
}

// Freeze copies and validates a snapshot, then returns canonical bytes and digest.
func Freeze(input Binding) (resultBytes []byte, resultDigest string, resultErr error) {
	if invalidBindingIdentity(&input) {
		return nil, "", errors.New("incomplete binding")
	}

	if err := normalizeAndValidateBinding(&input); err != nil {
		return nil, "", err
	}

	b, err := json.Marshal(input)
	if err != nil {
		return nil, "", err
	}

	b = append(b, '\n')
	h := sha256.Sum256(b)

	return b, hex.EncodeToString(h[:]), nil
}

func normalizeAndValidateBinding(input *Binding) error {
	input.Workers = append([]Worker(nil), input.Workers...)
	sort.Slice(input.Workers, func(i, j int) bool { return input.Workers[i].Name < input.Workers[j].Name })

	names, uids := map[string]bool{}, map[string]bool{}
	for _, w := range input.Workers {
		if invalidWorkerBinding(names, uids, w) {
			return errors.New("invalid worker identity")
		}

		names[w.Name], uids[w.UID] = true, true
	}

	for name, digest := range input.Images {
		if name == "" || !validDigest(digest) {
			return fmt.Errorf("invalid image identity %q", name)
		}
	}

	for name, digest := range input.Tools {
		if name == "" || !validDigest(digest) {
			return fmt.Errorf("invalid tool identity %q", name)
		}
	}

	return nil
}

func invalidBindingIdentity(input *Binding) bool {
	return input.Format != "k8labs.binding/v1" || !validDigest(input.DesignDigest) || input.ClusterUID == "" ||
		len(input.Workers) == 0 ||
		len(input.Images) == 0 ||
		len(input.Tools) == 0 ||
		input.ClockSource == "" ||
		input.ClockPrecision == ""
}

func invalidWorkerBinding(names, uids map[string]bool, w Worker) bool {
	return w.Name == "" || w.UID == "" || w.BootID == "" || w.Kernel == "" || w.CPUSet == "" || names[w.Name] ||
		uids[w.UID]
}

// Check compares all frozen inputs against a fresh observed snapshot.
func Check(frozen, observed Binding) error {
	a, _, err := Freeze(frozen)
	if err != nil {
		return err
	}

	b, _, err := Freeze(observed)
	if err != nil {
		return err
	}

	if !bytes.Equal(a, b) {
		return errors.New("binding drift")
	}

	return nil
}

// Simulated constructs explicitly synthetic identity values for offline replay.
func Simulated(designDigest, fixtureDigest string, workers []string) Binding {
	b := Binding{
		Format:         "k8labs.binding/v1",
		DesignDigest:   designDigest,
		ClusterUID:     "simulated-cluster",
		Images:         map[string]string{"fixture": fixtureDigest},
		Tools:          map[string]string{"fixture": fixtureDigest},
		ClockSource:    "simulated-pod-timestamps",
		ClockPrecision: "1s",
	}
	for _, name := range workers {
		b.Workers = append(
			b.Workers,
			Worker{
				Name:   name,
				UID:    "simulated-" + name,
				BootID: "simulated-boot-" + name,
				Kernel: "simulated-kernel",
				CPUSet: "simulated",
			},
		)
	}

	return b
}
