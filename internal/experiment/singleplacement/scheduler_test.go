package singleplacement

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"sigs.k8s.io/yaml"
)

func TestSchedulerProfilesMatchCheckedInYAML(t *testing.T) {
	config := schedulerConfiguration("/explicit/kubeconfig")
	profiles := config["profiles"].([]any)

	for i, name := range []string{"least-allocated", "most-allocated"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "..", "research", "kube-sched", "profiles", name+".yaml"))
		if err != nil {
			t.Fatal(err)
		}

		var source struct {
			Profiles []map[string]any `json:"profiles"`
		}
		if err = yaml.Unmarshal(raw, &source); err != nil || len(source.Profiles) != 1 {
			t.Fatalf("profile: %v", err)
		}

		if i == 0 {
			source.Profiles[0]["schedulerName"] = LeastScheduler
		} else {
			source.Profiles[0]["schedulerName"] = MostScheduler
		}

		gotBytes, err := json.Marshal(profiles[i])
		if err != nil {
			t.Fatal(err)
		}

		var got map[string]any
		if err = json.Unmarshal(gotBytes, &got); err != nil {
			t.Fatal(err)
		}

		if !reflect.DeepEqual(got, source.Profiles[0]) {
			t.Fatalf("%s profile drift: %v != %v", name, got, source.Profiles[0])
		}
	}
}
