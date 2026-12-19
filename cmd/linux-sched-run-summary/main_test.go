package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestCappedAndComplete(t *testing.T) {
	for _, tc := range []struct {
		completed, seconds string
		cap                bool
	}{{"4", "420,430,415,425", true}, {"9", "200,200,200,200,200,200,200,200,200", false}} {
		out := filepath.Join(t.TempDir(), "summary.json")

		args := []string{
			"--out",
			out,
			"--protocol",
			"v2",
			"--phase",
			"confirmatory",
			"--scenario",
			"postgres",
			"--first",
			"1",
			"--last",
			"9",
			"--completed",
			tc.completed,
			"--cap-s",
			"14400",
			"--elapsed-s",
			"15000",
			"--duration-s",
			"30",
			"--warmup-s",
			"30",
			"--block-seconds",
			tc.seconds,
		}
		if tc.cap {
			args = append(args, "--cap-reached")
		}

		if err := run(args); err != nil {
			t.Fatal(err)
		}

		if err := run(args); err != nil {
			t.Fatalf("repeat: %v", err)
		}

		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}

		var got record
		if err = json.Unmarshal(data, &got); err != nil || got.Requested != 9 || got.CapReached != tc.cap {
			t.Fatalf("%s %v", data, err)
		}
	}
}

func TestRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	link := filepath.Join(dir, "link")

	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	args := []string{
		"--out",
		link,
		"--protocol",
		"v2",
		"--phase",
		"pilot",
		"--scenario",
		"x",
		"--first",
		"2",
		"--last",
		"2",
		"--completed",
		"1",
		"--cap-s",
		"1",
		"--elapsed-s",
		"1",
		"--duration-s",
		"1",
		"--block-seconds",
		"1",
	}
	if err := run(args); err == nil {
		t.Fatal("accepted output symlink")
	}

	b, err := os.ReadFile(target)
	if err != nil || string(b) != "keep" {
		t.Fatalf("target changed %q %v", b, err)
	}
}
