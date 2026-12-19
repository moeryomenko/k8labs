// cpu-phase2-plan validates selected historical workload manifests offline.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	core "k8s.io/api/core/v1"
	"sigs.k8s.io/yaml"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

func availableWorkloads() []string {
	return []string{
		"cpu-bound-besteffort",
		workloadCpuBoundBurstable,
		"cpu-bound-guaranteed",
		"hybrid-burstable",
		"io-bound-guaranteed",
		"memory-bound-guaranteed",
	}
}

type workload struct {
	Name           string            `json:"name"`
	Namespace      string            `json:"namespace"`
	Type           string            `json:"workload_type"`
	QoS            string            `json:"declared_qos"`
	Container      string            `json:"container"`
	Image          string            `json:"image"`
	Command        []string          `json:"command"`
	Requests       map[string]string `json:"requests"`
	Limits         map[string]string `json:"limits"`
	NodeSelector   map[string]string `json:"node_selector"`
	ManifestSHA256 string            `json:"manifest_sha256"`
}
type list []string

func (l *list) String() string { return strings.Join(*l, ",") }
func (l *list) Set(v string) error {
	if v == "" || len(*l) >= 6 {
		return errors.New("invalid workload selection")
	}

	*l = append(*l, v)

	return nil
}

func validWorkloadPod(p *core.Pod, name string) bool {
	return p.APIVersion == "v1" && p.Kind == "Pod" && p.Name == name && p.Namespace == "cpu-limits-research" &&
		len(p.Spec.Containers) == 1 &&
		len(p.Spec.InitContainers) == 0 &&
		len(p.Spec.EphemeralContainers) == 0 &&
		p.Labels["workload-type"] != "" &&
		p.Labels["qos-class"] != ""
}

func planManifest(root, name string) (workload, error) {
	raw, err := evidencefile.ReadBeneath(root, name+".yaml", 1<<20)
	if err != nil {
		return workload{}, err
	}

	data, err := yaml.YAMLToJSONStrict(raw)
	if err != nil {
		return workload{}, err
	}

	var p core.Pod
	if err := json.Unmarshal(data, &p); err != nil {
		return workload{}, err
	}

	if !validWorkloadPod(&p, name) {
		return workload{}, fmt.Errorf("invalid workload manifest %s", name)
	}

	w, err := validateWorkloadContainer(&p)
	if err != nil {
		return workload{}, err
	}

	sum := sha256.Sum256(raw)
	w.ManifestSHA256 = hex.EncodeToString(sum[:])

	return w, nil
}

func plan(root string, names []string) ([]workload, error) {
	if len(names) == 0 {
		names = append([]string(nil), availableWorkloads()...)
	}

	allowed := map[string]bool{}
	for _, n := range availableWorkloads() {
		allowed[n] = true
	}

	seen := map[string]bool{}

	out := make([]workload, 0, len(names))
	for _, name := range names {
		if !allowed[name] || seen[name] {
			return nil, fmt.Errorf("invalid or duplicate workload %q", name)
		}

		seen[name] = true

		w, err := planManifest(root, name)
		if err != nil {
			return nil, err
		}

		out = append(out, w)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })

	return out, nil
}

func validateWorkloadContainer(p *core.Pod) (workload, error) {
	c := p.Spec.Containers[0]
	if c.Name == "" || c.Image == "" || len(c.Command) == 0 {
		return workload{}, errors.New("missing workload details")
	}

	w := workload{
		Name:         p.Name,
		Namespace:    p.Namespace,
		Type:         p.Labels["workload-type"],
		QoS:          p.Labels["qos-class"],
		Container:    c.Name,
		Image:        c.Image,
		Command:      append(append([]string{}, c.Command...), c.Args...),
		Requests:     map[string]string{},
		Limits:       map[string]string{},
		NodeSelector: p.Spec.NodeSelector,
	}
	for k, v := range c.Resources.Requests {
		w.Requests[string(k)] = v.String()
	}

	for k, v := range c.Resources.Limits {
		w.Limits[string(k)] = v.String()
	}

	return w, nil
}

func run(args []string, out io.Writer) error {
	if len(args) > 0 && args[0] == "replay" {
		return replay(args[1:], out)
	}

	if len(args) > 0 && args[0] == "retry" {
		return retry(args[1:], out)
	}

	f := flag.NewFlagSet("cpu-phase2-plan", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	root := f.String("manifest-dir", "research/cpu-limits/phase2/workloads", "")

	var names list
	f.Var(&names, "workload", "historical workload name (repeatable)")

	if err := f.Parse(args); err != nil {
		return err
	}

	if f.NArg() != 0 || *root == "" {
		return errors.New("provide --workload names and optional --manifest-dir")
	}

	items, err := plan(*root, names)
	if err != nil {
		return err
	}

	return json.NewEncoder(out).
		Encode(map[string]any{"scope": "offline plan", "live_dispatch_available": false, "required_before_execution": []string{"explicit ownership and target identity", "pinned workload image", "verified cleanup and evidence fencing"}, "workloads": items})
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Println("Usage: cpu-phase2-plan [--manifest-dir DIR] [--workload NAME ...] | replay OPTIONS | retry OPTIONS")
			return
		}

		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
