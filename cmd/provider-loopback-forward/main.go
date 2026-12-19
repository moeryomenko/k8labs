// Command provider-loopback-forward installs the explicitly pinned workaround.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

const gateway = "169.254.1.2"

var (
	imagePattern = regexp.MustCompile(`^docker\.io/alpine/socat@sha256:[0-9a-f]{64}$`)
	resourceName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`)
)

type settings struct {
	Context, Namespace, Deployment, ClusterNamespace, Image string
	Dry, Confirm                                            bool
}
type runner func(context.Context, []string, []byte) ([]byte, error)

func command(ports map[int]int) ([]string, error) {
	parts := []string{}
	seen := map[int]bool{}

	for _, guest := range []int{6443, 2379} {
		host := ports[guest]
		if host < 1 || host > 65535 || seen[host] {
			return nil, fmt.Errorf("invalid published port for vmPort %d", guest)
		}

		seen[host] = true
		parts = append(parts, fmt.Sprintf("socat TCP-LISTEN:%d,fork,reuseaddr TCP:%s:%d", host, gateway, host))
	}

	return []string{"sh", "-c", strings.Join(parts, " & ") + " & wait"}, nil
}

func execute(ctx context.Context, s settings, run runner) (string, error) {
	if err := validateForwardSettings(s, run); err != nil {
		return "", err
	}

	out, err := run(
		ctx,
		[]string{contextFlag, s.Context, "get", "hypervisormachines", "-n", s.ClusterNamespace, "-o", "json"},
		nil,
	)
	if err != nil {
		return "", err
	}

	selected, selectedErr := selectPublishedPorts(out)
	if selectedErr != nil {
		return "", selectedErr
	}

	args, err := command(selected)
	if err != nil {
		return "", err
	}

	if s.Dry {
		return args[2], nil
	}

	patch := map[string]any{
		"spec": map[string]any{
			"template": map[string]any{
				"spec": map[string]any{
					"containers": []any{map[string]any{"name": "loopback-forward", "image": s.Image, "command": args}},
				},
			},
		},
	}

	data, err := json.Marshal(patch)
	if err != nil {
		return "", err
	}

	if _, err = run(ctx, []string{contextFlag, s.Context, "-n", s.Namespace, "patch", "deployment", s.Deployment, "--type=strategic", "--patch-file", "/dev/stdin"}, data); err != nil {
		return "", err
	}

	if _, err = run(ctx, []string{contextFlag, s.Context, "-n", s.Namespace, "rollout", "status", "deployment/" + s.Deployment, "--timeout=300s"}, nil); err != nil {
		return "", err
	}

	return "applied loopback-forward sidecar forwarding: " + args[2], nil
}

func selectPublishedPorts(out []byte) (map[int]int, error) {
	var list struct {
		Items []struct {
			Status struct {
				Published []struct {
					VM   int `json:"vmPort"`
					Host int `json:"hostPort"`
				} `json:"publishedPorts"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, err
	}

	var selected map[int]int

	count := 0

	for _, m := range list.Items {
		if len(m.Status.Published) == 0 {
			continue
		}

		count++

		ports := map[int]int{}
		for _, p := range m.Status.Published {
			if _, duplicate := ports[p.VM]; duplicate {
				return nil, errors.New("duplicate published vmPort")
			}

			ports[p.VM] = p.Host
		}

		selected = ports
	}

	if count != 1 {
		return nil, errors.New("exactly one HypervisorMachine must publish ports")
	}

	return selected, nil
}

func validateForwardSettings(s settings, run runner) error {
	if s.Context == "" || strings.ContainsAny(s.Context, "\x00\r\n") || !resourceName.MatchString(s.Namespace) ||
		!resourceName.MatchString(s.Deployment) ||
		!resourceName.MatchString(s.ClusterNamespace) ||
		!imagePattern.MatchString(s.Image) {
		return errors.New("explicit context, target names and immutable docker.io/alpine/socat image digest are required")
	}

	if !s.Dry && !s.Confirm {
		return errors.New("--confirm-apply is required for a deployment patch")
	}

	if run == nil {
		return errors.New("missing Kubernetes runner")
	}

	return nil
}
func main() { os.Exit(mainExit()) }

func mainExit() int {
	var s settings
	flag.StringVar(&s.Context, "context", "", "explicit Kubernetes context")
	flag.StringVar(&s.Namespace, "namespace", "", "provider namespace")
	flag.StringVar(&s.Deployment, "deployment", "", "provider deployment")
	flag.StringVar(&s.ClusterNamespace, "cluster-namespace", "", "workload machine namespace")
	flag.StringVar(&s.Image, "sidecar-image", "", "immutable alpine/socat image digest")
	flag.BoolVar(&s.Dry, "dry-run", false, "print forwarding without a patch")
	flag.BoolVar(&s.Confirm, "confirm-apply", false, "authorize the deployment patch")
	flag.Parse()

	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()

	out, err := execute(ctx, s, func(ctx context.Context, args []string, input []byte) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "kubectl", args...)
		if input != nil {
			cmd.Stdin = strings.NewReader(string(input))
		}

		data, e := cmd.Output()
		if e != nil {
			return nil, fmt.Errorf("kubectl: %w", e)
		}

		return data, nil
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	fmt.Println(out)

	return 0
}
