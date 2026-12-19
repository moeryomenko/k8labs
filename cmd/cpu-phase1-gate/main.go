// cpu-phase1-gate evaluates supplied, previously captured phase 1 observations.
// It does not discover a node or establish observation provenance.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

type environment struct {
	Node       string `json:"node_name"`
	Kernel     string `json:"kernel_release"`
	Boot       string `json:"boot_id"`
	KernelMode struct {
		SMP    bool  `json:"smp"`
		Online []int `json:"online_cpus"`
		Max    int   `json:"max_cpus"`
	} `json:"kernel_mode"`
	Cgroup struct {
		Version int  `json:"cgroup_version"`
		CPU     bool `json:"cpu_controller"`
		Max     bool `json:"cpu_max_available"`
		Stat    bool `json:"cpu_stat_available"`
	} `json:"cgroup"`
	BPF struct {
		BTF      bool     `json:"btf_vmlinux"`
		Trace    bool     `json:"tracefs_mounted"`
		Bpftrace string   `json:"bpftrace_version"`
		Bpftool  string   `json:"bpftool_version"`
		Runqlat  bool     `json:"runqlat_available"`
		Runqlen  bool     `json:"runqlen_available"`
		Events   []string `json:"sched_tracepoints"`
	} `json:"bpf"`
}
type group struct {
	Pod       string  `json:"pod_name"`
	Namespace string  `json:"namespace"`
	Container string  `json:"container_name"`
	ID        string  `json:"container_id"`
	Path      string  `json:"cgroup_path"`
	Request   *string `json:"requests_cpu"`
	Limit     *string `json:"limits_cpu"`
	Weight    *uint64 `json:"cpu_weight"`
	Quota     *uint64 `json:"cpu_max_quota"`
	Period    *uint64 `json:"cpu_max_period"`
	Usage     *uint64 `json:"usage_usec"`
	Periods   *uint64 `json:"nr_periods"`
	Throttled *uint64 `json:"nr_throttled"`
}
type check struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail"`
}
type result struct {
	Scope              string  `json:"scope"`
	ProvenanceVerified bool    `json:"provenance_verified"`
	Passed             bool    `json:"passed"`
	Checks             []check `json:"checks"`
}

func (r *result) add(name string, ok bool, detail string) {
	r.Checks = append(r.Checks, check{name, ok, detail})
	if !ok {
		r.Passed = false
	}
}

func envGate(e environment) result {
	r := result{Scope: "offline supplied observation", Passed: true, Checks: []check{}}
	r.add(
		"identity",
		e.Node != "" && e.Node != statusUnknown && e.Kernel != "" && e.Kernel != statusUnknown && e.Boot != "" &&
			e.Boot != statusUnknown,
		"node, kernel and boot identity",
	)
	checkKernelModes(e, &r)
	checkBPFSupport(e, &r)

	return r
}

func checkBPFSupport(e environment, r *result) {
	r.add(
		"bpf",
		e.BPF.BTF && e.BPF.Trace && e.BPF.Bpftrace != "" && e.BPF.Bpftool != "" && e.BPF.Runqlat && e.BPF.Runqlen,
		"BTF, tracefs and tracing tools",
	)

	events := map[string]bool{}
	for _, event := range e.BPF.Events {
		events[event] = true
	}

	r.add(
		"tracepoints",
		events["sched_switch"] && events["sched_wakeup"] && events["sched_stat_runtime"],
		"required scheduler tracepoints",
	)
}

func checkKernelModes(e environment, r *result) {
	seen := map[int]bool{}

	valid := len(e.KernelMode.Online) > 0 && e.KernelMode.Max > 0
	for _, cpu := range e.KernelMode.Online {
		if cpu < 0 || cpu >= e.KernelMode.Max || seen[cpu] {
			valid = false
		}

		seen[cpu] = true
	}

	r.add("smp", e.KernelMode.SMP && valid, "SMP and valid online CPU inventory")
	r.add(
		"cpu_controller",
		e.Cgroup.Version == 2 && e.Cgroup.CPU && e.Cgroup.Max && e.Cgroup.Stat,
		"cgroup v2 CPU controller, cpu.max and cpu.stat",
	)
}

func milliCPU(v *string) (int64, error) {
	if v == nil {
		return 0, nil
	}

	q, e := resource.ParseQuantity(*v)

	maximum := resource.NewMilliQuantity(1<<40, resource.DecimalSI)
	if e != nil || q.Sign() < 0 || q.Cmp(*maximum) > 0 {
		return 0, errors.New("invalid CPU quantity")
	}

	n := q.MilliValue()
	if n < 0 || n > 1<<40 {
		return 0, errors.New("CPU quantity out of range")
	}

	return n, nil
}

func expectedWeight(m int64) uint64 {
	shares := uint64(2)
	if m > 0 {
		shares = uint64(m) * 1024 / 1000
		if shares < 2 {
			shares = 2
		}

		if shares > 262144 {
			shares = 262144
		}
	}

	return 1 + (shares-2)*9999/262142
}

func validGroupIdentity(g *group, key string, seen, paths, ids map[string]bool) bool {
	return g.Namespace != "" && g.Pod != "" && g.Container != "" && g.ID != "" &&
		!seen[key] && !paths[g.Path] && !ids[g.ID] &&
		strings.HasPrefix(g.Path, "/sys/fs/cgroup/") &&
		filepath.Clean(g.Path) == g.Path
}

func validGroupBasics(g *group, req, lim int64, reqErr, limErr error) bool {
	return reqErr == nil && limErr == nil && (g.Limit == nil || (lim > 0 && req <= lim)) &&
		g.Weight != nil && g.Period != nil && *g.Period >= 1000 && *g.Period <= 1_000_000
}

func validGroupAccounting(g *group) bool {
	return g.Usage != nil && g.Periods != nil && g.Throttled != nil
}

func validateGroupAllocation(g *group, req, lim int64) bool {
	valid := *g.Weight == expectedWeight(req) && *g.Throttled <= *g.Periods
	switch {
	case g.Limit == nil:
		valid = valid && g.Quota == nil
	case lim <= 0 || lim > 1<<40:
		valid = false
	default:
		quota := uint64(lim) * (*g.Period) / 1000
		if quota < 1000 {
			quota = 1000
		}

		valid = valid && g.Quota != nil && *g.Quota == quota
	}

	return valid
}

func groupGate(gs []group) result {
	r := result{Scope: "offline supplied observations", Passed: true, Checks: []check{}}
	if len(gs) == 0 || len(gs) > 10000 {
		r.add("inventory", false, "empty or excessive container inventory")
		return r
	}

	seen := map[string]bool{}
	paths := map[string]bool{}
	ids := map[string]bool{}

	for i := range gs {
		g := &gs[i]
		name := g.Namespace + "/" + g.Pod + "/" + g.Container
		key := name + "/" + g.ID
		valid := validGroupIdentity(g, key, seen, paths, ids)
		seen[key] = true
		paths[g.Path] = true
		ids[g.ID] = true
		req, reqErr := milliCPU(g.Request)
		lim, limErr := milliCPU(g.Limit)
		valid = valid && validGroupBasics(g, req, lim, reqErr, limErr)

		valid = valid && validGroupAccounting(g)
		if valid {
			valid = validateGroupAllocation(g, req, lim)
		}

		r.add(name, valid, "identity, CPU request weight, limit quota and cpu.stat")
	}

	return r
}

func evaluateObservation(kind string, raw []byte) (result, error) {
	switch kind {
	case "environment":
		var e environment
		if err := json.Unmarshal(raw, &e); err != nil {
			return result{}, err
		}

		return envGate(e), nil
	case "cgroups":
		var g []group
		if err := json.Unmarshal(raw, &g); err != nil {
			return result{}, err
		}

		return groupGate(g), nil
	default:
		return result{}, errors.New("invalid observation kind")
	}
}

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("cpu-phase1-gate", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	kind := f.String("kind", "", "environment or cgroups")

	input := f.String("input", "", "captured JSON")
	if err := f.Parse(args); err != nil {
		return err
	}

	if f.NArg() != 0 || *input == "" {
		return errors.New("provide --kind environment|cgroups and --input; live observation is unqualified")
	}

	raw, err := evidencefile.ReadJSON(*input, 4<<20)
	if err != nil {
		return err
	}

	res, err := evaluateObservation(*kind, raw)
	if err != nil {
		return err
	}

	if err := json.NewEncoder(out).Encode(res); err != nil {
		return err
	}

	if !res.Passed {
		return errors.New("observation gate failed")
	}

	return nil
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Println("Usage: cpu-phase1-gate --kind environment|cgroups --input observation.json")
			return
		}

		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
