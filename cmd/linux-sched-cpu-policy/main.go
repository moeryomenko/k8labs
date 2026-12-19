// linux-sched-cpu-policy renders the historical workload CPU limit template.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"go.yaml.in/yaml/v3"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

func render(src, policy, limit string) (string, error) {
	if err := validateRenderArgs(policy, limit); err != nil {
		return "", err
	}

	dec := yaml.NewDecoder(strings.NewReader(src))

	var output bytes.Buffer

	enc := yaml.NewEncoder(&output)

	containers, err := encodeDocuments(dec, enc, policy, limit)
	if err != nil {
		return "", err
	}

	if containers == 0 {
		return "", fmt.Errorf("no containers")
	}

	if err := enc.Close(); err != nil {
		return "", err
	}

	if strings.Contains(output.String(), "__CPU_LIMIT__") {
		return "", fmt.Errorf("unresolved CPU limit placeholder")
	}

	return output.String(), nil
}

func validateRenderArgs(policy, limit string) error {
	if policy != modeLimited && policy != "unlimited" {
		return fmt.Errorf("unknown policy %q", policy)
	}

	if policy == modeLimited {
		q, err := resource.ParseQuantity(limit)
		if err != nil || q.Sign() <= 0 {
			return fmt.Errorf("invalid CPU limit %q", limit)
		}
	}

	return nil
}

func encodeDocuments(dec *yaml.Decoder, enc *yaml.Encoder, policy, limit string) (int, error) {
	containers := 0

	for {
		var doc yaml.Node
		if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return 0, err
		}

		n, err := renderDocument(&doc, policy, limit)
		if err != nil {
			return 0, err
		}

		containers += n

		if err := enc.Encode(&doc); err != nil {
			return 0, err
		}
	}

	return containers, nil
}

func renderDocument(doc *yaml.Node, policy, limit string) (int, error) {
	if len(doc.Content) != 1 {
		return 0, fmt.Errorf("invalid document")
	}

	root := doc.Content[0]

	kind, err := member(root, "kind")
	if err != nil || kind.Kind != yaml.ScalarNode {
		return 0, fmt.Errorf("missing kind")
	}

	switch kind.Value {
	case "Pod":
		return renderPod(root, policy, limit)
	case "Service":
		return 0, nil
	default:
		return 0, fmt.Errorf("unsupported kind %q", kind.Value)
	}
}

func renderPod(root *yaml.Node, policy, limit string) (int, error) {
	spec, e := member(root, "spec")
	if e != nil {
		return 0, e
	}

	list, e := member(spec, "containers")
	if e != nil || list.Kind != yaml.SequenceNode || len(list.Content) == 0 {
		return 0, fmt.Errorf("missing containers")
	}

	for _, c := range list.Content {
		if e := renderContainer(c, policy, limit); e != nil {
			return 0, e
		}
	}

	return len(list.Content), nil
}

func renderContainer(c *yaml.Node, policy, limit string) error {
	resources, e := member(c, "resources")
	if e != nil {
		return e
	}

	requests, e := member(resources, "requests")
	if e != nil {
		return e
	}

	if _, e = member(requests, "cpu"); e != nil {
		return e
	}

	limits, e := member(resources, "limits")
	if e != nil || limits.Kind != yaml.MappingNode {
		return fmt.Errorf("missing limits mapping")
	}

	cpuIndex, err := findCPULimit(limits)
	if err != nil {
		return err
	}

	if err := checkCPUTemplate(limits, cpuIndex); err != nil {
		return err
	}

	applyCPUPolicy(limits, cpuIndex, policy, limit)

	return nil
}

func findCPULimit(limits *yaml.Node) (int, error) {
	cpuIndex := -1

	for i := 0; i < len(limits.Content); i += 2 {
		if limits.Content[i].Value == "cpu" {
			if cpuIndex >= 0 {
				return 0, fmt.Errorf("duplicate cpu limit")
			}

			cpuIndex = i
		}
	}

	return cpuIndex, nil
}

func checkCPUTemplate(limits *yaml.Node, cpuIndex int) error {
	if cpuIndex < 0 {
		return nil
	}

	value := limits.Content[cpuIndex+1]
	if value.Kind != yaml.ScalarNode || value.Value != "__CPU_LIMIT__" {
		return fmt.Errorf("unexpected CPU limit template")
	}

	return nil
}

func applyCPUPolicy(limits *yaml.Node, cpuIndex int, policy, limit string) {
	if policy == "unlimited" && cpuIndex >= 0 {
		limits.Content = append(limits.Content[:cpuIndex], limits.Content[cpuIndex+2:]...)
	}

	if policy == modeLimited {
		if cpuIndex < 0 {
			limits.Content = append(
				limits.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "cpu"},
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: limit},
			)
		} else {
			limits.Content[cpuIndex+1].Value = limit
		}
	}
}

func member(n *yaml.Node, key string) (*yaml.Node, error) {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("expected mapping for %s", key)
	}

	var found *yaml.Node

	for i := 0; i < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			if found != nil {
				return nil, fmt.Errorf("duplicate %s", key)
			}

			found = n.Content[i+1]
		}
	}

	if found == nil {
		return nil, fmt.Errorf("missing %s", key)
	}

	return found, nil
}

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("linux-sched-cpu-policy", flag.ContinueOnError)
	manifest := f.String("manifest", "", "input manifest")
	policy := f.String("policy", modeLimited, "limited or unlimited")
	limit := f.String("cpu-limit", "500m", "CPU limit")

	output := f.String("output", "", "output file (default stdout)")
	if err := f.Parse(args); err != nil {
		return err
	}

	if *manifest == "" || f.NArg() != 0 {
		return fmt.Errorf("a manifest is required")
	}

	data, err := evidencefile.Read(*manifest, 4<<20)
	if err != nil {
		return err
	}

	result, err := render(string(data), *policy, *limit)
	if err != nil {
		return err
	}

	if *output != "" {
		return evidencefile.Publish(*output, []byte(result), *manifest)
	}

	_, err = io.WriteString(out, result)

	return err
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
