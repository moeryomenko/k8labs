// Package ownership supplies exact identities and durable operation records.
package ownership

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Identity uses exact resource identities, never name prefixes.
type Identity struct {
	Installation, Network, ClusterUID, OwnerUID string
	Generation                                  int64
}

func (i Identity) Validate() error {
	if i.Installation == "" || i.Network == "" || i.ClusterUID == "" || i.OwnerUID == "" || i.Generation <= 0 {
		return errors.New("incomplete ownership identity")
	}

	return nil
}

func (i Identity) Match(actual Identity) error {
	if err := i.Validate(); err != nil {
		return err
	}

	if err := actual.Validate(); err != nil {
		return err
	}

	if i != actual {
		return errors.New("ownership identity changed")
	}

	return nil
}

type State string

const (
	Intent       State = "intent"
	Acknowledged State = "acknowledged"
	Verified     State = "verified"
)

type Record struct {
	Key             string          `json:"key"`
	Action          string          `json:"action"`
	Owner           Identity        `json:"owner"`
	Before          json.RawMessage `json:"before"`
	Preconditions   json.RawMessage `json:"preconditions"`
	State           State           `json:"state"`
	Acknowledgment  json.RawMessage `json:"acknowledgment,omitempty"`
	Observed        json.RawMessage `json:"observed,omitempty"`
	Cleanup         string          `json:"cleanup,omitempty"`
	CleanupObserved json.RawMessage `json:"cleanup_observed,omitempty"`
}
type journal struct {
	Version int      `json:"version"`
	Dirty   bool     `json:"dirty"`
	Records []Record `json:"records"`
}

// Store requires a held external lease across every read-modify-write sequence.
type Store struct{ Path string }

func (s Store) read() (journal, error) {
	var j journal

	b, e := os.ReadFile(s.Path)
	if errors.Is(e, os.ErrNotExist) {
		return journal{Version: 1}, nil
	}

	if e != nil {
		return j, e
	}

	if e := json.Unmarshal(b, &j); e != nil {
		return j, e
	}

	if e := validateJournal(&j); e != nil {
		return j, e
	}

	return j, nil
}

func validateJournal(j *journal) error {
	if j.Version != 1 {
		return errors.New("unsupported journal version")
	}

	seen := map[string]bool{}
	for i := range j.Records {
		if err := validateJournalRecord(&j.Records[i], seen, j.Dirty); err != nil {
			return err
		}
	}

	return nil
}

func validateJournalRecord(r *Record, seen map[string]bool, dirty bool) error {
	if err := validateRecordHeader(r, seen); err != nil {
		return err
	}

	seen[r.Key] = true
	if err := validateRecordCleanup(r, dirty); err != nil {
		return err
	}

	return validateRecordState(r)
}

func validateRecordHeader(r *Record, seen map[string]bool) error {
	if r.Key == "" || seen[r.Key] || r.Action == "" || r.Owner.Validate() != nil || !json.Valid(r.Before) ||
		!json.Valid(r.Preconditions) {
		return errors.New("invalid journal record")
	}

	return nil
}

func validateRecordCleanup(r *Record, dirty bool) error {
	switch r.Cleanup {
	case "":
		if len(r.CleanupObserved) != 0 {
			return errors.New("invalid cleanup")
		}
	case "intent":
		if !dirty || len(r.CleanupObserved) != 0 {
			return errors.New("invalid cleanup intent")
		}
	case statusVerified:
		if !json.Valid(r.CleanupObserved) {
			return errors.New("invalid cleanup verification")
		}
	default:
		return errors.New("unknown cleanup state")
	}

	return nil
}

func validateRecordState(r *Record) error {
	switch r.State {
	case Intent:
		if len(r.Acknowledgment) != 0 || len(r.Observed) != 0 {
			return errors.New("invalid intent")
		}
	case Acknowledged:
		if !json.Valid(r.Acknowledgment) || len(r.Observed) != 0 {
			return errors.New("invalid acknowledgment")
		}
	case Verified:
		if !json.Valid(r.Acknowledgment) || !json.Valid(r.Observed) {
			return errors.New("invalid verification")
		}
	default:
		return errors.New("invalid journal state")
	}

	return nil
}

func (s Store) Read() ([]Record, bool, error) { j, e := s.read(); return j.Records, j.Dirty, e }
func (s Store) Begin(r Record) error {
	j, e := s.read()
	if e != nil {
		return e
	}

	if j.Dirty {
		return errors.New("journal is dirty")
	}

	if err := validateIntent(r); err != nil {
		return err
	}

	for i := range j.Records {
		old := &j.Records[i]
		if old.State != Verified && old.Cleanup != statusVerified {
			return errors.New("unresolved journal operation")
		}

		if old.Key == r.Key {
			return fmt.Errorf("operation key already exists: %s", r.Key)
		}
	}

	r.State = Intent
	r.Acknowledgment = nil
	r.Observed = nil
	r.Cleanup = ""
	r.CleanupObserved = nil
	j.Records = append(j.Records, r)

	return s.write(j)
}

func validateIntent(r Record) error {
	if r.Key == "" || r.Action == "" || len(r.Before) == 0 || len(r.Preconditions) == 0 || !json.Valid(r.Before) ||
		!json.Valid(r.Preconditions) {
		return errors.New("incomplete intent")
	}

	if e := r.Owner.Validate(); e != nil {
		return e
	}

	return nil
}

func (s Store) Advance(key string, state State, result json.RawMessage) error {
	j, e := s.read()
	if e != nil {
		return e
	}

	for n := range j.Records {
		r := &j.Records[n]
		if r.Key != key {
			continue
		}

		if err := validateTransition(state, r); err != nil {
			return err
		}

		if len(result) == 0 || !json.Valid(result) {
			return errors.New("missing result")
		}

		j.Records[n].State = state
		if state == Acknowledged {
			j.Records[n].Acknowledgment = result
		} else {
			j.Records[n].Observed = result
		}

		return s.write(j)
	}

	return errors.New("operation not found")
}

func validateTransition(state State, r *Record) error {
	if r.Cleanup != "" {
		return errors.New("cannot advance restored operation")
	}

	if (r.State != Intent || state != Acknowledged) && (r.State != Acknowledged || state != Verified) {
		return errors.New("invalid journal transition")
	}

	return nil
}

func (s Store) SetDirty(dirty bool) error {
	j, e := s.read()
	if e != nil {
		return e
	}

	if !dirty {
		return errors.New("dirty state requires verified recovery")
	}

	j.Dirty = true

	return s.write(j)
}

func (s Store) write(j journal) (err error) {
	b, err := json.Marshal(j)
	if err != nil {
		return err
	}

	dir := filepath.Dir(s.Path)

	f, err := os.CreateTemp(dir, ".journal-*")
	if err != nil {
		return err
	}

	name := f.Name()
	defer func() { _ = f.Close(); _ = os.Remove(name) }()

	if err := f.Chmod(0o600); err != nil {
		return err
	}

	if _, err = f.Write(b); err != nil {
		return err
	}

	if err := f.Sync(); err != nil {
		return err
	}

	if err := f.Close(); err != nil {
		return err
	}

	if err := os.Rename(name, s.Path); err != nil {
		return err
	}

	d, err := os.Open(dir)
	if err != nil {
		return err
	}

	return errors.Join(d.Sync(), d.Close())
}
