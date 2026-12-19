// linux-sched-cgroup-parent selects a narrowly allowed Kubernetes cgroup root.
package main

import (
	"fmt"
	"io"
	"os"
)

func resolve(value string, set bool) (string, error) {
	if !set {
		value = "/kubepods.slice"
	}

	switch value {
	case "/kubepods", "/kubepods.slice", "/sys/fs/cgroup/kubepods", "/sys/fs/cgroup/kubepods.slice":
		return value, nil
	}

	return "", fmt.Errorf("cgroup parent rejected: %q", value)
}

func run(out io.Writer) error {
	value, set := os.LookupEnv("LINUX_SCHED_NITOSIS_CGROUP_PARENT")

	parent, err := resolve(value, set)
	if err != nil {
		return err
	}

	_, err = fmt.Fprintln(out, "nitosis workload cgroup parent:", parent)

	return err
}

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}

	if err := run(os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
