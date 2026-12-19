package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	analysis "github.com/moeryomenko/k8labs/internal/experiment/analysis/cpulimits"
	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

var traceIdentity = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,255}$`)

type traceKey struct{ run, block, cell string }

type traceInput struct {
	Protocol string          `json:"protocol"`
	Rows     json.RawMessage `json:"trace_rows"`
}

type traceRow struct {
	RunID     string  `json:"run_id"`
	Block     string  `json:"block"`
	BlockID   string  `json:"block_id"`
	CellID    string  `json:"cell_id"`
	Event     string  `json:"event"`
	Timestamp *uint64 `json:"ts_ns"`
	PID       *uint64 `json:"pid"`
}

func readTraceInput(path string) (traceInput, []traceRow, error) {
	raw, err := evidencefile.ReadJSON(path, 64<<20)
	if err != nil {
		return traceInput{}, nil, err
	}

	var input traceInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return traceInput{}, nil, err
	}

	if input.Protocol != "cpu-limits-v1" || len(input.Rows) == 0 || string(input.Rows) == "null" {
		return traceInput{}, nil, errors.New("trace requires protocol and rows")
	}

	var rows []traceRow
	if err := json.Unmarshal(input.Rows, &rows); err != nil {
		return traceInput{}, nil, err
	}

	if len(rows) > 1000000 {
		return traceInput{}, nil, errors.New("too many trace rows")
	}

	return input, rows, nil
}

func traceRowBlock(r traceRow) (string, error) {
	block := r.Block
	if block == "" {
		block = r.BlockID
	}

	if r.Block != "" && r.BlockID != "" && r.Block != r.BlockID {
		return "", errors.New("ambiguous trace block")
	}

	return block, nil
}

func validTraceRow(r traceRow, block string, known map[traceKey]bool) bool {
	return traceIdentity.MatchString(r.RunID) && traceIdentity.MatchString(block) && traceIdentity.MatchString(r.CellID) &&
		r.Event != "" &&
		r.Timestamp != nil &&
		r.PID != nil &&
		*r.PID != 0 &&
		known[traceKey{r.RunID, block, r.CellID}]
}

func validateTraceRows(rows []traceRow, known map[traceKey]bool) error {
	for _, r := range rows {
		block, err := traceRowBlock(r)
		if err != nil {
			return err
		}

		if !validTraceRow(r, block, known) {
			return fmt.Errorf("trace row has unknown or incomplete identity")
		}
	}

	return nil
}

// attachTrace only joins explicit run/block/cell identities. This does not
// establish PID continuity or qualify the historical measurements.
func attachTrace(path string, cells []analysis.Cell, summary map[string]json.RawMessage) error {
	input, rows, err := readTraceInput(path)
	if err != nil {
		return err
	}

	known := map[traceKey]bool{}
	if err := collectTraceIdentities(cells, known); err != nil {
		return err
	}

	if err := validateTraceRows(rows, known); err != nil {
		return err
	}

	summary["trace_rows"] = input.Rows
	summary["trace_qualification"] = json.RawMessage(
		`"UNQUALIFIED: PID binding, loss and continuous ownership are not established by this join"`,
	)

	return nil
}

func collectTraceIdentities(cells []analysis.Cell, known map[traceKey]bool) error {
	for i := range cells {
		c := &cells[i]
		if !traceIdentity.MatchString(c.RunID) || !traceIdentity.MatchString(c.BlockID) ||
			!traceIdentity.MatchString(c.CellID) {
			return errors.New("invalid cell identity")
		}

		known[traceKey{c.RunID, c.BlockID, c.CellID}] = true
	}

	return nil
}
