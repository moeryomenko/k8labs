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

func validPilotBinding(b binding, blockNumber int, blockErr error, known map[string]bool) bool {
	return blockPattern.MatchString(b.Block) && blockErr == nil && blockNumber >= 1 && b.RunID != "" &&
		len(validation.IsValidLabelValue(b.RunID)) == 0 && known[b.CellID] &&
		safeUID.MatchString(b.PodUID) && len(b.PIDs) >= 1 && len(b.PIDs) <= 128
}

func validatePilotBinding(b binding, seen, known map[string]bool) (string, error) {
	key := b.Block + "/" + b.CellID

	blockNumber, blockErr := strconv.Atoi(strings.TrimPrefix(b.Block, "block-"))
	if !validPilotBinding(b, blockNumber, blockErr, known) || seen[key] {
		return "", errors.New("invalid or duplicate cell binding")
	}

	return key, nil
}

func validatePilotBindings(cells []binding) error {
	known := map[string]bool{}
	for _, c := range cpulimits.Cells() {
		known[c.ID] = true
	}

	seen := map[string]bool{}
	runID := ""

	for _, b := range cells {
		key, err := validatePilotBinding(b, seen, known)
		if err != nil {
			return err
		}

		if runID == "" {
			runID = b.RunID
		} else if runID != b.RunID {
			return errors.New("mixed run identities")
		}

		seen[key] = true
	}

	return nil
}

func loadPilotBindings(bindingPath string) (bindingFile, error) {
	raw, err := evidencefile.Read(bindingPath, 4<<20)
	if err != nil {
		return bindingFile{}, err
	}

	var mapping bindingFile
	if err := strictJSON(raw, &mapping); err != nil {
		return bindingFile{}, err
	}

	if len(mapping.Cells) == 0 || len(mapping.Cells) > 1000 {
		return bindingFile{}, errors.New("invalid binding count")
	}

	if err := validatePilotBindings(mapping.Cells); err != nil {
		return bindingFile{}, err
	}

	return mapping, nil
}

func sortPilotBindings(cells []binding) {
	sort.Slice(cells, func(i, j int) bool {
		if cells[i].Block != cells[j].Block {
			return cells[i].Block < cells[j].Block
		}

		return cells[i].CellID < cells[j].CellID
	})
}

func readPilotCellTrace(root string, binding binding) ([]byte, error) {
	base := filepath.Join("cells", binding.Block, binding.CellID)

	raw, err := evidencefile.ReadBeneath(root, filepath.Join(base, "status.json"), 1<<20)
	if err != nil {
		return nil, err
	}

	if err := validateCellStatus(binding, raw); err != nil {
		return nil, err
	}

	return evidencefile.ReadBeneath(root, filepath.Join(base, "trace", "raw", "sched-trace.csv"), 64<<20)
}

func summarizePilotCell(
	binding binding,
	events []cputrace.Event,
) (summary cputrace.Summary, compressed, data []byte, err error) {
	summary, err = cputrace.Summarize(events, binding.PIDs)
	if err != nil {
		return cputrace.Summary{}, nil, nil, err
	}

	ids := map[uint64]bool{}
	for _, id := range binding.PIDs {
		ids[id] = true
	}

	compressed, err = filtered(events, ids)
	if err != nil {
		return cputrace.Summary{}, nil, nil, err
	}

	data, err = json.MarshalIndent(summary, "", "  ")
	if err != nil {
		return cputrace.Summary{}, nil, nil, err
	}

	return summary, compressed, append(data, '\n'), nil
}

func appendPilotCellResults(result *pilotOutput, binding binding, summary cputrace.Summary) {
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

func processPilotBinding(
	root string,
	binding binding,
	result *pilotOutput,
	files map[string][]byte,
	totalTraceBytes, totalEvents *int,
) error {
	trace, err := readPilotCellTrace(root, binding)
	if err != nil {
		return err
	}

	*totalTraceBytes += len(trace)
	if *totalTraceBytes > 256<<20 {
		return errors.New("pilot trace inputs too large")
	}

	events, err := cputrace.ParseCSV(trace)
	if err != nil {
		return err
	}

	if err := validateTraceIdentities(binding, events); err != nil {
		return err
	}

	*totalEvents += len(events)
	if *totalEvents > 1000000 {
		return errors.New("too many pilot trace events")
	}

	summary, compressed, data, err := summarizePilotCell(binding, events)
	if err != nil {
		return err
	}

	prefix := binding.Block + "--" + binding.CellID
	files[prefix+"--trace-summary.json"] = data
	files[prefix+"--filtered-trace.csv.gz"] = compressed

	appendPilotCellResults(result, binding, summary)

	return nil
}

func pilot(root, bindingPath, dest string, out io.Writer) error {
	if root == "" || bindingPath == "" || dest == "" {
		return errors.New("pilot root, PID bindings and fresh output directory required")
	}

	mapping, err := loadPilotBindings(bindingPath)
	if err != nil {
		return err
	}

	sortPilotBindings(mapping.Cells)
	result := pilotOutput{
		Protocol:      "cpu-limits-v1",
		Qualification: "Unqualified historical trace: supplied PID bindings are not proof of process identity, coverage, loss, run ownership or continuity.",
		Rows:          []pilotRow{},
		Cells:         []pilotCell{},
	}
	files := map[string][]byte{}

	totalTraceBytes, totalEvents := 0, 0
	for _, binding := range mapping.Cells {
		if err := processPilotBinding(root, binding, &result, files, &totalTraceBytes, &totalEvents); err != nil {
			return err
		}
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

func validateTraceEventIdentity(binding binding, expectedBlock int, event cputrace.Event) error {
	if protocol := event.Value("protocol"); protocol != "" && protocol != "cpu-limits-v1" {
		return errors.New("trace protocol mismatch")
	}

	if run := event.Value("run_id"); run != "" && run != binding.RunID {
		return errors.New("trace run mismatch")
	}

	if cell := event.Value("cell_id"); cell != "" && cell != binding.CellID {
		return errors.New("trace cell mismatch")
	}

	block := event.Value("block_id")
	if block == "" {
		return nil
	}

	n, err := strconv.Atoi(block)
	if err != nil || n != expectedBlock {
		return errors.New("trace block mismatch")
	}

	return nil
}

func validateTraceIdentities(binding binding, events []cputrace.Event) error {
	expectedBlock, _ := strconv.Atoi(strings.TrimPrefix(binding.Block, "block-"))
	for _, event := range events {
		if err := validateTraceEventIdentity(binding, expectedBlock, event); err != nil {
			return err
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
