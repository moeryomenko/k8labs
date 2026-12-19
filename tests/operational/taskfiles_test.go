package operational

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestTaskfileShellCompatibility(t *testing.T) {
	root := repositoryRoot(t)
	invalid := regexp.MustCompile(`(?m)^\s*set\s+-[A-Za-z]*E|set\s+-o\s+errtrace`)

	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if entry.IsDir() {
			switch entry.Name() {
			case ".git", ".venv", "node_modules":
				return filepath.SkipDir
			}

			return nil
		}

		if !strings.HasPrefix(entry.Name(), "Taskfile") || !strings.HasSuffix(entry.Name(), ".yml") {
			return nil
		}

		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		if invalid.Match(data) {
			t.Errorf("%s enables unsupported errtrace", path)
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestResearchSeriesContracts(t *testing.T) {
	root := repositoryRoot(t)
	series := []string{"linux-sched", "kube-sched", "sched-core-modes"}

	var aggregator struct {
		Includes map[string]struct {
			Flatten bool `yaml:"flatten"`
		} `yaml:"includes"`
	}
	if err := yaml.Unmarshal(readInput(t, "research/Taskfile.yml"), &aggregator); err != nil {
		t.Fatal(err)
	}

	for _, name := range series {
		t.Run(name, func(t *testing.T) {
			if !aggregator.Includes[name].Flatten {
				t.Fatal("series is not included with flatten")
			}

			raw := readInput(t, filepath.Join("research", name, "Taskfile.yml"))

			var taskfile struct {
				Tasks map[string]any `yaml:"tasks"`
			}
			if err := yaml.Unmarshal(raw, &taskfile); err != nil {
				t.Fatal(err)
			}

			if len(taskfile.Tasks) == 0 {
				t.Fatal("series has no tasks")
			}

			for task := range taskfile.Tasks {
				if !strings.HasPrefix(task, name+"-") || strings.Contains(task, "cpu-sched") {
					t.Errorf("invalid task %s", task)
				}
			}

			for _, other := range series {
				if name != other && strings.Contains(string(raw), other+"-") {
					t.Errorf("references %s tasks", other)
				}
			}
		})
	}

	if _, err := os.Stat(filepath.Join(root, "research", "cpu-sched")); !os.IsNotExist(err) {
		t.Fatal("retired research series exists or cannot be checked")
	}

	skipped := map[string]bool{".git": true, "build": true, "__pycache__": true, ".venv": true, "node_modules": true}

	err := filepath.WalkDir(filepath.Join(root, "research"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if entry.IsDir() && skipped[entry.Name()] {
			return filepath.SkipDir
		}

		if !entry.Type().IsRegular() {
			return nil
		}

		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		if strings.Contains(string(raw), "cpu-sched") {
			t.Errorf("retired series reference in %s", path)
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
