package lockfile

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestOperationalLockValidation(t *testing.T) {
	raw, err := os.ReadFile("../../versions.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}

	if err = Validate(raw); err != nil {
		t.Fatal(err)
	}

	canonical, err := Canonical(raw)
	if err != nil {
		t.Fatal(err)
	}

	var lock map[string]any
	if err := json.Unmarshal(canonical, &lock); err != nil {
		t.Fatal(err)
	}

	if lock["schema_version"] != float64(2) || lock["images"].(map[string]any)["policy"] != "digest-only" {
		t.Fatal("unexpected lock schema or image policy")
	}

	if !strings.Contains(string(canonical), `"version":"v1.37.0"`) ||
		!strings.Contains(string(canonical), `"node_image":"kindest/node:v1.37.0@sha256:`) {
		t.Fatal("missing locked Kind or Kubernetes version")
	}

	images := map[string]bool{}

	for _, value := range lock["oci_images"].([]any) {
		item := value.(map[string]any)

		images[item["id"].(string)] = true
		if !strings.Contains(item["reference"].(string), "@sha256:") || item["platform"] != "linux/amd64" {
			t.Fatal("unlocked image")
		}
	}

	if !images["kind-node"] || !images["cluster-api-hypervisor"] {
		t.Fatal("required images absent")
	}

	gotDigest, err := Digest(raw)
	if err != nil || gotDigest != "0f5c97b454c9570302637425f0c5b8c125fc704e6ef8ea8a27ef4d971fe8c360" {
		t.Fatalf("canonical lock digest %s: %v", gotDigest, err)
	}

	cases := map[string]func(map[string]any){
		"schema":          func(m map[string]any) { m["schema_version"] = 1 },
		"mutable":         func(m map[string]any) { m["cilium"].(map[string]any)[versionKey] = "latest" },
		"unlocked image":  func(m map[string]any) { m["kind"].(map[string]any)["node_image"] = "image:tag" },
		"bad provider":    func(m map[string]any) { m["cluster_api_hypervisor"].(map[string]any)["commit"] = "abc" },
		"unsafe artifact": func(m map[string]any) { m["artifacts"].([]any)[0].(map[string]any)["cache_path"] = "a/../escape" },
		"bad sha":         func(m map[string]any) { m["artifacts"].([]any)[0].(map[string]any)["sha256"] = "wrong" },
		"insecure url":    func(m map[string]any) { m["artifacts"].([]any)[0].(map[string]any)["url"] = "http://example.test/a" },
		"duplicate ID": func(m map[string]any) {
			a := m["artifacts"].([]any)

			v := map[string]any{}
			for k, x := range a[0].(map[string]any) {
				v[k] = x
			}

			v["cache_path"] = "different"
			m["artifacts"] = append(a, v)
		},
		"minor mismatch": func(m map[string]any) {
			m["kubernetes_upgrade_matrix"].([]any)[0].(map[string]any)["cri_o"] = "v1.99.0"
		},
		"missing stage": func(m map[string]any) {
			a := m["kubernetes_upgrade_matrix"].([]any)
			m["kubernetes_upgrade_matrix"] = append(a[:1], a[2:]...)
		},
	}
	cases["provider URL"] = func(m map[string]any) {
		m["cluster_api_hypervisor"].(map[string]any)["source"].(map[string]any)["url"] = "http://example.test/a"
	}
	cases["provider digest"] = func(m map[string]any) {
		m["cluster_api_hypervisor"].(map[string]any)["source"].(map[string]any)["sha256"] = "bad"
	}

	cases["minor overflow"] = func(m map[string]any) {
		stage := m["kubernetes_upgrade_matrix"].([]any)[0].(map[string]any)
		stage[kubernetesLabel] = "v1.999999999999999999999999.0"
		stage["cri_o"] = "v1.999999999999999999999999.0"
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			var v map[string]any
			if err := json.Unmarshal(canonical, &v); err != nil {
				t.Fatal(err)
			}

			change(v)

			data, _ := json.Marshal(v)
			if err := Validate(data); err == nil {
				t.Fatal("accepted invalid lock")
			}
		})
	}

	if err = Validate([]byte(strings.Repeat("x", 3))); err == nil {
		t.Fatal("accepted non-mapping")
	}
}
