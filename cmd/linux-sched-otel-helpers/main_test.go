package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSessions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.json")
	args := []string{
		"append",
		fileFlag,
		path,
		"--workload",
		"http",
		"--scheduler",
		"eevdf",
		"--node",
		"node",
		"--kernel",
		"kernel",
		"--image",
		"image",
		"--run-id",
		"run",
		"--start-utc",
		"2026-10-15T12:00:00Z",
		"--end-utc",
		"2026-10-15T12:01:00Z",
		"--target-node",
		"node",
		"--seconds",
		"60",
		"--bytes-before",
		"10",
		"--bytes-after",
		"20",
	}

	var out bytes.Buffer
	if err := run(args, nil, &out); err != nil {
		t.Fatal(err)
	}

	if err := run([]string{"count", fileFlag, path}, nil, &out); err != nil || out.String() != "1\n" {
		t.Fatal(out.String(), err)
	}

	out.Reset()

	if err := run([]string{"list", fileFlag, path}, nil, &out); err != nil ||
		out.String() != "http\teevdf\trun\t2026-10-15T12:00:00Z\t2026-10-15T12:01:00Z\trun\n" {
		t.Fatal(out.String(), err)
	}

	out.Reset()

	if err := run([]string{"over", fileFlag, path, "--limit", "19"}, nil, &out); err != nil || out.String() != "1\n" {
		t.Fatal(out.String(), err)
	}

	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}

	args[2] = link
	if err := run(args, nil, &out); err == nil {
		t.Fatal("accepted symlink")
	}
}

func TestProfileAndPod(t *testing.T) {
	var out bytes.Buffer

	in := "log {query}\n{\"series\":[{\"total\":7},{\"total\":12}]}"
	if err := run([]string{"profile-total"}, strings.NewReader(in), &out); err != nil || out.String() != "12\n" {
		t.Fatal(out.String(), err)
	}

	out.Reset()

	pods := `{"items":[{"metadata":{"name":"old","deletionTimestamp":"2026-10-15T12:00:00Z"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},{"metadata":{"name":"ready"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`
	if err := run([]string{"ready-pod"}, strings.NewReader(pods), &out); err != nil || out.String() != "ready\n" {
		t.Fatal(out.String(), err)
	}

	if err := run([]string{"profile-total"}, strings.NewReader("bad"), &out); err == nil {
		t.Fatal("accepted malformed")
	}
}
