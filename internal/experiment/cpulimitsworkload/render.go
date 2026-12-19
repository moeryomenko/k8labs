// Package cpulimitsworkload renders the frozen CPU-limits workload templates.
// Rendering is offline; callers are responsible for admission and execution.
package cpulimitsworkload

import (
	"crypto/sha1" // #nosec G505 -- Existing pod names use SHA-1 for deterministic shortening.
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/validation"
)

var (
	placeholder   = regexp.MustCompile(`__[A-Z][A-Z0-9_]*__`)
	resourceLine  = regexp.MustCompile(`(?m)^([ \t]*)__RESOURCES__:[ \t]*(?:\{\})?[ \t]*$`)
	normalizeName = regexp.MustCompile(`[^a-z0-9.-]+`)
)

// Render renders exactly one Pod from an existing, bounded multi-document template.
// CPU quantities must be positive. The returned manifest has not been admitted.
func Render(source []byte, workload, policy, node, runID, fitCPU, lowCPU string) ([]byte, error) {
	if len(source) == 0 || len(source) > 4<<20 {
		return nil, fmt.Errorf("invalid template size")
	}

	switch workload {
	case workloadCpuBound, "io-bound", "memory-bound", modeHybrid:
	default:
		return nil, fmt.Errorf("unknown workload %q", workload)
	}

	if err := validateResourceInputs(policy, node, runID, fitCPU, lowCPU); err != nil {
		return nil, err
	}

	resources, resourcesErr := resourcesForPolicy(policy, fitCPU, lowCPU)
	if resourcesErr != nil {
		return nil, resourcesErr
	}

	template, templateErr := selectWorkloadTemplate(source, workload)
	if templateErr != nil {
		return nil, templateErr
	}

	return substituteWorkloadTemplate(workload, policy, node, runID, resources, template)
}

func selectWorkloadTemplate(source []byte, workload string) (string, error) {
	docs := regexp.MustCompile(`(?m)^---\s*$`).Split(string(source), -1)

	template := ""
	if len(docs) == 1 {
		template = docs[0]
	} else {
		for _, doc := range docs {
			if strings.Contains(doc, "app.kubernetes.io/name: "+workload) {
				if template != "" {
					return "", fmt.Errorf("ambiguous workload template")
				}

				template = doc
			}
		}
	}

	if template == "" {
		return "", fmt.Errorf("missing workload template")
	}

	return template, nil
}

func resourcesForPolicy(policy, fitCPU, lowCPU string) (string, error) {
	resources := "resources: {}"

	switch policy {
	case "best-effort":
	case fitLabel:
		resources = cpuResources(fitCPU, fitCPU)
	case "request-low":
		resources = cpuResources("", tenthCPU)
	case "request-high":
		resources = cpuResources("", fitCPU)
	case "guaranteed-low":
		resources = cpuResources(lowCPU, lowCPU)
	case workloadBurstableLow:
		resources = cpuResources(lowCPU, tenthCPU)
	default:
		return "", fmt.Errorf("unknown policy %q", policy)
	}

	return resources, nil
}

func validateResourceInputs(policy, node, runID, fitCPU, lowCPU string) error {
	if len(validation.IsDNS1123Subdomain(node)) != 0 || len(validation.IsValidLabelValue(runID)) != 0 || runID == "" {
		return fmt.Errorf("invalid node or run ID")
	}

	quantities := make([]resource.Quantity, 0, 2)

	for _, q := range []string{fitCPU, lowCPU} {
		v, err := resource.ParseQuantity(q)
		if err != nil || v.Sign() <= 0 {
			return fmt.Errorf("invalid CPU quantity %q", q)
		}

		quantities = append(quantities, v)
	}

	if quantities[1].Cmp(quantities[0]) > 0 {
		return errors.New("low CPU exceeds fit CPU")
	}

	minimumRequest := resource.MustParse(tenthCPU)
	if policy == workloadBurstableLow && quantities[1].Cmp(minimumRequest) < 0 {
		return errors.New("burstable request exceeds CPU limit")
	}

	return nil
}

func substituteWorkloadTemplate(workload, policy, node, runID, resources, template string) ([]byte, error) {
	allowed := map[string]bool{
		namePlaceholder: true,
		valueNODE:       true,
		valueRUNID:      true,
		valueWORKLOAD:   true,
		"__RESOURCES__": true,
	}
	for _, p := range placeholder.FindAllString(template, -1) {
		if !allowed[p] {
			return nil, fmt.Errorf("unknown placeholder %s", p)
		}
	}

	for _, p := range []string{namePlaceholder, valueNODE, valueRUNID, valueWORKLOAD} {
		if strings.Count(template, p) != 1 {
			return nil, fmt.Errorf("invalid placeholder count for %s", p)
		}
	}

	matches := resourceLine.FindAllStringSubmatchIndex(template, -1)
	if len(matches) == 0 || len(matches) != strings.Count(template, "__RESOURCES__") {
		return nil, fmt.Errorf("invalid resources placeholder")
	}

	for i := len(matches) - 1; i >= 0; i-- {
		m := matches[i]
		indent := template[m[2]:m[3]]
		block := indent + strings.ReplaceAll(resources, "\n", "\n"+indent)
		template = template[:m[0]] + block + template[m[1]:]
	}

	name := podName(workload, policy, runID)
	if len(validation.IsDNS1123Subdomain(name)) != 0 {
		return nil, fmt.Errorf("invalid generated name")
	}

	for _, pair := range [][2]string{{namePlaceholder, name}, {valueNODE, node}, {valueRUNID, runID}, {valueWORKLOAD, workload}} {
		template = strings.Replace(template, pair[0], pair[1], 1)
	}

	return validateRenderedTemplate(template)
}

func validateRenderedTemplate(template string) ([]byte, error) {
	if placeholder.MatchString(template) {
		return nil, fmt.Errorf("unresolved placeholder")
	}

	var doc map[string]any

	dec := yaml.NewDecoder(strings.NewReader(template))
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("invalid YAML: %w", err)
	}

	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("template must contain one document")
	}

	if doc["apiVersion"] != "v1" || doc["kind"] != "Pod" {
		return nil, fmt.Errorf("template is not a Pod")
	}

	return []byte(template), nil
}

func podName(workload, policy, runID string) string {
	name := "cl-" + workload + "-" + policy + "-" + strings.Trim(
		normalizeName.ReplaceAllString(strings.ToLower(runID), "-"),
		"-",
	)
	if len(name) > 63 {
		h := sha1.Sum([]byte(name)) // #nosec G401 -- Preserve existing pod names; this is not authentication.
		name = fmt.Sprintf("%s-%x", name[:54], h[:4])
	}

	return name
}

func cpuResources(limit, request string) string {
	s := "resources:"
	if limit != "" {
		s += "\n  limits:\n    cpu: " + fmt.Sprintf("%q", limit)
	}

	if request != "" {
		s += "\n  requests:\n    cpu: " + fmt.Sprintf("%q", request)
	}

	return s
}
