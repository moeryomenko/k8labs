// Package release defines the versions shared by the Go executables.
package release

import (
	"encoding/json"
	"errors"
)

const Version = "0.1.0-dev"

type Components struct {
	CLI   string `json:"cli"`
	Guest string `json:"guest"`
	Suite string `json:"suite"`
}
type Schemas struct {
	GuestProtocol        int    `json:"guest_protocol"`
	OperationJournal     int    `json:"operation_journal"`
	SimulationDescriptor string `json:"simulation_descriptor"`
	SimulatedCell        string `json:"simulated_cell"`
}
type Manifest struct {
	SchemaVersion int        `json:"schema_version"`
	Release       string     `json:"release"`
	Components    Components `json:"components"`
	Schemas       Schemas    `json:"schemas"`
}

func Current() Manifest {
	return Manifest{
		SchemaVersion: 1,
		Release:       Version,
		Components:    Components{CLI: Version, Guest: Version, Suite: Version},
		Schemas: Schemas{
			GuestProtocol:        1,
			OperationJournal:     1,
			SimulationDescriptor: "k8labs.simulation/v1",
			SimulatedCell:        "k8labs.simulated-cell/v1",
		},
	}
}

// JSON returns deterministic compact JSON followed by one newline.
func JSON() ([]byte, error) {
	data, err := json.Marshal(Current())
	if err != nil {
		return nil, err
	}

	return append(data, 10), nil
}

// Verify requires an exact release and schema match before a child can mutate.
func Verify(peer Manifest) error {
	if peer != Current() {
		return errors.New("release or schema mismatch")
	}

	return nil
}
