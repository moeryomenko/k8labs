// kube-sched-profile provides offline validation and historical seeded order.
package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/moeryomenko/k8labs/internal/experiment/legacyrand"
)

func order(seed int64, control string, profiles []string) []string {
	n := legacyrand.SeedMagnitude(seed)
	r := legacyrand.New(n)

	p := append([]string(nil), profiles...)
	r.Shuffle(len(p), func(i, j int) { p[i], p[j] = p[j], p[i] })

	out := []string{control}
	for _, v := range p {
		if v != control {
			out = append(out, v)
		}
	}

	return out
}

func validate(data []byte) error {
	var doc struct {
		Kind       string `yaml:"kind"`
		APIVersion string `yaml:"apiVersion"`
		Profiles   []any  `yaml:"profiles"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return err
	}

	if doc.Kind != "KubeSchedulerConfiguration" || !strings.HasPrefix(doc.APIVersion, "kubescheduler.config.k8s.io/") ||
		len(doc.Profiles) == 0 {
		return errors.New("not a valid KubeSchedulerConfiguration")
	}

	return nil
}

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: kube-sched-profile validate PATH | order SEED CONTROL [PROFILE...]")
		os.Exit(2)
	}

	var err error

	switch os.Args[1] {
	case "validate":
		if len(os.Args) != 3 {
			err = errors.New("validate requires one path")
			break
		}

		var b []byte
		// #nosec G703 -- The caller selects the exact profile to validate.
		b, err = os.ReadFile(os.Args[2])
		if err == nil {
			err = validate(b)
		}
	case "order":
		if len(os.Args) < 4 {
			err = errors.New("order requires seed and control")
			break
		}

		var n int64

		n, err = strconv.ParseInt(os.Args[2], 10, 64)
		if err == nil {
			fmt.Println(strings.Join(order(n, os.Args[3], os.Args[4:]), " "))
		}
	default:
		err = errors.New("unknown command")
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
