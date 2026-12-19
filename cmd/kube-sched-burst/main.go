// kube-sched-burst is the historical kubectl-backed placement burst runner.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/placement"
)

type node struct {
	Metadata struct {
		Name   string            `json:"name"`
		Labels map[string]string `json:"labels"`
	} `json:"metadata"`
	Status struct {
		Allocatable map[string]string `json:"allocatable"`
	} `json:"status"`
}
type pod struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		Node       string `json:"nodeName"`
		Containers []struct {
			Resources struct {
				Requests map[string]string `json:"requests"`
			} `json:"resources"`
		} `json:"containers"`
	} `json:"spec"`
	Status struct {
		Conditions []struct {
			Type string `json:"type"`
			Time string `json:"lastTransitionTime"`
		} `json:"conditions"`
	} `json:"status"`
}
type cluster struct{ tool, kubeconfig string }

func (c cluster) call(ctx context.Context, input []byte, args ...string) ([]byte, error) {
	// #nosec G204 -- This historical adapter is used by tests with a fixture executable; live dispatch is disabled.
	cmd := exec.CommandContext(ctx, c.tool, append([]string{"--kubeconfig", c.kubeconfig}, args...)...)
	cmd.Stdin = bytes.NewReader(input)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("kubectl %s failed: %s: %w", strings.Join(args, " "), strings.TrimSpace(stderr.String()), err)
	}
	return out, nil
}

func cpu(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if strings.HasSuffix(s, "m") {
		return strconv.ParseInt(strings.TrimSuffix(s, "m"), 10, 64)
	}
	v, e := strconv.ParseInt(s, 10, 64)
	if e != nil {
		return 0, e
	}
	return v * 1000, nil
}

func memory(s string) (int64, error) {
	s = strings.TrimSpace(s)
	for _, v := range []struct {
		s string
		m int64
	}{{"Ki", 1}, {"Mi", 1024}, {"Gi", 1024 * 1024}} {
		if strings.HasSuffix(s, v.s) {
			n, e := strconv.ParseInt(strings.TrimSuffix(s, v.s), 10, 64)
			return n * v.m, e
		}
	}
	v, e := strconv.ParseInt(s, 10, 64)
	return v / 1024, e
}

func fit(nodes []node, pods []pod) (int, error) {
	usage := map[string][2]int64{}
	for _, p := range pods {
		if p.Spec.Node == "" {
			continue
		}
		u := usage[p.Spec.Node]
		for _, c := range p.Spec.Containers {
			if v := c.Resources.Requests["cpu"]; v != "" {
				n, e := cpu(v)
				if e != nil {
					return 0, e
				}
				u[0] += n
			}
			if v := c.Resources.Requests["memory"]; v != "" {
				n, e := memory(v)
				if e != nil {
					return 0, e
				}
				u[1] += n
			}
		}
		usage[p.Spec.Node] = u
	}
	return availableCapacity(nodes, usage)
}

func availableCapacity(nodes []node, usage map[string][2]int64) (int, error) {
	total := int64(0)
	for _, n := range nodes {
		c, e := cpu(n.Status.Allocatable["cpu"])
		if e != nil {
			return 0, e
		}
		m, e := memory(n.Status.Allocatable["memory"])
		if e != nil {
			return 0, e
		}
		u := usage[n.Metadata.Name]
		nfit := min((c-u[0])/500, (m-u[1])/(256*1024))
		if nfit > 0 {
			total += nfit
		}
	}
	if total > int64(math.MaxInt) {
		return 0, errors.New("capacity exceeds int")
	}
	return int(total), nil
}

func readList[T any](c cluster, ctx context.Context, args ...string) ([]T, error) {
	data, e := c.call(ctx, nil, args...)
	if e != nil {
		return nil, e
	}
	var result struct {
		Items []T `json:"items"`
	}
	if e := json.Unmarshal(data, &result); e != nil {
		return nil, e
	}
	return result.Items, nil
}

func manifest(block, index, maxSkew int, topology string) map[string]any {
	spec := map[string]any{
		"restartPolicy":                 "Never",
		"terminationGracePeriodSeconds": 0,
		"containers": []any{
			map[string]any{
				"name":      "probe",
				"image":     "docker.io/library/nginx:1.27.3-alpine",
				"command":   []string{"sleep", "600"},
				"resources": map[string]any{"requests": map[string]string{"cpu": "500m", "memory": "256Mi"}},
			},
		},
	}
	if topology != "" {
		spec["topologySpreadConstraints"] = []any{
			map[string]any{
				"maxSkew":           maxSkew,
				"topologyKey":       topology,
				"whenUnsatisfiable": "DoNotSchedule",
				"labelSelector":     map[string]any{"matchLabels": map[string]string{"app": "kube-sched-probe"}},
			},
		}
	}
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "Pod",
		"metadata": map[string]any{
			"name":   fmt.Sprintf("sched-probe-b%d-%d", block, index),
			"labels": map[string]string{"app": "kube-sched-probe"},
		},
		"spec": spec,
	}
}

type options struct {
	matrix, topology            string
	block, burst, timeout, skew int
}

// observe validates exact create UIDs and sustained capacity rejection. It does
// not claim a live operation is safe to dispatch or clean up.
func observe(
	created map[string]string,
	workers []string,
	events []placement.Observation,
	fitCount int,
) (placement.Result, error) {
	r, err := placement.WatchWithControlPlane(created, workers, events, true)
	if err != nil {
		return r, err
	}
	if r.Bound != fitCount || r.Rejected != 3 {
		return r, errors.New("capacity mismatch")
	}
	return r, nil
}

func observeTopology(
	created, zones map[string]string,
	events []placement.Observation,
	maxSkew int,
) (placement.Result, error) {
	workers := make([]string, 0, len(zones))
	domainSet := map[string]bool{}
	for worker, zone := range zones {
		if worker == "" || zone == "" {
			return placement.Result{}, errors.New("missing pre-existing topology label")
		}
		workers = append(workers, worker)
		domainSet[zone] = true
	}
	if len(workers) != 3 || len(domainSet) < 2 {
		return placement.Result{}, errors.New("topology requires three labelled workers and multiple domains")
	}
	return summarizeDomains(created, zones, events, maxSkew, workers, domainSet)
}

func summarizeDomains(
	created, zones map[string]string,
	events []placement.Observation,
	maxSkew int,
	workers []string,
	domainSet map[string]bool,
) (placement.Result, error) {
	domains := make([]string, 0, len(domainSet))
	for domain := range domainSet {
		domains = append(domains, domain)
	}
	r, err := placement.Watch(created, workers, events, false)
	if err != nil {
		return r, err
	}
	if r.Bound != len(created) || r.Rejected != 0 {
		return r, errors.New("topology pods unresolved")
	}
	for _, event := range events {
		counts := map[string]int{}
		for _, pod := range event.Pods {
			if _, ok := created[pod.Metadata.Name]; ok {
				counts[zones[pod.Spec.Node]]++
			}
		}
		if err := placement.CheckTopology(domains, counts, maxSkew); err != nil {
			return r, err
		}
	}
	return r, nil
}

func candidate(
	created map[string]string,
	workers []string,
	zones map[string]string,
	pods []placement.Pod,
	fitCount, maxSkew int,
) (bool, error) {
	seen := map[string]bool{}
	for _, p := range pods {
		uid, ok := created[p.Metadata.Name]
		if !ok {
			continue
		}
		if p.Metadata.UID != uid || seen[uid] {
			return false, errors.New("managed UID changed or duplicated")
		}
		seen[uid] = true
	}
	if len(seen) != len(created) {
		return false, nil
	}
	// This probes only whether one snapshot could begin a stability window;
	// the real window below must still contain independently sampled snapshots.
	var probe []placement.Observation
	for i := 0; i <= 10; i++ {
		probe = append(probe, placement.Observation{At: time.Duration(i) * time.Second, Pods: pods})
	}
	var err error
	if zones == nil {
		_, err = observe(created, workers, probe, fitCount)
	} else {
		_, err = observeTopology(created, zones, probe, maxSkew)
	}
	return err == nil, nil
}

// run is retained for isolated fake-client tests only. Live dispatch remains
// disabled until a namespace owner, cleanup and fencing protocol are wired.
func run(ctx context.Context, c cluster, o options, stdout io.Writer) error {
	if o.matrix != "least-allocated" && o.matrix != "most-allocated" && o.matrix != "topology-spread" {
		return errors.New("unsupported placement profile")
	}
	if o.block <= 0 || o.timeout <= 10 {
		return errors.New("invalid block or observation deadline")
	}
	nodes, err := readList[node](c, ctx, "get", "nodes", "-o", "json")
	if err != nil {
		return err
	}
	var workers []node
	controls := 0
	for _, n := range nodes {
		if _, ok := n.Metadata.Labels["node-role.kubernetes.io/control-plane"]; ok {
			controls++
		} else {
			workers = append(workers, n)
		}
	}
	if len(workers) != 3 || controls != 1 {
		return errors.New("expected three workers and one control plane")
	}
	var zones map[string]string
	count, total := o.burst, o.burst
	if o.matrix == "topology-spread" {
		if o.topology == "" || o.skew < 1 || o.burst < 1 {
			return errors.New("invalid topology settings")
		}
		zones = map[string]string{}
		for _, w := range workers {
			if w.Metadata.Labels[o.topology] == "" {
				return errors.New("missing pre-existing topology label")
			}
			zones[w.Metadata.Name] = w.Metadata.Labels[o.topology]
		}
		domains := map[string]bool{}
		for _, zone := range zones {
			domains[zone] = true
		}
		if len(domains) < 2 {
			return errors.New("insufficient topology domains")
		}
	} else {
		pods, err := readList[pod](c, ctx, "get", "pods", "-A", "--field-selector=status.phase!=Succeeded,status.phase!=Failed", "-o", "json")
		if err != nil {
			return err
		}
		count, err = fit(workers, pods)
		if err != nil {
			return err
		}
		total = count + 3
	}
	created := map[string]string{}
	names := make([]string, 0, total)
	var workerNames []string
	for _, w := range workers {
		workerNames = append(workerNames, w.Metadata.Name)
	}
	for i := 0; i < total; i++ {
		topology := ""
		if zones != nil {
			topology = o.topology
		}
		p := manifest(o.block, i, o.skew, topology)
		name := p["metadata"].(map[string]any)["name"].(string)
		data, err := json.Marshal(p)
		if err != nil {
			return err
		}
		raw, err := c.call(ctx, data, "create", "-f", "-", "-o", "json")
		if err != nil {
			return err
		}
		var response placement.Pod
		if err := json.Unmarshal(raw, &response); err != nil {
			return err
		}
		if response.Metadata.Name != name || response.Metadata.UID == "" {
			return errors.New("create response missing identity")
		}
		for _, uid := range created {
			if uid == response.Metadata.UID {
				return errors.New("duplicate create UID")
			}
		}
		created[name] = response.Metadata.UID
		names = append(names, name)
	}
	deadline := time.Now().Add(time.Duration(o.timeout) * time.Second)
	var events []placement.Observation
	var started time.Time
	for {
		observed, err := readList[placement.Pod](c, ctx, "get", "pods", "-l", "app=kube-sched-probe", "-o", "json")
		if err != nil {
			return err
		}
		now := time.Now()
		ready, err := candidate(created, workerNames, zones, observed, count, o.skew)
		if err != nil {
			return err
		}
		if !ready {
			started = time.Time{}
			events = nil
		} else {
			if started.IsZero() {
				started = now
			}
			events = append(events, placement.Observation{At: now.Sub(started), Pods: observed})
		}
		if ready && now.Sub(started) >= 10*time.Second {
			var result placement.Result
			var err error
			if zones == nil {
				result, err = observe(created, workerNames, events, count)
			} else {
				result, err = observeTopology(created, zones, events, o.skew)
			}
			if err == nil {
				byUID := map[string]placement.Latency{}
				for _, l := range result.Latencies {
					byUID[l.UID] = l
				}
				var b bytes.Buffer
				for i, name := range names {
					l, ok := byUID[created[name]]
					if ok {
						fmt.Fprintf(&b, "%d,%s,%s,%.3f,0,%d\n", o.block, o.matrix, name, float64(l.Milliseconds), boolInt(i < count))
					} else {
						fmt.Fprintf(&b, "%d,%s,%s,0.000,1,%d\n", o.block, o.matrix, name, boolInt(i >= count))
					}
				}
				_, err = stdout.Write(b.Bytes())
				return err
			}
			started = time.Time{}
			events = nil
		}
		if !now.Before(deadline) {
			return errors.New("placement burst unresolved before deadline")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func replay(r io.Reader, w io.Writer) error {
	var evidence struct {
		Mode    string                  `json:"mode"`
		Created map[string]string       `json:"created"`
		Workers []string                `json:"workers"`
		Zones   map[string]string       `json:"zones"`
		Events  []placement.Observation `json:"events"`
		Fit     int                     `json:"fit"`
		MaxSkew int                     `json:"max_skew"`
	}
	d := json.NewDecoder(io.LimitReader(r, 16<<20))
	d.DisallowUnknownFields()
	if err := d.Decode(&evidence); err != nil {
		return err
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return errors.New("extra or invalid replay data")
	}
	var result placement.Result
	var err error
	switch evidence.Mode {
	case "capacity":
		result, err = observe(evidence.Created, evidence.Workers, evidence.Events, evidence.Fit)
	case "topology":
		result, err = observeTopology(evidence.Created, evidence.Zones, evidence.Events, evidence.MaxSkew)
	default:
		return errors.New("unknown replay mode")
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(w).Encode(result)
}

func main() {
	replayPath := flag.String("replay", "", "offline observation JSON")
	matrix := flag.String("matrix", "", "")
	block := flag.Int("block", 0, "")
	burst := flag.Int("burst", 0, "")
	timeout := flag.Int("timeout", 0, "")
	topology := flag.String("topology-key", "", "")
	skew := flag.Int("max-skew", 0, "")
	kube := flag.String("kubeconfig", "", "")
	flag.Parse()
	if *replayPath != "" {
		f, err := os.Open(*replayPath)
		if err == nil {
			err = errors.Join(replay(f, os.Stdout), f.Close())
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if *matrix == "" || *block <= 0 || *burst <= 0 || *timeout <= 0 || *topology == "" || *skew <= 0 ||
		!filepath.IsAbs(*kube) {
		fmt.Fprintln(os.Stderr, "invalid burst arguments: explicit absolute kubeconfig required")
		os.Exit(2)
	}
	fmt.Fprintln(os.Stderr, "live burst dispatch unavailable: ownership and cleanup are not qualified")
	os.Exit(1)
}
