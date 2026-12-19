package modes

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"

	"github.com/moeryomenko/k8labs/internal/experiment/plan/kernel"
)

var smokeCell = regexp.MustCompile(`^b001-p\d{2}$`)

type SmokeProvenance struct {
	RunID         string `json:"run_id"`
	BootID        string `json:"boot_id"`
	Node          string `json:"node"`
	Kernel        string `json:"kernel"`
	CPUBurnSHA256 string `json:"cpu_burn_sha256"`
	WakeupSHA256  string `json:"wakeup_latency_sha256"`
	SelfReported  bool   `json:"self_reported"`
}

func validDigest(value string) bool {
	raw, err := hex.DecodeString(value)
	return err == nil && len(raw) == 32
}

// AnalyzeSmoke validates self-reported isolated guest scope and matching boot,
// run and cell identities. It never grants campaign eligibility or attests the
// machine that supplied the files.
func AnalyzeSmoke(raw, metaRaw []byte) (Result, error) {
	var meta struct {
		Meta
		Smoke         *bool    `json:"smoke"`
		Synthetic     *bool    `json:"synthetic"`
		Confirmatory  *bool    `json:"confirmatory"`
		RunID         string   `json:"run_id"`
		Seed          *int64   `json:"seed"`
		Cells         *int     `json:"cells"`
		PlanFormat    string   `json:"plan_format"`
		Node          string   `json:"node"`
		Kernel        string   `json:"kernel"`
		CPUBurnSHA256 string   `json:"cpu_burn_sha256"`
		WakeupSHA256  string   `json:"wakeup_latency_sha256"`
		Scope         string   `json:"scope"`
		BootID        string   `json:"boot_id"`
		Duration      *float64 `json:"duration_s"`
		Warmup        *float64 `json:"warmup_s"`
	}
	if err := json.Unmarshal(metaRaw, &meta); err != nil {
		return Result{}, err
	}
	if meta.Smoke == nil || !*meta.Smoke || meta.Synthetic == nil || *meta.Synthetic || meta.Confirmatory == nil ||
		*meta.Confirmatory ||
		meta.RunID != "disposable-modes-smoke" ||
		meta.Seed == nil ||
		*meta.Seed != 17 ||
		meta.Cells == nil ||
		*meta.Cells != 20 ||
		meta.PlanFormat != "k8labs.kernel-preview/v1" ||
		meta.Scope != "disposable-kvm-guest" ||
		meta.BootID == "" ||
		meta.Duration == nil ||
		*meta.Duration != 1 ||
		meta.Warmup == nil ||
		*meta.Warmup != 0 ||
		meta.CPUs != 2 ||
		meta.Reps != 1 ||
		len(meta.Modes) != 5 ||
		len(meta.Scenarios) != 4 {
		return Result{}, errors.New("invalid isolated smoke scope")
	}
	if meta.Node != "disposable-"+meta.BootID || meta.Kernel == "" || !validDigest(meta.CPUBurnSHA256) ||
		!validDigest(meta.WakeupSHA256) {
		return Result{}, errors.New("missing or inconsistent smoke provenance")
	}
	planned, err := kernel.Modes(1, 17)
	if err != nil {
		return Result{}, err
	}
	type expectedRow struct {
		cell  kernel.Cell
		group kernel.Group
	}
	var expected []expectedRow
	for _, cell := range planned.Blocks[0].Cells {
		for i := range cell.Groups {
			expected = append(expected, expectedRow{cell: cell, group: cell.Groups[i]})
		}
	}
	var rows []Row
	pairIDs, idPairs := map[string]string{}, map[string]string{}
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var identity struct {
			RunID         string `json:"run_id"`
			BootID        string `json:"boot_id"`
			CellID        string `json:"cell_id"`
			Smoke         *bool  `json:"smoke"`
			Scenario      string `json:"scenario"`
			Mode          string `json:"mode"`
			Group         string `json:"group"`
			Kind          string `json:"kind"`
			Parent        string `json:"parent"`
			Weight        int    `json:"weight"`
			Threads       int    `json:"threads"`
			CPUMax        string `json:"cpu_max"`
			CPUWeightRead string `json:"cpu_weight_read"`
		}
		if err := json.Unmarshal(line, &identity); err != nil {
			return Result{}, err
		}
		if identity.Smoke == nil || !*identity.Smoke || identity.RunID != "disposable-modes-smoke" ||
			identity.BootID != meta.BootID ||
			!smokeCell.MatchString(identity.CellID) {
			return Result{}, errors.New("smoke row identity mismatch")
		}
		if len(rows) >= len(expected) {
			return Result{}, errors.New("extra smoke row")
		}
		want := expected[len(rows)]
		cpuMax := want.group.CPUMax
		if cpuMax == "" {
			cpuMax = "max 100000"
		}
		if identity.CellID != want.cell.ID || identity.Mode != want.cell.Arm || identity.Scenario != want.cell.Scenario ||
			identity.Group != want.group.Name ||
			identity.Kind != want.group.Kind ||
			identity.Parent != want.group.Parent ||
			identity.Weight != want.group.Weight ||
			identity.Threads != want.group.Threads ||
			identity.CPUMax != cpuMax ||
			identity.CPUWeightRead != strconv.Itoa(want.group.Weight) {
			return Result{}, errors.New("smoke row differs from planned cell or cgroup readback")
		}
		pair := identity.Scenario + "/" + identity.Mode
		if old := pairIDs[pair]; old != "" && old != identity.CellID {
			return Result{}, fmt.Errorf("multiple cell IDs for %s", pair)
		}
		if old := idPairs[identity.CellID]; old != "" && old != pair {
			return Result{}, errors.New("cell ID reused across modes or scenarios")
		}
		pairIDs[pair], idPairs[identity.CellID] = identity.CellID, pair
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(line, &fields); err != nil {
			return Result{}, err
		}
		for _, key := range []string{"scenario", "mode", fieldGroup, "kind", "rep", "usage_usec", "elapsed_s", "weight", "threads", fieldCpus} {
			if v, ok := fields[key]; !ok || string(v) == nullText {
				return Result{}, fmt.Errorf("missing row %s", key)
			}
		}
		var row Row
		if err := json.Unmarshal(line, &row); err != nil {
			return Result{}, err
		}
		rows = append(rows, row)
	}
	if err := scanner.Err(); err != nil {
		return Result{}, err
	}
	if len(pairIDs) != 20 {
		return Result{}, errors.New("incomplete 20-cell smoke")
	}
	result, err := Analyze(rows, meta.Meta)
	if err != nil {
		return Result{}, err
	}
	result.Synthetic = false
	result.Scope = "disposable-kvm-guest-smoke (self-reported)"
	result.CampaignEligible = false
	result.Provenance = &SmokeProvenance{
		RunID:         meta.RunID,
		BootID:        meta.BootID,
		Node:          meta.Node,
		Kernel:        meta.Kernel,
		CPUBurnSHA256: meta.CPUBurnSHA256,
		WakeupSHA256:  meta.WakeupSHA256,
		SelfReported:  true,
	}
	return result, nil
}
