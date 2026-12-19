// Package guest defines the versioned identity-bound guest transport contract.
package guest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"time"
)

const Version = 1

type Method string

const (
	Inspect Method = "inspect"
	Prepare Method = "prepare"
	Start   Method = "start"
	Collect Method = "collect"
	Stop    Method = "stop"
	Restore Method = "restore"
)

type Identity struct {
	RunID       string `json:"run_id"`
	AttemptID   string `json:"attempt_id"`
	OperationID string `json:"operation_id"`
	BootID      string `json:"boot_id"`
}
type Request struct {
	Version   int          `json:"version"`
	Method    Method       `json:"method"`
	Identity  Identity     `json:"identity"`
	Deadline  time.Time    `json:"deadline"`
	Operation string       `json:"operation"`
	CPU       *CPUManifest `json:"cpu,omitempty"`
}
type Artifact struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Data   []byte `json:"data"`
}
type Response struct {
	Version  int        `json:"version"`
	Identity Identity   `json:"identity"`
	State    string     `json:"state"`
	Evidence []Artifact `json:"evidence,omitempty"`
}

func (r Request) Validate(now time.Time) error {
	if r.Version != Version {
		return errors.New("unsupported guest protocol version")
	}

	switch r.Method {
	case Inspect, Prepare, Start, Collect, Stop, Restore:
	default:
		return errors.New("unknown guest method")
	}

	i := r.Identity
	if i.RunID == "" || i.AttemptID == "" || i.OperationID == "" || i.BootID == "" || r.Operation == "" {
		return errors.New("incomplete guest request")
	}

	if r.Deadline.IsZero() || !r.Deadline.After(now) {
		return errors.New("guest deadline expired")
	}

	return nil
}

// Transport must authenticate the endpoint and report remote identity. Callers
// retain ownership of retry and uncertain-dispatch recovery policies.
type Transport interface {
	Call(context.Context, Request) (Response, error)
}

func Call(ctx context.Context, t Transport, req Request, now time.Time) (Response, error) {
	var zero Response
	if t == nil {
		return zero, errors.New("missing transport")
	}

	if err := req.Validate(now); err != nil {
		return zero, err
	}

	return callTransport(ctx, t, req)
}

func callTransport(ctx context.Context, t Transport, req Request) (Response, error) {
	var zero Response
	if err := ctx.Err(); err != nil {
		return zero, err
	}

	deadline, ok := ctx.Deadline()
	if !ok || deadline.After(req.Deadline) {
		return zero, errors.New("transport deadline exceeds request deadline")
	}

	resp, err := t.Call(ctx, req)
	if err != nil {
		return zero, err
	}

	if err := ctx.Err(); err != nil {
		return zero, err
	}

	if resp.Version != Version || resp.Identity != req.Identity || resp.State == "" {
		return zero, fmt.Errorf("guest response identity or version mismatch")
	}

	if err := validateArtifacts(resp.Evidence); err != nil {
		return zero, err
	}

	return resp, nil
}

func validateArtifacts(items []Artifact) error {
	seen := map[string]bool{}
	for _, a := range items {
		if a.Name == "" || filepath.Base(a.Name) != a.Name || a.Name == "." || a.Name == ".." || seen[a.Name] {
			return errors.New("invalid artifact name")
		}

		seen[a.Name] = true

		sum := sha256.Sum256(a.Data)
		if hex.EncodeToString(sum[:]) != a.SHA256 {
			return errors.New("artifact checksum mismatch")
		}
	}

	return nil
}
