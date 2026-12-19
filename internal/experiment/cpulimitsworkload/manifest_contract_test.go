package cpulimitsworkload

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestManifestTemplateContracts(t *testing.T) {
	raw, err := os.ReadFile("../../../research/cpu-limits/workloads/manifests.yaml")
	if err != nil {
		t.Fatal(err)
	}

	parts := strings.Split(strings.TrimSpace(string(raw)), "---\n")
	if len(parts) != 6 {
		t.Fatalf("templates: %d", len(parts))
	}

	seen := map[string]bool{}
	digest := regexp.MustCompile(`@sha256:[0-9a-f]{64}$`)

	for _, part := range parts {
		for _, marker := range []string{namePlaceholder, valueNODE, valueRUNID, valueWORKLOAD, "__RESOURCES__"} {
			n := strings.Count(part, marker)
			if n < 1 || marker != "__RESOURCES__" && n != 1 {
				t.Fatalf("%s occurs %d times", marker, n)
			}
		}

		var doc struct {
			Metadata struct {
				Name   string            `yaml:"name"`
				Labels map[string]string `yaml:"labels"`
			} `yaml:"metadata"`
			Spec struct {
				Containers []struct {
					Image       string         `yaml:"image"`
					Resources   map[string]any `yaml:"resources"`
					Placeholder map[string]any `yaml:"__RESOURCES__"`
				} `yaml:"containers"`
			} `yaml:"spec"`
		}
		if err = yaml.Unmarshal([]byte(part), &doc); err != nil {
			t.Fatal(err)
		}

		label := doc.Metadata.Labels["app.kubernetes.io/name"]
		if doc.Metadata.Name != namePlaceholder || label == "" || seen[label] {
			t.Fatalf("invalid template %q", label)
		}

		seen[label] = true

		for _, c := range doc.Spec.Containers {
			if !digest.MatchString(c.Image) || c.Resources != nil || c.Placeholder == nil || len(c.Placeholder) != 0 {
				t.Fatal("unpinned image or non-placeholder resources")
			}
		}
	}

	if strings.Contains(string(raw), "cpu: ") {
		t.Fatal("hardcoded CPU quantity")
	}
}
