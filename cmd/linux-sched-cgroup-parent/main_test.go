package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestAllowedParents(t *testing.T) {
	for _, p := range []string{"/kubepods", "/kubepods.slice", "/sys/fs/cgroup/kubepods", "/sys/fs/cgroup/kubepods.slice"} {
		if got, err := resolve(p, true); err != nil || got != p {
			t.Fatalf("%s %v", got, err)
		}
	}

	for _, p := range []string{"", "/etc", "/sys/fs/cgroup", "../etc", "/a/../b"} {
		if _, err := resolve(p, true); err == nil {
			t.Fatalf("accepted %q", p)
		}
	}

	if got, err := resolve("", false); err != nil || got != "/kubepods.slice" {
		t.Fatal(got, err)
	}

	t.Setenv("LINUX_SCHED_NITOSIS_CGROUP_PARENT", "/kubepods")

	var out bytes.Buffer
	if err := run(&out); err != nil || !strings.Contains(out.String(), "/kubepods") {
		t.Fatal(out.String(), err)
	}
}
