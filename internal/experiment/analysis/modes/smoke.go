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

type smokeMeta struct {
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

type smokeRowIdentity struct {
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

type expectedSmokeRow struct {
	cell  kernel.Cell
	group kernel.Group
}

// AnalyzeSmoke validates self-reported isolated guest scope and matching boot,
// run and cell identities. It never grants campaign eligibility or attests the
// machine that supplied the files.
func AnalyzeSmoke(raw, metaRaw []byte) (Result, error) {
	var meta smokeMeta
	if err := json.Unmarshal(metaRaw, &meta); err != nil {
		return Result{}, err
	}

	if err := validateSmokeScope(meta); err != nil {
		return Result{}, err
	}

	if err := validateSmokeProvenance(meta); err != nil {
		return Result{}, err
	}

	planned, err := kernel.Modes(1, 17)
	if err != nil {
		return Result{}, err
	}

	expected := expectedSmokeRows(planned)

	rows, pairCount, err := parseSmokeRows(raw, meta, expected)
	if err != nil {
		return Result{}, err
	}

	if pairCount != 20 {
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

func validateSmokeScope(meta smokeMeta) error {
	if !smokeFlagsValid(meta) || !smokeIdentityValid(meta) || !smokeDurationValid(meta) || !smokeScheduleValid(meta) {
		return errors.New("invalid isolated smoke scope")
	}

	return nil
}

func smokeFlagsValid(meta smokeMeta) bool {
	return meta.Smoke != nil && *meta.Smoke && meta.Synthetic != nil && !*meta.Synthetic &&
		meta.Confirmatory != nil && !*meta.Confirmatory
}

func smokeIdentityValid(meta smokeMeta) bool {
	return meta.RunID == "disposable-modes-smoke" && meta.Seed != nil && *meta.Seed == 17 &&
		meta.Cells != nil && *meta.Cells == 20 && meta.PlanFormat == "k8labs.kernel-preview/v1" &&
		meta.Scope == "disposable-kvm-guest" && meta.BootID != ""
}

func smokeDurationValid(meta smokeMeta) bool {
	return meta.Duration != nil && *meta.Duration == 1 && meta.Warmup != nil && *meta.Warmup == 0
}

func smokeScheduleValid(meta smokeMeta) bool {
	return meta.CPUs == 2 && meta.Reps == 1 && len(meta.Modes) == 5 && len(meta.Scenarios) == 4
}

func validateSmokeProvenance(meta smokeMeta) error {
	if meta.Node != "disposable-"+meta.BootID || meta.Kernel == "" || !validDigest(meta.CPUBurnSHA256) ||
		!validDigest(meta.WakeupSHA256) {
		return errors.New("missing or inconsistent smoke provenance")
	}

	return nil
}

func expectedSmokeRows(planned kernel.Preview) []expectedSmokeRow {
	var expected []expectedSmokeRow

	for _, cell := range planned.Blocks[0].Cells {
		for i := range cell.Groups {
			expected = append(expected, expectedSmokeRow{cell: cell, group: cell.Groups[i]})
		}
	}

	return expected
}

func parseSmokeRows(raw []byte, meta smokeMeta, expected []expectedSmokeRow) ([]Row, int, error) {
	var rows []Row

	pairIDs, idPairs := map[string]string{}, map[string]string{}
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 4096), 1<<20)

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}

		identity, err := readSmokeIdentity(line, meta.BootID)
		if err != nil {
			return nil, 0, err
		}

		if len(rows) >= len(expected) {
			return nil, 0, errors.New("extra smoke row")
		}

		if err := validateSmokeRowAgainstPlan(identity, expected[len(rows)]); err != nil {
			return nil, 0, err
		}

		if err := recordSmokePair(pairIDs, idPairs, identity); err != nil {
			return nil, 0, err
		}

		row, err := parseSmokePlanRow(line)
		if err != nil {
			return nil, 0, err
		}

		rows = append(rows, row)
	}

	if err := scanner.Err(); err != nil {
		return nil, 0, err
	}

	return rows, len(pairIDs), nil
}

func readSmokeIdentity(line []byte, bootID string) (smokeRowIdentity, error) {
	var identity smokeRowIdentity
	if err := json.Unmarshal(line, &identity); err != nil {
		return identity, err
	}

	if identity.Smoke == nil || !*identity.Smoke || identity.RunID != "disposable-modes-smoke" ||
		identity.BootID != bootID ||
		!smokeCell.MatchString(identity.CellID) {
		return smokeRowIdentity{}, errors.New("smoke row identity mismatch")
	}

	return identity, nil
}

func validateSmokeRowAgainstPlan(identity smokeRowIdentity, want expectedSmokeRow) error {
	cpuMax := want.group.CPUMax
	if cpuMax == "" {
		cpuMax = "max 100000"
	}

	if !smokeRowMatchesPlan(identity, want, cpuMax) {
		return errors.New("smoke row differs from planned cell or cgroup readback")
	}

	return nil
}

func smokeRowMatchesPlan(identity smokeRowIdentity, want expectedSmokeRow, cpuMax string) bool {
	return smokeRowMatchesCell(identity, want.cell) && smokeRowMatchesGroup(identity, want.group, cpuMax)
}

func smokeRowMatchesCell(identity smokeRowIdentity, cell kernel.Cell) bool {
	return identity.CellID == cell.ID && identity.Mode == cell.Arm && identity.Scenario == cell.Scenario
}

func smokeRowMatchesGroup(identity smokeRowIdentity, group kernel.Group, cpuMax string) bool {
	return identity.Group == group.Name && identity.Kind == group.Kind && identity.Parent == group.Parent &&
		identity.Weight == group.Weight && identity.Threads == group.Threads && identity.CPUMax == cpuMax &&
		identity.CPUWeightRead == strconv.Itoa(group.Weight)
}

func recordSmokePair(pairIDs, idPairs map[string]string, identity smokeRowIdentity) error {
	pair := identity.Scenario + "/" + identity.Mode
	if old := pairIDs[pair]; old != "" && old != identity.CellID {
		return fmt.Errorf("multiple cell IDs for %s", pair)
	}

	if old := idPairs[identity.CellID]; old != "" && old != pair {
		return errors.New("cell ID reused across modes or scenarios")
	}

	pairIDs[pair], idPairs[identity.CellID] = identity.CellID, pair

	return nil
}

func parseSmokePlanRow(line []byte) (Row, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(line, &fields); err != nil {
		return Row{}, err
	}

	for _, key := range []string{"scenario", "mode", fieldGroup, "kind", "rep", "usage_usec", "elapsed_s", "weight", "threads", fieldCpus} {
		if v, ok := fields[key]; !ok || string(v) == nullText {
			return Row{}, fmt.Errorf("missing row %s", key)
		}
	}

	var row Row
	if err := json.Unmarshal(line, &row); err != nil {
		return Row{}, err
	}

	return row, nil
}
