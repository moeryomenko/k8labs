package analysis

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// ConfirmatoryEvidence is a candidate for validation only. Validation does
// not prove source authenticity, promote evidence or authorize dispatch.
type ConfirmatoryEvidence struct {
	Format        string               `json:"format"`
	Design        json.RawMessage      `json:"design"`
	DesignSHA256  string               `json:"design_sha256"`
	BindingSHA256 string               `json:"binding_sha256"`
	RunID         string               `json:"run_id"`
	BlockID       string               `json:"block_id"`
	AttemptID     string               `json:"attempt_id"`
	Records       []ConfirmatoryRecord `json:"records"`
}
type ConfirmatoryRecord struct {
	RunID     string          `json:"run_id"`
	BlockID   string          `json:"block_id"`
	AttemptID string          `json:"attempt_id"`
	CellID    string          `json:"cell_id"`
	Phase     string          `json:"phase"`
	Source    string          `json:"source"`
	Synthetic *bool           `json:"synthetic"`
	Status    string          `json:"status"`
	Payload   json.RawMessage `json:"payload"`
	SHA256    string          `json:"sha256"`
}
type confirmatoryDesign struct {
	Format  string `json:"format"`
	Phase   string `json:"phase"`
	BlockID string `json:"block_id"`
	Cells   []struct {
		ID      string   `json:"id"`
		Sources []string `json:"sources"`
	} `json:"cells"`
}

func sha(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func validSHA(s string) bool {
	if len(s) != 64 {
		return false
	}

	b, e := hex.DecodeString(s)

	return e == nil && hex.EncodeToString(b) == s
}

func decodeStrict(raw []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(target); err != nil {
		return err
	}

	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return errors.New("trailing JSON")
	}

	return nil
}

// checkPayload rejects ambiguous duplicate keys and nested provenance that
// contradicts the envelope. Hashes only check these local bytes; they do not
// establish authenticity or authorize a real admission.
func checkPayload(raw []byte) error {
	raw = bytes.TrimSpace(raw)
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()

	if len(raw) == 0 || raw[0] != '{' {
		return errors.New("evidence payload must be a nonempty object")
	}

	checker := payloadChecker{decoder: decoder}

	count, err := checker.value("", 0)
	if err != nil {
		return err
	}

	if count == 0 {
		return errors.New("empty evidence payload")
	}

	if _, err = decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing payload data")
	}

	return nil
}

type payloadChecker struct {
	decoder *json.Decoder
}

func (c *payloadChecker) value(field string, depth int) (int, error) {
	if depth > 128 {
		return 0, errors.New("payload nesting exceeds limit")
	}

	token, err := c.decoder.Token()
	if err != nil {
		return 0, err
	}

	if token == nil {
		return 0, errors.New("null evidence value")
	}

	if err := validatePayloadToken(field, token); err != nil {
		return 0, err
	}

	if delim, ok := token.(json.Delim); ok {
		return c.valueDelimiter(delim, depth)
	}

	return 1, nil
}

func validatePayloadToken(field string, token json.Token) error {
	if field == "synthetic" {
		if v, ok := token.(bool); !ok || v {
			return errors.New("synthetic payload provenance")
		}
	}

	if field == "phase" {
		if v, ok := token.(string); !ok || v != modeConfirmatory {
			return errors.New("non-confirmatory payload provenance")
		}
	}

	return nil
}

func (c *payloadChecker) valueDelimiter(delim json.Delim, depth int) (int, error) {
	switch delim {
	case '{':
		return c.object(depth)
	case '[':
		return c.array(depth)
	default:
		return 0, errors.New("invalid payload structure")
	}
}

func (c *payloadChecker) object(depth int) (int, error) {
	seen := map[string]bool{}

	for c.decoder.More() {
		keyToken, e := c.decoder.Token()
		if e != nil {
			return 0, e
		}

		key, ok := keyToken.(string)
		if !ok || seen[key] {
			return 0, errors.New("duplicate or invalid payload field")
		}

		seen[key] = true
		if _, e = c.value(key, depth+1); e != nil {
			return 0, e
		}
	}

	if _, e := c.decoder.Token(); e != nil {
		return 0, e
	}

	return len(seen), nil
}

func (c *payloadChecker) array(depth int) (int, error) {
	count := 0

	for c.decoder.More() {
		if _, e := c.value("", depth+1); e != nil {
			return 0, e
		}

		count++
	}

	if _, e := c.decoder.Token(); e != nil {
		return 0, e
	}

	return count, nil
}

// ParseConfirmatoryEvidence rejects ambiguous JSON before decoding the
// candidate. It performs no source authentication or promotion.
func ParseConfirmatoryEvidence(raw []byte) (ConfirmatoryEvidence, error) {
	var input ConfirmatoryEvidence
	if err := checkPayload(raw); err != nil {
		return input, err
	}

	if err := decodeStrict(raw, &input); err != nil {
		return input, err
	}

	return input, nil
}

// ValidateConfirmatoryEvidence fails the whole block on absent provenance,
// contamination, foreign identities or incomplete evidence. The expected
// cell/source set is read from the frozen design embedded in the input.
func ValidateConfirmatoryEvidence(input ConfirmatoryEvidence) error {
	if invalidConfirmatoryIdentity(input) {
		return errors.New("invalid evidence identity or frozen design digest")
	}

	var design confirmatoryDesign
	if err := decodeStrict(input.Design, &design); err != nil {
		return err
	}

	if design.Format != "k8labs.confirmatory-design/v1" || design.Phase != modeConfirmatory ||
		design.BlockID != input.BlockID ||
		len(design.Cells) == 0 {
		return errors.New("invalid confirmatory design")
	}

	return validateConfirmatoryDesignSources(input, &design)
}

func validateConfirmatoryDesignSources(input ConfirmatoryEvidence, design *confirmatoryDesign) error {
	allowed := map[string]bool{"workload": true, "observer": true, "cgroup": true, "pod-condition": true}
	required := map[string]bool{}

	cellIDs := map[string]bool{}
	for _, cell := range design.Cells {
		if cell.ID == "" || cellIDs[cell.ID] || len(cell.Sources) == 0 {
			return errors.New("invalid design cell")
		}

		cellIDs[cell.ID] = true
		for _, source := range cell.Sources {
			key := cell.ID + "\x00" + source
			if !allowed[source] || required[key] {
				return errors.New("unknown or duplicate design source")
			}

			required[key] = true
		}
	}

	return validateConfirmatoryRecords(input, allowed, required)
}

func validateConfirmatoryRecords(input ConfirmatoryEvidence, allowed, required map[string]bool) error {
	seen := map[string]bool{}

	for i := range input.Records {
		r := &input.Records[i]
		if err := validateConfirmatoryRecord(input, allowed, r); err != nil {
			return err
		}

		if err := recordConfirmatoryPayload(required, seen, r); err != nil {
			return err
		}
	}

	if len(seen) != len(required) {
		return errors.New("confirmatory block is incomplete")
	}

	return nil
}

func recordConfirmatoryPayload(required, seen map[string]bool, r *ConfirmatoryRecord) error {
	key := r.CellID + "\x00" + r.Source
	if !required[key] || seen[key] {
		return errors.New("unexpected or duplicate cell source")
	}

	seen[key] = true

	if !validSHA(r.SHA256) || !json.Valid(r.Payload) || sha(r.Payload) != r.SHA256 || checkPayload(r.Payload) != nil {
		return fmt.Errorf("invalid evidence payload for %s/%s", r.CellID, r.Source)
	}

	return nil
}

func validateConfirmatoryRecord(input ConfirmatoryEvidence, allowed map[string]bool, r *ConfirmatoryRecord) error {
	if r.RunID != input.RunID || r.BlockID != input.BlockID || r.AttemptID != input.AttemptID || r.CellID == "" {
		return errors.New("foreign or mixed attempt evidence")
	}

	if r.Phase != modeConfirmatory || r.Synthetic == nil || *r.Synthetic || r.Status != "complete" || !allowed[r.Source] {
		return errors.New("evidence is incomplete, synthetic, non-confirmatory or has unknown provenance")
	}

	return nil
}

func invalidConfirmatoryIdentity(input ConfirmatoryEvidence) bool {
	return input.Format != "k8labs.confirmatory-evidence/v1" || input.RunID == "" || input.BlockID == "" ||
		input.AttemptID == "" ||
		!validSHA(input.DesignSHA256) ||
		!validSHA(input.BindingSHA256) ||
		!json.Valid(input.Design) ||
		sha(input.Design) != input.DesignSHA256
}
