package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/types"

	"github.com/moeryomenko/k8labs/internal/experiment/placement"
	"github.com/moeryomenko/k8labs/internal/experiment/preflight"
	qual "github.com/moeryomenko/k8labs/internal/experiment/singleplacement"
)

func uid(n int) string { return fmt.Sprintf("00000000-0000-0000-0000-%012d", n) }
func writeJSON(t *testing.T, dir, path string, v any) {
	t.Helper()

	raw, e := json.Marshal(v)
	if e != nil {
		t.Fatal(e)
	}

	if e = os.WriteFile(filepath.Join(dir, path), append(raw, '\n'), 0o600); e != nil {
		t.Fatal(e)
	}
}

func checksum(t *testing.T, dir string) {
	t.Helper()

	var out strings.Builder

	for _, p := range artifactPaths() {
		raw, e := os.ReadFile(filepath.Join(dir, p))
		if e != nil {
			t.Fatal(e)
		}

		sum := sha256.Sum256(raw)
		fmt.Fprintf(&out, "%x  %s\n", sum, p)
	}

	if e := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(out.String()), 0o600); e != nil {
		t.Fatal(e)
	}
}

func fixture(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	for _, p := range []string{leastLabel, mostLabel} {
		if e := os.Mkdir(filepath.Join(dir, p), 0o700); e != nil {
			t.Fatal(e)
		}
	}

	boot := uid(1)
	names := []string{"k8labs-single-worker", "k8labs-single-worker2", "k8labs-single-worker3"}
	b := binding{
		Format:       "k8labs.single-placement-binding/v1",
		Protocol:     "k8labs.disposable-kind-dynamic-cpu/v1",
		ClusterUID:   uid(2),
		Namespace:    "k8labs-qualification-" + boot[:8],
		NamespaceUID: uid(3),
		RunID:        "k8labs-" + boot,
		OwnerID:      "disposable-" + boot,
		Control:      preflight.WorkerRef{Name: "k8labs-single-control-plane", UID: types.UID(uid(4))},
		Boots:        map[string]string{},
		CPU:          500,
		Memory:       qual.MemoryBytes,
		Image:        qual.PauseImage,
		Scheduler:    qual.SchedulerDigest,
	}
	b.Default.UID = uid(5)

	b.Default.SpecDigest = strings.Repeat("a", 64)
	for i, n := range names {
		b.Workers = append(b.Workers, preflight.WorkerRef{Name: n, UID: types.UID(uid(6 + i))})
		b.Boots[n] = boot
		b.Capacity = append(
			b.Capacity,
			preflight.SlotEvidence{Worker: n, CPUMillicores: 2000, MemoryBytes: 4 << 30, PodSlots: 100, ConservativeSlots: 4},
		)
	}

	writeJSON(t, dir, "binding.json", b)

	raw, err := os.ReadFile(filepath.Join(dir, "binding.json"))
	if err != nil {
		t.Fatal(err)
	}

	hash := sha256.Sum256(raw)
	writeJSON(
		t,
		dir,
		"result.json",
		qual.Summary{
			Format:                    "k8labs.single-placement-qualification/v1",
			Protocol:                  b.Protocol,
			BindingSHA256:             fmt.Sprintf("%x", hash),
			ClusterUID:                types.UID(b.ClusterUID),
			NamespaceUID:              types.UID(b.NamespaceUID),
			CPUMillicores:             b.CPU,
			MemoryBytes:               b.Memory,
			Profiles:                  []string{leastLabel, mostLabel},
			Bound:                     12,
			Rejected:                  3,
			Ready:                     12,
			CleanupVerified:           true,
			DefaultSchedulerUnchanged: true,
			ExternalSchedulerStopped:  true,
		},
	)

	for pi, p := range []string{leastLabel, mostLabel} {
		j := journal{
			Namespace:    b.Namespace,
			NamespaceUID: b.NamespaceUID,
			RunID:        b.RunID,
			OwnerID:      b.OwnerID,
			Created:      map[string]string{},
		}
		readyMap := map[string]ready{}
		pods := make([]placement.Pod, 0, 15)

		for i := range 15 {
			name := fmt.Sprintf("placement-%02d", i+1)
			id := uid(20 + pi*15 + i)

			j.Planned = append(j.Planned, name)
			j.Names = append(j.Names, name)
			j.Created[name] = id

			var pod placement.Pod

			pod.Metadata.Name = name
			pod.Metadata.UID = id
			pod.Metadata.Creation = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

			c := struct {
				Type       string    `json:"type"`
				Status     string    `json:"status"`
				Reason     string    `json:"reason"`
				Message    string    `json:"message"`
				Transition time.Time `json:"lastTransitionTime"`
			}{Type: "PodScheduled", Transition: pod.Metadata.Creation.Add(time.Second)}
			if i < 12 {
				pod.Spec.Node = names[i/4]
				c.Status = "True"
				readyMap[name] = ready{
					UID:     id,
					Node:    pod.Spec.Node,
					Phase:   "Running",
					Image:   b.Image,
					ImageID: "containerd://sha256:873ed75102791e5b0b8a7fcd41606c92fcec98d56d05ead4ac5131650004c136",
					Ready:   true,
				}
			} else {
				c.Status = "False"
				c.Reason = "Unschedulable"
				c.Message = "0/4 nodes are available: 3 Insufficient cpu, 1 node(s) didn't satisfy plugin(s) [NodeAffinity]."
			}

			pod.Status.Conditions = append(pod.Status.Conditions, c)
			pods = append(pods, pod)
		}

		intent := j
		intent.Names = []string{}
		intent.Created = map[string]string{}
		writeJSON(t, dir, p+"/pods-intent.json", intent)

		j.Clean = true
		writeJSON(t, dir, p+"/pods-journal.json", j)
		writeJSON(t, dir, p+"/ready.json", readyMap)

		snapshots := []placement.Observation{}
		for i := 0; i <= 10; i++ {
			snapshots = append(snapshots, placement.Observation{At: time.Duration(i) * time.Second, Pods: pods})
		}

		result, e := placement.WatchWithControlPlane(j.Created, names, snapshots, true)
		if e != nil {
			t.Fatal(e)
		}

		result.Simulated = false
		writeJSON(t, dir, p+"/observations.json", observed{Snapshots: snapshots, Result: result})
	}

	markers := fmt.Sprintf(
		"SINGLE-INFO boot=%s kernel=example\nSINGLE-PASS tools\nSINGLE-PASS private-docker\nSINGLE-PASS cluster-created\nSINGLE-PASS four-ready-nodes\nSINGLE-INFO run=%s namespace=%s\nSINGLE-INFO namespace-uid=%s kube-system-uid=%s\n",
		boot,
		b.RunID,
		b.Namespace,
		b.NamespaceUID,
		b.ClusterUID,
	)
	for _, w := range b.Workers {
		markers += fmt.Sprintf("SINGLE-INFO worker=%s uid=%s\n", w.Name, w.UID)
	}

	markers += fmt.Sprintf(
		"SINGLE-INFO control-plane=k8labs-single-control-plane uid=%s\nSINGLE-PASS qualification-child\nSINGLE-PASS cluster-deleted\nSINGLE-PASS artifact-export\nSINGLE-PASS complete\n",
		b.Control.UID,
	)
	if err := os.WriteFile(filepath.Join(dir, "markers.log"), []byte(markers), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "result.txt"), []byte("mode=cluster\nstatus=0\nbase_sha256=28680fe5b371a5a82ebf43a31926e086a168e59949d03969c5093e7071f90b7f\ntest_sha256="+strings.Repeat("a", 64)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	checksum(t, dir)

	return dir
}

func TestValidSyntheticExport(t *testing.T) {
	dir := fixture(t)
	if err := verify(dir); err != nil {
		t.Fatal(err)
	}
}

func mutate(t *testing.T, dir, path string, fn func(map[string]any)) {
	t.Helper()

	raw, e := os.ReadFile(filepath.Join(dir, path))
	if e != nil {
		t.Fatal(e)
	}

	var v map[string]any
	if e = json.Unmarshal(raw, &v); e != nil {
		t.Fatal(e)
	}

	fn(v)
	writeJSON(t, dir, path, v)
	checksum(t, dir)
}

func TestRejectTamperedEvidence(t *testing.T) {
	tests := map[string]func(*testing.T, string){
		"checksum": func(t *testing.T, d string) {
			if err := os.WriteFile(filepath.Join(d, "binding.json"), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"failure marker": func(t *testing.T, d string) {
			f, err := os.OpenFile(filepath.Join(d, "markers.log"), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}

			if _, err = fmt.Fprintln(f, "SINGLE-ERROR qualification-failed"); err != nil {
				t.Fatal(err)
			}

			if err = f.Close(); err != nil {
				t.Fatal(err)
			}
		},
		"contradictory result": func(t *testing.T, d string) {
			mutate(t, d, "result.json", func(v map[string]any) { v["cleanup_verified"] = false })
		},
		"journal uid": func(t *testing.T, d string) {
			mutate(
				t,
				d,
				"least/pods-journal.json",
				func(v map[string]any) { v["created"].(map[string]any)["placement-01"] = uid(99) },
			)
		},
		"ready image": func(t *testing.T, d string) {
			mutate(
				t,
				d,
				"least/ready.json",
				func(v map[string]any) { v["placement-01"].(map[string]any)["image_id"] = "unexpected" },
			)
		},
		"latency altered": func(t *testing.T, d string) {
			mutate(t, d, "least/observations.json", func(v map[string]any) {
				result := v["result"].(map[string]any)
				result["latencies"].([]any)[0].(map[string]any)["milliseconds"] = float64(999)
			})
		},
		"watch expired": func(t *testing.T, d string) {
			mutate(
				t,
				d,
				"least/observations.json",
				func(v map[string]any) { v["snapshots"].([]any)[1].(map[string]any)["Expired"] = true },
			)
		},
		"conflicting rejection": func(t *testing.T, d string) {
			mutate(t, d, "least/observations.json", func(v map[string]any) {
				snap := v["snapshots"].([]any)[0].(map[string]any)
				pod := snap["Pods"].([]any)[14].(map[string]any)
				status := pod["status"].(map[string]any)
				status["conditions"].([]any)[0].(map[string]any)["message"] = "0/4 nodes are available: 3 Insufficient memory, 1 node(s) didn't satisfy plugin(s) [NodeAffinity]."
			})
		},
		"missing sample": func(t *testing.T, d string) {
			mutate(t, d, "least/observations.json", func(v map[string]any) { v["snapshots"] = v["snapshots"].([]any)[:1] })
		},
		"cross profile": func(t *testing.T, d string) {
			raw, err := os.ReadFile(filepath.Join(d, leastLabel, "pods-journal.json"))
			if err != nil {
				t.Fatal(err)
			}

			if err = os.WriteFile(filepath.Join(d, mostLabel, "pods-journal.json"), raw, 0o600); err != nil {
				t.Fatal(err)
			}

			checksum(t, d)
		},
		"symlink": func(t *testing.T, d string) {
			if err := os.Remove(filepath.Join(d, leastLabel, "ready.json")); err != nil {
				t.Fatal(err)
			}

			if err := os.Symlink("../most/ready.json", filepath.Join(d, leastLabel, "ready.json")); err != nil {
				t.Fatal(err)
			}
		},
		"duplicate json key": func(t *testing.T, d string) {
			raw, err := os.ReadFile(filepath.Join(d, "result.json"))
			if err != nil {
				t.Fatal(err)
			}

			raw = append([]byte("{\"format\":\"x\","), raw[1:]...)
			if err = os.WriteFile(filepath.Join(d, "result.json"), raw, 0o600); err != nil {
				t.Fatal(err)
			}

			checksum(t, d)
		},
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			dir := fixture(t)
			change(t, dir)

			if err := verify(dir); err == nil {
				t.Fatal("accepted invalid evidence")
			}
		})
	}
}

func TestResultMetadataSchemas(t *testing.T) {
	const source = "28680fe5b371a5a82ebf43a31926e086a168e59949d03969c5093e7071f90b7f"

	hash := strings.Repeat("a", 64)
	historical := "mode=cluster\nstatus=0\nbase_sha256=" + source + "\ntest_sha256=" + hash + "\n"

	cloud := "format=cloud-hypervisor-v1\nmode=cluster\nstatus=0\nsource_sha256=" + source + "\nraw_sha256=" + hash + "\ntest_sha256=" + hash + "\n"
	for _, tc := range []struct {
		name, input string
		valid       bool
	}{
		{"historical", historical, true},
		{"cloud", cloud, true},
		{"bad source", strings.Replace(cloud, source, hash, 1), false},
		{"bad raw", strings.Replace(cloud, "raw_sha256="+hash, "raw_sha256=invalid", 1), false},
		{"unknown version", strings.Replace(cloud, "cloud-hypervisor-v1", "cloud-hypervisor-v2", 1), false},
		{"extra field", historical + "extra=x\n", false},
		{"duplicate", cloud + "mode=cluster\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if (validateResultMetadata([]byte(tc.input)) == nil) != tc.valid {
				t.Fatal("unexpected result")
			}
		})
	}
}
