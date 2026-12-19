package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/moeryomenko/k8labs/internal/experiment/cputrace"
	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
	"github.com/moeryomenko/k8labs/internal/experiment/plan/cpulimits"
)

type binding struct {
	RunID  string   `json:"run_id"`
	Block  string   `json:"block"`
	CellID string   `json:"cell_id"`
	PodUID string   `json:"pod_uid"`
	PIDs   []uint64 `json:"pids"`
}
type bindingFile struct {
	Cells []binding `json:"cells"`
}
type cellStatus struct {
	Status   string          `json:"status"`
	PodUID   string          `json:"pod_uid"`
	Started  string          `json:"started_at"`
	Finished string          `json:"finished_at"`
	Teardown string          `json:"teardown"`
	Error    json.RawMessage `json:"error"`
}
type pilotRow struct {
	RunID     string  `json:"run_id"`
	Block     string  `json:"block"`
	CellID    string  `json:"cell_id"`
	PodUID    string  `json:"pod_uid"`
	Event     string  `json:"event"`
	Timestamp uint64  `json:"ts_ns"`
	PID       uint64  `json:"pid"`
	Latency   *uint64 `json:"latency_ns,omitempty"`
}
type pilotCell struct {
	RunID  string `json:"run_id"`
	Block  string `json:"block"`
	CellID string `json:"cell_id"`
	PodUID string `json:"pod_uid"`
	Rows   int    `json:"rows"`
}
type pilotOutput struct {
	Protocol      string      `json:"protocol"`
	Qualification string      `json:"qualification"`
	Rows          []pilotRow  `json:"trace_rows"`
	Cells         []pilotCell `json:"cells"`
}

var (
	blockPattern = regexp.MustCompile(`^block-\d{1,6}$`)
	safeUID      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,255}$`)
)

func strictJSON(raw []byte, out any) error {
	if err := evidencefile.ValidateJSON(raw, 4<<20); err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(out)
}

func pilot(root, bindingPath, dest string, out io.Writer) error {
	if root == "" || bindingPath == "" || dest == "" {
		return errors.New("pilot root, PID bindings and fresh output directory required")
	}
	raw, err := evidencefile.Read(bindingPath, 4<<20)
	if err != nil {
		return err
	}
	var mapping bindingFile
	if err := strictJSON(raw, &mapping); err != nil {
		return err
	}
	if len(mapping.Cells) == 0 || len(mapping.Cells) > 1000 {
		return errors.New("invalid binding count")
	}
	known := map[string]bool{}
	for _, c := range cpulimits.Cells() {
		known[c.ID] = true
	}
	seen := map[string]bool{}
	runID := ""
	for _, b := range mapping.Cells {
		key := b.Block + "/" + b.CellID
		blockNumber, blockErr := strconv.Atoi(strings.TrimPrefix(b.Block, "block-"))
		if !blockPattern.MatchString(b.Block) || blockErr != nil || blockNumber < 1 || b.RunID == "" ||
			len(validation.IsValidLabelValue(b.RunID)) != 0 ||
			!known[b.CellID] ||
			!safeUID.MatchString(b.PodUID) ||
			len(b.PIDs) == 0 ||
			len(b.PIDs) > 128 ||
			seen[key] {
			return errors.New("invalid or duplicate cell binding")
		}
		if runID == "" {
			runID = b.RunID
		} else if runID != b.RunID {
			return errors.New("mixed run identities")
		}
		seen[key] = true
	}
	sort.Slice(mapping.Cells, func(i, j int) bool {
		if mapping.Cells[i].Block != mapping.Cells[j].Block {
			return mapping.Cells[i].Block < mapping.Cells[j].Block
		}
		return mapping.Cells[i].CellID < mapping.Cells[j].CellID
	})
	result := pilotOutput{
		Protocol:      "cpu-limits-v1",
		Qualification: "Unqualified historical trace: supplied PID bindings are not proof of process identity, coverage, loss, run ownership or continuity.",
		Rows:          []pilotRow{},
		Cells:         []pilotCell{},
	}
	files := map[string][]byte{}
	totalTraceBytes, totalEvents := 0, 0
	for _, binding := range mapping.Cells {
		base := filepath.Join("cells", binding.Block, binding.CellID)
		raw, err := evidencefile.ReadBeneath(root, filepath.Join(base, "status.json"), 1<<20)
		if err != nil {
			return err
		}
		if err := validateCellStatus(binding, raw); err != nil {
			return err
		}
		trace, err := evidencefile.ReadBeneath(root, filepath.Join(base, "trace", "raw", "sched-trace.csv"), 64<<20)
		if err != nil {
			return err
		}
		totalTraceBytes += len(trace)
		if totalTraceBytes > 256<<20 {
			return errors.New("pilot trace inputs too large")
		}
		events, err := cputrace.ParseCSV(trace)
		if err != nil {
			return err
		}
		if err := validateTraceIdentities(binding, events); err != nil {
			return err
		}
		totalEvents += len(events)
		if totalEvents > 1000000 {
			return errors.New("too many pilot trace events")
		}
		summary, err := cputrace.Summarize(events, binding.PIDs)
		if err != nil {
			return err
		}
		ids := map[uint64]bool{}
		for _, id := range binding.PIDs {
			ids[id] = true
		}
		compressed, err := filtered(events, ids)
		if err != nil {
			return err
		}
		data, err := json.MarshalIndent(summary, "", "  ")
		if err != nil {
			return err
		}
		prefix := binding.Block + "--" + binding.CellID
		files[prefix+"--trace-summary.json"] = append(data, '\n')
		files[prefix+"--filtered-trace.csv.gz"] = compressed
		before := len(result.Rows)
		for _, d := range summary.Delays {
			latency := d.Delay
			result.Rows = append(
				result.Rows,
				pilotRow{binding.RunID, binding.Block, binding.CellID, binding.PodUID, "runqueue_delay", d.Switch, d.PID, &latency},
			)
		}
		for _, v := range summary.OnCPU {
			result.Rows = append(
				result.Rows,
				pilotRow{binding.RunID, binding.Block, binding.CellID, binding.PodUID, "on_cpu_start", v.Start, v.PID, nil},
				pilotRow{binding.RunID, binding.Block, binding.CellID, binding.PodUID, "on_cpu_end", v.End, v.PID, nil},
			)
		}
		for _, v := range summary.Throttle {
			result.Rows = append(
				result.Rows,
				pilotRow{binding.RunID, binding.Block, binding.CellID, binding.PodUID, v.Event, v.Timestamp, v.PID, nil},
			)
		}
		result.Cells = append(
			result.Cells,
			pilotCell{binding.RunID, binding.Block, binding.CellID, binding.PodUID, len(result.Rows) - before},
		)
	}
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return err
	}
	files["pilot-trace.json"] = append(data, '\n')
	if err := evidencefile.PublishDir(dest, files); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "wrote %d unqualified trace rows for %d cells\n", len(result.Rows), len(result.Cells))
	return err
}

func validateTraceIdentities(binding binding, events []cputrace.Event) error {
	expectedBlock, _ := strconv.Atoi(strings.TrimPrefix(binding.Block, "block-"))
	for _, event := range events {
		if protocol := event.Value("protocol"); protocol != "" && protocol != "cpu-limits-v1" {
			return errors.New("trace protocol mismatch")
		}
		if run := event.Value("run_id"); run != "" && run != binding.RunID {
			return errors.New("trace run mismatch")
		}
		if cell := event.Value("cell_id"); cell != "" && cell != binding.CellID {
			return errors.New("trace cell mismatch")
		}
		if block := event.Value("block_id"); block != "" {
			n, e := strconv.Atoi(block)
			if e != nil || n != expectedBlock {
				return errors.New("trace block mismatch")
			}
		}
	}
	return nil
}

func validateCellStatus(binding binding, raw []byte) error {
	var status cellStatus
	if err := strictJSON(raw, &status); err != nil {
		return err
	}
	start, e := time.Parse(time.RFC3339Nano, status.Started)
	if e != nil {
		return errors.New("invalid start time")
	}
	end, e := time.Parse(time.RFC3339Nano, status.Finished)
	if e != nil || end.Before(start) || status.Status != "complete" || status.Teardown != "complete" ||
		status.PodUID != binding.PodUID ||
		!bytes.Equal(bytes.TrimSpace(status.Error), []byte("null")) {
		return errors.New("incomplete or mismatched cell status")
	}
	return nil
}

func pilotCommand(args []string, out io.Writer) error {
	f := flag.NewFlagSet("pilot", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	root := f.String("pilot-root", "", "")
	bindings := f.String("targets-json", "", "")
	dest := f.String("output-dir", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	return pilot(*root, *bindings, *dest, out)
}
