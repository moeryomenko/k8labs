package podwatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"

	"github.com/moeryomenko/k8labs/internal/experiment/placement"
)

// TestIsolatedSchedulerPlacement starts disposable local processes only in a
// separate network namespace. It never uses the host kubeconfig or a kubelet.
func requireIsolatedSchedulerTest(t *testing.T) {
	t.Helper()

	if os.Getenv("K8LABS_ISOLATED_SCHEDULER_TEST") != "1" {
		t.Skip("opt-in isolated scheduler qualification")
	}

	interfaces, err := net.Interfaces()
	if err != nil || len(interfaces) != 2 {
		t.Fatal("isolated two-interface network required")
	}

	seen := map[string]bool{}
	for _, iface := range interfaces {
		seen[iface.Name] = true
	}

	if !seen["lo"] || !seen["isolated0"] {
		t.Fatal("isolated network interfaces required")
	}

	uidMap, err := os.ReadFile("/proc/self/uid_map")
	if err != nil || strings.Contains(string(uidMap), "4294967295") {
		t.Fatal("isolated user namespace required")
	}
}

func TestIsolatedSchedulerPlacement(t *testing.T) {
	requireIsolatedSchedulerTest(t)

	assets, scheduler, output := os.Getenv(
		"K8LABS_ENVTEST_ASSETS",
	), os.Getenv(
		"K8LABS_SCHEDULER_BINARY",
	), os.Getenv(
		"K8LABS_QUALIFICATION_OUT",
	)
	if !filepath.IsAbs(assets) || !filepath.IsAbs(scheduler) || !filepath.IsAbs(output) {
		t.Fatal("absolute explicit assets, scheduler and evidence paths required")
	}

	existing := false

	environment := &envtest.Environment{
		BinaryAssetsDirectory:    assets,
		UseExistingCluster:       &existing,
		ControlPlaneStartTimeout: 45 * time.Second,
		ControlPlaneStopTimeout:  15 * time.Second,
	}

	cfg, err := environment.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if e := environment.Stop(); e != nil {
			t.Error(e)
		}
	}()

	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	raw := clientcmdapi.NewConfig()
	raw.Clusters[modeIsolated] = &clientcmdapi.Cluster{Server: cfg.Host, CertificateAuthorityData: cfg.CAData}
	raw.AuthInfos[modeIsolated] = &clientcmdapi.AuthInfo{
		ClientCertificateData: cfg.CertData,
		ClientKeyData:         cfg.KeyData,
		Token:                 cfg.BearerToken,
		Username:              cfg.Username,
		Password:              cfg.Password,
	}
	raw.Contexts[modeIsolated] = &clientcmdapi.Context{Cluster: modeIsolated, AuthInfo: modeIsolated}
	raw.CurrentContext = modeIsolated

	kubeconfig, err := clientcmd.Write(*raw)
	if err != nil {
		t.Fatal(err)
	}

	kubePath := filepath.Join(dir, "kubeconfig")
	if err = os.WriteFile(kubePath, kubeconfig, 0o600); err != nil {
		t.Fatal(err)
	}

	profiles := make([]any, 0, 2)

	for _, profile := range []string{"least-allocated", "most-allocated"} {
		data, e := os.ReadFile(filepath.Join("..", "..", "..", "research", "kube-sched", "profiles", profile+".yaml"))
		if e != nil {
			t.Fatal(e)
		}

		var document struct {
			Profiles []map[string]any `json:"profiles"`
		}
		if e = yaml.Unmarshal(data, &document); e != nil || len(document.Profiles) != 1 {
			t.Fatalf("invalid profile %s: %v", profile, e)
		}

		document.Profiles[0]["schedulerName"] = profile
		profiles = append(profiles, document.Profiles[0])
	}

	config, err := yaml.Marshal(
		map[string]any{
			"apiVersion":       "kubescheduler.config.k8s.io/v1",
			"kind":             "KubeSchedulerConfiguration",
			"clientConnection": map[string]any{"kubeconfig": kubePath},
			"leaderElection":   map[string]any{"leaderElect": false},
			"profiles":         profiles,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	configPath := filepath.Join(dir, "scheduler.yaml")
	if err = os.WriteFile(configPath, config, 0o600); err != nil {
		t.Fatal(err)
	}

	if err = os.MkdirAll(output, 0o700); err != nil {
		t.Fatal(err)
	}

	output, err = os.MkdirTemp(output, "qualification-")
	if err != nil {
		t.Fatal(err)
	}

	t.Logf("evidence: %s", output)

	log, err := os.Create(filepath.Join(output, "scheduler.log"))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := log.Close(); err != nil {
			t.Errorf("close scheduler log: %v", err)
		}
	})

	process := exec.Command(scheduler, "--config="+configPath, "--secure-port=0", "--v=3")

	process.Stdout, process.Stderr = log, log
	if err = process.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = process.Process.Kill(); _ = process.Wait() }()

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()

	for i := 1; i <= 3; i++ {
		node := &corev1.Node{
			Name: fmt.Sprintf("worker-%d", i),
			Status: corev1.NodeStatus{
				Capacity: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("2"),
					corev1.ResourceMemory: resource.MustParse("4Gi"),
					corev1.ResourcePods:   resource.MustParse("110"),
				},
				Allocatable: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("2"),
					corev1.ResourceMemory: resource.MustParse("4Gi"),
					corev1.ResourcePods:   resource.MustParse("110"),
				},
				Conditions: []corev1.NodeCondition{
					{
						Type:               corev1.NodeReady,
						Status:             corev1.ConditionTrue,
						LastHeartbeatTime:  metav1.Now(),
						LastTransitionTime: metav1.Now(),
					},
				},
			},
		}

		created, e := client.CoreV1().Nodes().Create(ctx, node, metav1.CreateOptions{})
		if e != nil {
			t.Fatal(e)
		}

		created.Status = node.Status
		if _, e = client.CoreV1().Nodes().UpdateStatus(ctx, created, metav1.UpdateOptions{}); e != nil {
			t.Fatal(e)
		}

		fresh, e := client.CoreV1().Nodes().Get(ctx, node.Name, metav1.GetOptions{})
		if e != nil {
			t.Fatal(e)
		}

		var taints []corev1.Taint

		for _, taint := range fresh.Spec.Taints {
			if taint.Key != "node.kubernetes.io/not-ready" {
				taints = append(taints, taint)
			}
		}

		fresh.Spec.Taints = taints
		if _, e = client.CoreV1().Nodes().Update(ctx, fresh, metav1.UpdateOptions{}); e != nil {
			t.Fatal(e)
		}

		fresh, e = client.CoreV1().Nodes().Get(ctx, node.Name, metav1.GetOptions{})
		if e != nil || len(fresh.Spec.Taints) != 0 {
			t.Fatalf("node taints remain: %v %v", fresh, e)
		}
	}

	for _, profile := range []string{"least-allocated", "most-allocated"} {
		ok := t.Run(profile, func(t *testing.T) {
			ns := "qualification-" + profile
			if _, e := client.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{Name: ns}, metav1.CreateOptions{}); e != nil {
				t.Fatal(e)
			}

			pods := client.CoreV1().Pods(ns)

			names := make([]string, 15)
			for i := range names {
				names[i] = fmt.Sprintf("pod-%02d", i)
			}

			stream, e := Start(ctx, pods, ns, names)
			if e != nil {
				t.Fatal(e)
			}
			defer stream.Close()

			expected := make(map[string]types.UID)

			for _, name := range names {
				pod := &corev1.Pod{
					Name:      name,
					Namespace: ns,
					Spec: corev1.PodSpec{
						SchedulerName: profile,
						Containers: []corev1.Container{
							{
								Name:  "test",
								Image: "example.invalid/no-kubelet",
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceCPU:    resource.MustParse("500m"),
										corev1.ResourceMemory: resource.MustParse("256Mi"),
									},
								},
							},
						},
					},
				}

				created, e := pods.Create(ctx, pod, metav1.CreateOptions{})
				if e != nil {
					t.Fatal(e)
				}

				expected[name] = created.UID
			}

			if e = stream.Bind(expected); e != nil {
				t.Fatal(e)
			}

			states := make(map[string]corev1.Pod)
			stable := time.Time{}

			var (
				observations []placement.Observation
				lastSnapshot time.Time
			)

			for {
				poll, stop := context.WithTimeout(ctx, 500*time.Millisecond)
				event, e := stream.Next(poll)

				stop()

				if e == nil {
					states[event.Pod.Name] = event.Pod
				} else if !errors.Is(e, context.DeadlineExceeded) {
					t.Fatal(e)
				}

				bound, rejected := 0, 0
				workers := map[string]int{firstWorkerName: 0, valueWorker2: 0, valueWorker3: 0}

				for _, p := range states {
					if p.Spec.NodeName != "" {
						if _, ok := workers[p.Spec.NodeName]; !ok {
							t.Fatalf("foreign worker %s", p.Spec.NodeName)
						}

						workers[p.Spec.NodeName]++
						for _, condition := range p.Status.Conditions {
							if condition.Type == corev1.PodScheduled && condition.Status == corev1.ConditionTrue {
								bound++
								break
							}
						}

						continue
					}

					for _, condition := range p.Status.Conditions {
						if condition.Type == corev1.PodScheduled && condition.Status == corev1.ConditionFalse &&
							condition.Reason == "Unschedulable" &&
							strings.HasPrefix(condition.Message, "0/3 nodes are available: 3 Insufficient cpu.") {
							rejected++
							break
						}
					}
				}

				if bound == 12 && rejected == 3 && len(states) == 15 && workers[firstWorkerName] == 4 &&
					workers[valueWorker2] == 4 &&
					workers[valueWorker3] == 4 {
					if stable.IsZero() {
						stable = time.Now()
					}

					now := time.Now()
					if lastSnapshot.IsZero() || now.Sub(lastSnapshot) >= 500*time.Millisecond {
						snapshot := make([]placement.Pod, 0, len(names))
						for _, name := range names {
							data, e := json.Marshal(states[name])
							if e != nil {
								t.Fatal(e)
							}

							var pod placement.Pod
							if e = json.Unmarshal(data, &pod); e != nil {
								t.Fatal(e)
							}

							snapshot = append(snapshot, pod)
						}

						observations = append(observations, placement.Observation{At: now.Sub(stable), Pods: snapshot})
						lastSnapshot = now
					}

					if len(observations) > 1 && observations[len(observations)-1].At-observations[0].At >= 10*time.Second {
						break
					}
				} else {
					stable = time.Time{}
					lastSnapshot = time.Time{}
					observations = nil
				}

				if ctx.Err() != nil {
					data, _ := json.MarshalIndent(states, "", "  ")
					_ = os.WriteFile(filepath.Join(output, profile+"-timeout.json"), data, 0o600)

					t.Fatalf("timed out: bound=%d rejected=%d seen=%d", bound, rejected, len(states))
				}
			}

			created := make(map[string]string, len(expected))
			for name, uid := range expected {
				created[name] = string(uid)
			}

			if e = placement.ValidateCapacityRejections(observations[len(observations)-1].Pods, 3); e != nil {
				t.Fatal(e)
			}

			result, e := placement.Watch(created, []string{firstWorkerName, valueWorker2, valueWorker3}, observations, true)
			if e != nil || result.Bound != 12 || result.Rejected != 3 || len(result.Latencies) != 12 {
				t.Fatalf("production reducer: %+v %v", result, e)
			}

			reducer, e := json.MarshalIndent(
				map[string]any{
					"provenance":   "isolated envtest API and real scheduler with synthetic nodes, no kubelet",
					"result":       result,
					"observations": observations,
				},
				"",
				"  ",
			)
			if e != nil {
				t.Fatal(e)
			}

			if e = os.WriteFile(filepath.Join(output, profile+"-reducer.json"), append(reducer, 10), 0o600); e != nil {
				t.Fatal(e)
			}

			data, e := json.MarshalIndent(states, "", "  ")
			if e != nil {
				t.Fatal(e)
			}

			if e = os.WriteFile(filepath.Join(output, profile+"-pods.json"), append(data, 10), 0o600); e != nil {
				t.Fatal(e)
			}
			// Use a real API status update to exercise a conflicting rejection.
			for _, name := range names {
				if states[name].Spec.NodeName != "" {
					continue
				}

				pod, e := pods.Get(ctx, name, metav1.GetOptions{})
				if e != nil {
					t.Fatal(e)
				}

				for i := range pod.Status.Conditions {
					if pod.Status.Conditions[i].Type == corev1.PodScheduled {
						pod.Status.Conditions[i].Message = "0/3 nodes are available: 2 Insufficient cpu, 1 node(s) had untolerated taint."
					}
				}

				pod, e = pods.UpdateStatus(ctx, pod, metav1.UpdateOptions{})
				if e != nil {
					t.Fatal(e)
				}

				data, e = json.Marshal(pod)
				if e != nil {
					t.Fatal(e)
				}

				var altered placement.Pod
				if e = json.Unmarshal(data, &altered); e != nil {
					t.Fatal(e)
				}

				changed := append([]placement.Pod(nil), observations[len(observations)-1].Pods...)
				for i := range changed {
					if changed[i].Metadata.Name == name {
						changed[i] = altered
					}
				}

				if e = placement.ValidateCapacityRejections(changed, 3); e == nil {
					t.Fatal("mixed scheduler causes accepted")
				}

				mixedWindow := append([]placement.Observation(nil), observations...)

				mixedWindow[len(mixedWindow)-1].Pods = changed
				if _, e = placement.Watch(created, []string{firstWorkerName, valueWorker2, valueWorker3}, mixedWindow, true); e == nil {
					t.Fatal("production watch accepted mixed causes")
				}

				if e = os.WriteFile(filepath.Join(output, profile+"-mixed-rejection.json"), append(data, 10), 0o600); e != nil {
					t.Fatal(e)
				}

				break
			}

			stream.Close()

			for name, uid := range expected {
				id := uid

				zero := int64(0)
				if e = pods.Delete(ctx, name, metav1.DeleteOptions{GracePeriodSeconds: &zero, Preconditions: &metav1.Preconditions{UID: &id}}); e != nil {
					t.Fatal(e)
				}
			}

			remaining, e := pods.List(ctx, metav1.ListOptions{})
			if e != nil || len(remaining.Items) != 0 {
				t.Fatalf("cleanup incomplete: %v %v", remaining, e)
			}
		})
		if !ok {
			t.FailNow()
		}
	}
}
