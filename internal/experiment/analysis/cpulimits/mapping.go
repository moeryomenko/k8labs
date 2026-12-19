package cpulimits

import (
	"errors"
	"io"
	"sort"
	"strings"

	design "github.com/moeryomenko/k8labs/internal/experiment/plan/cpulimits"
)

// CgroupMapping describes observed parameters and frozen requested resources.
// Observation alone does not establish protocol admission or successful tuning.
type CgroupMapping struct {
	Workload        string `json:"workload"`
	Policy          string `json:"policy"`
	Request         *int   `json:"request_millicores"`
	Limit           *int   `json:"limit_millicores"`
	PodWeight       string `json:"pod_cpu_weight"`
	PodMax          string `json:"pod_cpu_max"`
	ContainerWeight string `json:"container_cpu_weight"`
	ContainerMax    string `json:"container_cpu_max"`
}

type mappingGroup struct {
	workload, policy string
}
type mappingValues map[string]map[string]bool

// MapCgroups joins one phase by run, block and cell; unknown or mixed rows fail.
func MapCgroups(blocks, cgroups io.Reader, phase string, synthetic bool) ([]CgroupMapping, error) {
	if phase != modePilot && phase != phaseConfirmatory {
		return nil, errors.New("unsupported phase")
	}

	b, err := read(
		blocks,
		[]string{
			valueProtocol,
			fieldRunId,
			blockIDField,
			valueCellId,
			fieldPhase,
			"status",
			valueWorkload,
			valuePolicy,
			valueCondition,
		},
		synthetic,
	)
	if err != nil {
		return nil, err
	}

	rows, err := read(
		cgroups,
		[]string{valueProtocol, fieldRunId, blockIDField, valueCellId, "level", "window", "key", valueField},
		synthetic,
	)
	if err != nil {
		return nil, err
	}

	cells, err := collectMappingCells(b, phase)
	if err != nil {
		return nil, err
	}

	if len(cells) == 0 {
		return nil, errors.New("missing mapping cells")
	}

	groups, config, err := collectMappingGroups(rows, phase, cells)
	if err != nil {
		return nil, err
	}

	ordered := orderedMappingGroups(groups)

	out := make([]CgroupMapping, 0, len(ordered))
	for _, g := range ordered {
		d, v := config[g], groups[g]
		out = append(
			out,
			CgroupMapping{
				g.workload,
				g.policy,
				d.Request,
				d.Limit,
				formatCgroupValues(v["pod_slice.cpu.weight"]),
				formatCgroupMax(v, "pod_slice"),
				formatCgroupValues(v["container_leaf.cpu.weight"]),
				formatCgroupMax(v, "container_leaf"),
			},
		)
	}

	return out, nil
}

func collectMappingCells(b []map[string]string, phase string) (map[key]design.Cell, error) {
	known := map[string]design.Cell{}
	for _, d := range design.Cells() {
		known[d.ID] = d
	}

	cells := map[key]design.Cell{}

	var run string

	for _, r := range b {
		k := rowKey(r)

		d, ok := known[k.cell]
		if err := validateMappingCell(phase, cells, r, k, &d, ok); err != nil {
			return nil, err
		}

		if run != "" && run != k.run {
			return nil, errors.New("mixed runs")
		}

		run = k.run
		cells[k] = d
	}

	return cells, nil
}

func collectMappingGroups(
	rows []map[string]string,
	phase string,
	cells map[key]design.Cell,
) (groups map[mappingGroup]mappingValues, config map[mappingGroup]design.Cell, err error) {
	groups = map[mappingGroup]mappingValues{}
	config = map[mappingGroup]design.Cell{}

	for _, r := range rows {
		d, ok := cells[rowKey(r)]
		if !ok {
			return nil, nil, errors.New("cgroup references unknown cell")
		}

		if p, ok := r[fieldPhase]; ok && p != phase {
			return nil, nil, errors.New("mixed phase")
		}

		if invalidCgroupWindow(r) {
			continue
		}

		if !trackedCgroupKey(r["key"]) {
			continue
		}

		if err := validateCgroupParameter(r); err != nil {
			return nil, nil, err
		}

		g := mappingGroup{d.Workload, d.Policy}
		config[g] = d
		recordMappingGroup(groups, g, r)
	}

	return groups, config, nil
}

func trackedCgroupKey(key string) bool {
	return key == valueCpuWeight || key == valueCpuMaxQuota || key == cpuMaxPeriodField
}

func recordMappingGroup(groups map[mappingGroup]mappingValues, g mappingGroup, r map[string]string) {
	if groups[g] == nil {
		groups[g] = mappingValues{}
	}

	field := r["level"] + "." + r["key"]
	if groups[g][field] == nil {
		groups[g][field] = map[string]bool{}
	}

	groups[g][field][r[valueField]] = true
}

func orderedMappingGroups(groups map[mappingGroup]mappingValues) []mappingGroup {
	ordered := make([]mappingGroup, 0, len(groups))
	for g := range groups {
		ordered = append(ordered, g)
	}

	sort.Slice(ordered, func(i, j int) bool { return mappingGroupLess(ordered[i], ordered[j]) })

	return ordered
}

func mappingGroupLess(a, b mappingGroup) bool {
	if a.workload != b.workload {
		return a.workload < b.workload
	}

	return a.policy < b.policy
}

func formatCgroupValues(v map[string]bool) string {
	if len(v) == 0 {
		return "not recorded"
	}

	list := make([]string, 0, len(v))
	for x := range v {
		list = append(list, x)
	}

	sort.Strings(list)

	return strings.Join(list, ", ")
}

func formatCgroupMax(v mappingValues, level string) string {
	q, p := v[level+".cpu.max.quota"], v[level+".cpu.max.period"]
	if len(q) == 0 || len(p) == 0 {
		return "not recorded"
	}

	return formatCgroupValues(q) + " " + formatCgroupValues(p)
}

func validateMappingCell(
	phase string,
	cells map[key]design.Cell,
	r map[string]string,
	k key,
	d *design.Cell,
	ok bool,
) error {
	if !ok || k.run == "" || k.block == "" || r[fieldPhase] != phase || r["status"] != statusComplete ||
		d.Workload != r[valueWorkload] ||
		d.Policy != r[valuePolicy] ||
		d.Condition != r[valueCondition] {
		return errors.New("invalid mapping cell")
	}

	if _, ok := cells[k]; ok {
		return errors.New("duplicate mapping cell")
	}

	return nil
}

func validateCgroupParameter(r map[string]string) error {
	if r[valueField] == "" {
		return errors.New("empty cgroup parameter")
	}

	if r[valueField] != "max" || r["key"] != valueCpuMaxQuota {
		if _, err := numeric(r[valueField]); err != nil {
			return err
		}
	}

	return nil
}

func invalidCgroupWindow(r map[string]string) bool {
	return r["window"] != "end" ||
		(r["level"] != "pod_slice" && r["level"] != "container_scope" && r["level"] != "container_leaf")
}
