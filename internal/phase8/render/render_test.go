package render

import (
	"os"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func fixtureValues() map[string]string {
	return map[string]string{
		"CELL":                "cpu-500m-balanced",
		"MIX":                 "balanced",
		"CPU_ITERATIONS":      "20000",
		"POSTGRES_POOL_SIZE":  "16",
		"REDIS_POOL_SIZE":     "16",
		"TRACE_SAMPLE_RATIO":  "0.1",
		"CPU_REQUEST":         "250m",
		"CPU_LIMIT":           "500m",
		"SIDECAR_CPU_REQUEST": "50m",
		"SIDECAR_CPU_LIMIT":   "100m",
	}
}

func TestRenderWorkloadTemplateAndRejectInvalidInputs(t *testing.T) {
	template, err := os.ReadFile("../../../research/cpu-limits/phase8/manifests/workload-template.yaml")
	if err != nil {
		t.Fatal(err)
	}

	values := fixtureValues()

	output, err := Render(template, values)
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(string(output), "{{") {
		t.Fatal("unexpanded placeholder")
	}

	var deployment struct {
		Kind string `yaml:"kind"`
		Spec struct {
			Selector struct {
				MatchLabels map[string]string `yaml:"matchLabels"`
			} `yaml:"selector"`
			Template struct {
				Spec struct {
					Containers []struct {
						Name      string `yaml:"name"`
						Resources struct {
							Requests map[string]string `yaml:"requests"`
							Limits   map[string]string `yaml:"limits"`
						} `yaml:"resources"`
					} `yaml:"containers"`
				} `yaml:"spec"`
			} `yaml:"template"`
		} `yaml:"spec"`
	}

	decoder := yaml.NewDecoder(strings.NewReader(string(output)))
	if err := decoder.Decode(&deployment); err != nil {
		t.Fatal(err)
	}

	if deployment.Kind != "Deployment" ||
		deployment.Spec.Selector.MatchLabels["cpu-limit-autoscale/cell"] != values["CELL"] ||
		len(deployment.Spec.Template.Spec.Containers) != 2 {
		t.Fatal("invalid deployment identity")
	}

	app := deployment.Spec.Template.Spec.Containers[0]
	if app.Name != "app" || app.Resources.Requests["cpu"] != "250m" || app.Resources.Limits["cpu"] != "500m" ||
		deployment.Spec.Template.Spec.Containers[1].Name != "sidecar" {
		t.Fatal("invalid resource policy")
	}

	var service struct {
		Kind string `yaml:"kind"`
	}
	if err := decoder.Decode(&service); err != nil || service.Kind != "Service" {
		t.Fatal("missing service", err)
	}

	for _, change := range []func(map[string]string){func(v map[string]string) { v["CPU_REQUEST"] = "1000m" }, func(v map[string]string) { v["SIDECAR_CPU_REQUEST"] = "200m" }, func(v map[string]string) { v["MIX"] = "overnight" }, func(v map[string]string) { delete(v, "CPU_LIMIT") }, func(v map[string]string) { v["EXTRA"] = "x" }} {
		v := fixtureValues()
		change(v)

		if _, err := Render(template, v); err == nil {
			t.Fatal("accepted invalid values")
		}
	}

	if _, err := Render(append(template, []byte("{{UNEXPECTED}}")...), values); err == nil {
		t.Fatal("accepted unknown template placeholder")
	}
}

func TestMillicores(t *testing.T) {
	for value, want := range map[string]int64{"750m": 750, "2": 2000, "2m": 2} {
		got, err := Millicores(value)
		if err != nil || got != want {
			t.Fatalf("%s: %d %v", value, got, err)
		}
	}

	for _, value := range []string{"0.5", "500M", "0500m", "m", "9999999999999999999999999"} {
		if _, err := Millicores(value); err == nil {
			t.Fatalf("accepted %q", value)
		}
	}
}
