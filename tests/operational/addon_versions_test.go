package operational

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

func TestCiliumVersionAndGatewayContracts(t *testing.T) {
	var versions struct {
		Cilium struct {
			Version    string `yaml:"version"`
			GatewayAPI string `yaml:"gateway_api"`
		} `yaml:"cilium"`
	}
	if err := yaml.Unmarshal(readInput(t, "versions.lock.yaml"), &versions); err != nil {
		t.Fatal(err)
	}

	note := string(readInput(t, "cilium/install/VERSION"))
	for _, pin := range []string{"Cilium " + versions.Cilium.Version + " (chart " + versions.Cilium.Version + ")", "Gateway API CRDs " + versions.Cilium.GatewayAPI, "v1.19.8", "6974e74dcc01eab39385b8b8840df483ae314062c60a9e1b290df4cd38281fe0", "7c997f9c15d348d5ea4abba67e229905055acc27235f542a5b608ea07088979c", "e9f7ee1f2f3a41e44339612e3b6b88170bdde7679c9c9461f287bb27702a8ecf", "786ec9bb1a9344435e3e3f994bc4ed3a4a85afa6a314e98681af241f8be79833", "af7382699576b9e65e9184efa52eeca0b58aea70ad6e511bf260c91d9f740463"} {
		if !strings.Contains(note, pin) {
			t.Errorf("missing Cilium pin %s", pin)
		}
	}

	image := regexp.MustCompile(`quay\.io/cilium/(?:cilium|operator-generic):(v\d+\.\d+\.\d+)@sha256:`)

	matches := image.FindAllStringSubmatch(string(readInput(t, "cilium/install/04-workloads.yaml")), -1)
	if len(matches) == 0 {
		t.Fatal("no Cilium images")
	}

	for _, match := range matches {
		if match[1] != versions.Cilium.Version {
			t.Errorf("unexpected Cilium version %s", match[1])
		}
	}

	want := map[string]bool{}
	for _, name := range []string{"backendtlspolicies", "gatewayclasses", "gateways", "grpcroutes", "httproutes", "listenersets", "referencegrants", "tcproutes", "tlsroutes", "udproutes"} {
		want[name+".gateway.networking.k8s.io"] = true
	}

	seen := map[string]bool{}
	policies := map[string]bool{}

	err := filepath.WalkDir(
		filepath.Join(repositoryRoot(t), "cilium", "install"),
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

			if base64.StdEncoding.EncodedLen(len(raw)) > 921600 {
				t.Errorf("Secret source too large: %s", path)
			}

			decoder := yaml.NewDecoder(bytes.NewReader(raw))

			for {
				var doc struct {
					Kind     string `yaml:"kind"`
					Metadata struct {
						Name        string            `yaml:"name"`
						Annotations map[string]string `yaml:"annotations"`
					} `yaml:"metadata"`
				}

				err := decoder.Decode(&doc)
				if errors.Is(err, io.EOF) {
					break
				}

				if err != nil {
					return fmt.Errorf("%s: %w", path, err)
				}

				name := doc.Metadata.Name
				if !strings.HasSuffix(name, ".gateway.networking.k8s.io") {
					continue
				}

				if doc.Kind == "ValidatingAdmissionPolicy" || doc.Kind == "ValidatingAdmissionPolicyBinding" {
					policies[doc.Kind+"/"+name] = true
				}

				if doc.Kind != "CustomResourceDefinition" {
					continue
				}

				if seen[name] {
					t.Errorf("duplicate Gateway API CRD %s", name)
				}

				seen[name] = true
				if name == "grpcroutes.gateway.networking.k8s.io" &&
					doc.Metadata.Annotations["gateway.networking.k8s.io/channel"] != "experimental" {
					t.Error("gRPC route must be experimental")
				}
			}

			return nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	if len(seen) != len(want) {
		t.Errorf("unexpected Gateway API CRDs: %v", seen)
	}

	for name := range want {
		if !seen[name] {
			t.Errorf("missing Gateway API CRD %s", name)
		}
	}

	for _, kind := range []string{"ValidatingAdmissionPolicy", "ValidatingAdmissionPolicyBinding"} {
		if !policies[kind+"/safe-upgrades.gateway.networking.k8s.io"] {
			t.Errorf("missing %s", kind)
		}
	}

	if len(policies) != 2 {
		t.Errorf("unexpected Gateway API policies: %v", policies)
	}
}

func TestSysextSourcesMatchLockedArtifacts(t *testing.T) {
	type artifact struct {
		ID      string `yaml:"id"`
		Version string `yaml:"version"`
		URL     string `yaml:"url"`
		SHA     string `yaml:"sha256"`
	}

	var lock struct {
		Kubernetes struct {
			Version string `yaml:"version"`
			CRIO    string `yaml:"cri_o"`
			Crun    string `yaml:"crun"`
			CNI     string `yaml:"cni_plugins"`
		} `yaml:"kubernetes"`
		Artifacts []artifact `yaml:"artifacts"`
		Guest     []artifact `yaml:"guest_upgrade_artifacts"`
	}
	if err := yaml.Unmarshal(readInput(t, "versions.lock.yaml"), &lock); err != nil {
		t.Fatal(err)
	}

	var manifest struct {
		Sysexts []struct {
			Name    string `yaml:"name"`
			Version string `yaml:"version"`
			Sources []struct {
				ID  string `yaml:"artifact_id"`
				URL string `yaml:"url"`
			} `yaml:"sources"`
		} `yaml:"sysexts"`
	}
	if err := yaml.Unmarshal(readInput(t, "extensions/manifest.yaml"), &manifest); err != nil {
		t.Fatal(err)
	}

	want := map[string]string{
		"kubelet":       lock.Kubernetes.Version,
		"kubernetes-cp": lock.Kubernetes.Version,
		"cri-o":         lock.Kubernetes.CRIO,
		"crun":          lock.Kubernetes.Crun,
		"cni":           lock.Kubernetes.CNI,
	}

	artifacts := map[string]artifact{}
	for _, a := range append(lock.Artifacts, lock.Guest...) {
		artifacts[a.ID] = a
	}

	sha := regexp.MustCompile(`^[0-9a-f]{64}$`)

	for _, extension := range manifest.Sysexts {
		if v, ok := want[extension.Name]; ok {
			if extension.Version != v {
				t.Errorf("%s version mismatch", extension.Name)
			}

			delete(want, extension.Name)
		}

		for _, source := range extension.Sources {
			a, ok := artifacts[source.ID]
			if !ok || a.Version != extension.Version || a.URL != source.URL || !sha.MatchString(a.SHA) {
				t.Errorf("%s has unlocked source %s", extension.Name, source.ID)
			}
		}
	}

	if len(want) != 0 {
		t.Errorf("missing extensions: %v", want)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	command := exec.CommandContext(
		ctx,
		"sh",
		filepath.Join(repositoryRoot(t), "extensions", "download-sysexts.sh"),
		"--dry-run",
		"kubelet",
	)
	command.Dir = repositoryRoot(t)

	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("dry run: %s: %v", output, err)
	}

	kubelet := artifacts["kubelet-v1.37.0"]
	if !strings.Contains(string(output), "/"+lock.Kubernetes.Version+"/bin/linux/amd64/kubelet") ||
		!strings.Contains(string(output), kubelet.SHA) ||
		strings.Contains(string(output), "/v1.32.13/") {
		t.Fatalf("unexpected dry run: %s", output)
	}
}
