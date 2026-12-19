package operational

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	k8svalidation "k8s.io/apimachinery/pkg/util/validation"

	"github.com/moeryomenko/k8labs/internal/addons"
)

const (
	secretKind      = "Secret"
	clusterKind     = "Cluster"
	resourceSetKind = "ClusterResourceSet"
	coreVersion     = "cluster.x-k8s.io/v1beta2"
	addonsVersion   = "addons.cluster.x-k8s.io/v1beta2"
)

func TestCAPIHasNoLegacyGroupVersions(t *testing.T) {
	count := 0

	err := filepath.WalkDir(
		filepath.Join(repositoryRoot(t), "capi"),
		func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}

			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".yaml") {
				return nil
			}

			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}

			count++

			if bytes.Contains(raw, []byte("cluster.x-k8s.io/v1beta1")) {
				t.Errorf("legacy CAPI group version in %s", path)
			}

			return nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	if count == 0 {
		t.Fatal("no CAPI YAML files")
	}
}

func TestCAPIManifestsAreConcreteAndStructurallyValid(t *testing.T) {
	marker := regexp.MustCompile(`\$\{[A-Z_][A-Z0-9_]*\}`)

	err := filepath.WalkDir(
		filepath.Join(repositoryRoot(t), "capi"),
		func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}

			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".yaml") {
				return nil
			}

			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}

			if marker.Match(raw) {
				t.Errorf("unsubstituted template marker in %s", path)
			}

			decoder := yaml.NewDecoder(bytes.NewReader(raw))
			documents := 0

			for {
				var doc map[string]any

				err := decoder.Decode(&doc)
				if errors.Is(err, io.EOF) {
					break
				}

				if err != nil {
					return fmt.Errorf("%s: %w", path, err)
				}

				if doc == nil {
					continue
				}

				documents++
				api, apiOK := doc["apiVersion"].(string)
				kind, kindOK := doc["kind"].(string)
				metadata, metaOK := doc["metadata"].(map[string]any)

				name, nameOK := metadata["name"].(string)
				if !apiOK || api == "" || !kindOK || kind == "" || !metaOK || !nameOK ||
					len(k8svalidation.IsDNS1123Subdomain(name)) != 0 {
					t.Errorf("invalid object identity in %s", path)
				}

				if kind == secretKind {
					if value, ok := doc["type"].(string); !ok || value == "" {
						t.Errorf("Secret type missing in %s", path)
					}
				}

				if kind == "Service" {
					if spec, ok := doc["spec"].(map[string]any); ok && spec["ports"] != nil {
						if _, ok := spec["ports"].([]any); !ok {
							t.Errorf("Service ports malformed in %s", path)
						}
					}
				}

				if kind == "Job" {
					spec, _ := doc["spec"].(map[string]any)
					template, _ := spec["template"].(map[string]any)
					podSpec, _ := template["spec"].(map[string]any)

					containers, ok := podSpec["containers"].([]any)
					if !ok || len(containers) == 0 {
						t.Errorf("Job containers missing in %s", path)
					}
				}
			}

			if documents == 0 {
				t.Errorf("no documents in %s", path)
			}

			return nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
}

func TestResourceSetsReferenceGeneratedSecrets(t *testing.T) {
	files, err := addons.Generate(repositoryRoot(t), addons.DefaultLimit, "k8labs")
	if err != nil {
		t.Fatal(err)
	}

	secrets := map[string]bool{}

	for name, raw := range files {
		if strings.HasSuffix(name, "-crs.yaml") {
			continue
		}

		var secret struct {
			Kind     string `yaml:"kind"`
			Type     string `yaml:"type"`
			Metadata struct {
				Name string `yaml:"name"`
			} `yaml:"metadata"`
		}
		if err := yaml.Unmarshal(raw, &secret); err != nil {
			t.Fatal(err)
		}

		if secret.Kind != secretKind || secret.Type != "addons.cluster.x-k8s.io/resource-set" || secret.Metadata.Name == "" ||
			secrets[secret.Metadata.Name] {
			t.Fatalf("invalid or duplicate generated Secret %s", name)
		}

		secrets[secret.Metadata.Name] = true
	}

	referenced := map[string]bool{}

	for _, addon := range []string{"cilium", "coredns", "rbac"} {
		var crs struct {
			Spec struct {
				Resources []struct {
					Kind string `yaml:"kind"`
					Name string `yaml:"name"`
				} `yaml:"resources"`
			} `yaml:"spec"`
		}
		if err := yaml.Unmarshal(readInput(t, "capi/addons/"+addon+"-crs.yaml"), &crs); err != nil {
			t.Fatal(err)
		}

		if len(crs.Spec.Resources) == 0 {
			t.Fatalf("%s has no resources", addon)
		}

		for _, resource := range crs.Spec.Resources {
			if resource.Kind != secretKind || !secrets[resource.Name] {
				t.Errorf("%s references missing Secret %s", addon, resource.Name)
			}

			if referenced[resource.Name] {
				t.Errorf("Secret referenced more than once: %s", resource.Name)
			}

			referenced[resource.Name] = true
		}
	}

	for name := range secrets {
		if !referenced[name] {
			t.Errorf("generated Secret is not referenced: %s", name)
		}
	}
}

func TestClusterResourceSetSelectorsMatchCluster(t *testing.T) {
	var clusterLabels map[string]string

	decoder := yaml.NewDecoder(bytes.NewReader(readInput(t, "capi/cluster.yaml")))

	for {
		var doc struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Labels map[string]string `yaml:"labels"`
			} `yaml:"metadata"`
		}

		err := decoder.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			t.Fatal(err)
		}

		if doc.Kind == clusterKind {
			if clusterLabels != nil {
				t.Fatal("multiple Clusters")
			}

			clusterLabels = doc.Metadata.Labels
		}
	}

	if len(clusterLabels) == 0 {
		t.Fatal("Cluster labels missing")
	}

	for _, name := range []string{"cilium", "coredns", "rbac"} {
		t.Run(name, func(t *testing.T) {
			var crs struct {
				Kind string `yaml:"kind"`
				Spec struct {
					ClusterSelector struct {
						MatchLabels      map[string]string `yaml:"matchLabels"`
						MatchExpressions []struct {
							Key      string   `yaml:"key"`
							Operator string   `yaml:"operator"`
							Values   []string `yaml:"values"`
						} `yaml:"matchExpressions"`
					} `yaml:"clusterSelector"`
					Resources []struct {
						Kind string `yaml:"kind"`
						Name string `yaml:"name"`
					} `yaml:"resources"`
				} `yaml:"spec"`
			}
			if err := yaml.Unmarshal(readInput(t, "capi/addons/"+name+"-crs.yaml"), &crs); err != nil {
				t.Fatal(err)
			}

			selector := &metav1.LabelSelector{MatchLabels: crs.Spec.ClusterSelector.MatchLabels}
			for _, e := range crs.Spec.ClusterSelector.MatchExpressions {
				selector.MatchExpressions = append(
					selector.MatchExpressions,
					metav1.LabelSelectorRequirement{Key: e.Key, Operator: metav1.LabelSelectorOperator(e.Operator), Values: e.Values},
				)
			}

			if crs.Kind != resourceSetKind || len(selector.MatchLabels)+len(selector.MatchExpressions) == 0 ||
				len(crs.Spec.Resources) == 0 {
				t.Fatal("invalid resource set")
			}

			matcher, err := metav1.LabelSelectorAsSelector(selector)
			if err != nil || !matcher.Matches(labels.Set(clusterLabels)) {
				t.Fatalf("resource set does not match Cluster: %v", err)
			}

			for _, resource := range crs.Spec.Resources {
				if resource.Kind != secretKind || resource.Name == "" {
					t.Errorf("invalid resource: %+v", resource)
				}
			}
		})
	}
}

func TestCommittedClusterTopology(t *testing.T) {
	var lock struct {
		Kubernetes struct {
			Version string `yaml:"version"`
		} `yaml:"kubernetes"`
	}
	if err := yaml.Unmarshal(readInput(t, "versions.lock.yaml"), &lock); err != nil {
		t.Fatal(err)
	}

	decoder := yaml.NewDecoder(bytes.NewReader(readInput(t, "capi/cluster.yaml")))
	found := 0

	for {
		var doc struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Name      string            `yaml:"name"`
				Namespace string            `yaml:"namespace"`
				Labels    map[string]string `yaml:"labels"`
			} `yaml:"metadata"`
			Spec struct {
				Topology struct {
					Version  string `yaml:"version"`
					ClassRef struct {
						Name string `yaml:"name"`
					} `yaml:"classRef"`
					ControlPlane struct {
						Replicas int `yaml:"replicas"`
					} `yaml:"controlPlane"`
					Workers struct {
						Deployments []struct {
							Name     string `yaml:"name"`
							Class    string `yaml:"class"`
							Replicas int    `yaml:"replicas"`
						} `yaml:"machineDeployments"`
					} `yaml:"workers"`
				} `yaml:"topology"`
			} `yaml:"spec"`
		}

		err := decoder.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			t.Fatal(err)
		}

		if doc.Kind != clusterKind {
			continue
		}

		found++

		if doc.Metadata.Name != "k8labs" || doc.Metadata.Namespace != "default" || len(doc.Metadata.Labels) == 0 ||
			doc.Spec.Topology.Version != lock.Kubernetes.Version ||
			doc.Spec.Topology.ClassRef.Name != "hypervisor-cluster-template" ||
			doc.Spec.Topology.ControlPlane.Replicas != 1 {
			t.Error("unexpected Cluster metadata or topology")
		}

		workers := map[string]string{}
		total := 0

		for _, worker := range doc.Spec.Topology.Workers.Deployments {
			workers[worker.Name] = worker.Class

			total += worker.Replicas
			if worker.Replicas != 1 {
				t.Errorf("unexpected worker replicas: %+v", worker)
			}
		}

		if len(workers) != 2 || workers["md-0"] != "default-worker" || workers["md-custom"] != "custom-worker" || total != 2 {
			t.Errorf("unexpected worker topology: %v", workers)
		}
	}

	if found != 1 {
		t.Fatalf("found %d Clusters", found)
	}
}

func TestCAPIDocumentGroupVersions(t *testing.T) {
	for _, tc := range []struct {
		path, kind, version string
		exactlyOne          bool
	}{
		{"capi/cluster.yaml", "ClusterClass", coreVersion, true},
		{"capi/cluster.yaml", clusterKind, coreVersion, true},
		{"capi/cluster-lab2.yaml", clusterKind, coreVersion, true},
		{"capi/addons/cilium-crs.yaml", resourceSetKind, addonsVersion, false},
		{"capi/addons/coredns-crs.yaml", resourceSetKind, addonsVersion, false},
		{"capi/addons/rbac-crs.yaml", resourceSetKind, addonsVersion, false},
	} {
		t.Run(tc.path+"/"+tc.kind, func(t *testing.T) {
			decoder := yaml.NewDecoder(bytes.NewReader(readInput(t, tc.path)))
			found := 0

			for {
				var doc map[string]any

				err := decoder.Decode(&doc)
				if errors.Is(err, io.EOF) {
					break
				}

				if err != nil {
					t.Fatal(err)
				}

				if doc["kind"] == tc.kind {
					found++

					if doc["apiVersion"] != tc.version {
						t.Errorf("unexpected apiVersion %v", doc["apiVersion"])
					}
				}
			}

			if found == 0 || (tc.exactlyOne && found != 1) {
				t.Fatalf("found %d %s documents", found, tc.kind)
			}
		})
	}
}

func TestClusterUsesStagedComparisonImage(t *testing.T) {
	decoder := yaml.NewDecoder(bytes.NewReader(readInput(t, "capi/cluster.yaml")))

	var paths []string

	for {
		var doc struct {
			Kind string `yaml:"kind"`
			Spec struct {
				Template struct {
					Spec struct {
						Images []struct {
							Path string `yaml:"path"`
						} `yaml:"images"`
					} `yaml:"spec"`
				} `yaml:"template"`
			} `yaml:"spec"`
		}

		err := decoder.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			t.Fatal(err)
		}

		if doc.Kind == "HypervisorClusterTemplate" {
			for _, image := range doc.Spec.Template.Spec.Images {
				paths = append(paths, image.Path)
			}
		}
	}

	if len(paths) != 1 || paths[0] != "/host-state/images/k8labs-base.qcow2" {
		t.Fatalf("unexpected cluster image paths: %v", paths)
	}
}

func TestSmokeJobTargetsGatewayAndStaysNamespaced(t *testing.T) {
	var gateway struct {
		Metadata struct {
			Name      string `yaml:"name"`
			Namespace string `yaml:"namespace"`
		} `yaml:"metadata"`
	}
	if err := yaml.Unmarshal(readInput(t, "cilium/gateway.yaml"), &gateway); err != nil {
		t.Fatal(err)
	}

	if gateway.Metadata.Name == "" || gateway.Metadata.Namespace == "" {
		t.Fatal("gateway identity missing")
	}

	var job struct {
		APIVersion string `yaml:"apiVersion"`
		Kind       string `yaml:"kind"`
		Spec       struct {
			BackoffLimit int `yaml:"backoffLimit"`
			Template     struct {
				Spec struct {
					RestartPolicy string `yaml:"restartPolicy"`
					Containers    []struct {
						Image   string   `yaml:"image"`
						Command []string `yaml:"command"`
						Args    []string `yaml:"args"`
					} `yaml:"containers"`
				} `yaml:"spec"`
			} `yaml:"template"`
		} `yaml:"spec"`
	}

	decoder := yaml.NewDecoder(bytes.NewReader(readInput(t, "capi/smoke-test/job.yaml")))
	if err := decoder.Decode(&job); err != nil {
		t.Fatal(err)
	}

	if job.Kind != "Job" || job.APIVersion != "batch/v1" || job.Spec.BackoffLimit < 0 ||
		(job.Spec.Template.Spec.RestartPolicy != "Never" && job.Spec.Template.Spec.RestartPolicy != "OnFailure") || len(job.Spec.Template.Spec.Containers) == 0 {
		t.Fatal("invalid namespaced smoke Job")
	}

	var tokens []string

	for _, c := range job.Spec.Template.Spec.Containers {
		if c.Image == "" {
			t.Error("smoke container image missing")
		}

		tokens = append(tokens, c.Command...)
		tokens = append(tokens, c.Args...)
	}

	host := "cilium-gateway-" + gateway.Metadata.Name + "." + gateway.Metadata.Namespace + ".svc"
	if !strings.Contains(strings.Join(tokens, "\n"), host) {
		t.Fatalf("smoke Job does not probe gateway %s", host)
	}

	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		t.Fatalf("unexpected extra smoke document: %v", err)
	}
}
