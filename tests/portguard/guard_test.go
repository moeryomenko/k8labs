package portguard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepositoryHasNoRetiredEntryPoints(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatal(err)
	}

	found, err := scan(root)
	if err != nil {
		t.Fatal(err)
	}

	if len(found) > 0 {
		t.Fatalf("retired language inputs:\n%s", strings.Join(found, "\n"))
	}
}

func TestForbiddenAndAllowedExamples(t *testing.T) {
	tests := []struct {
		name, path, body string
		mode             os.FileMode
		bad              bool
	}{
		{"source", "script.py", "", 0o600, true},
		{"rust source", "lib.rs", "", 0o600, true},
		{"packaging", "pyproject.toml", "", 0o600, true},
		{"shebang", "bin/tool", "#!/usr/bin/env python3\n", 0o755, true},
		{"shell", "script.sh", "#!/bin/sh\npython3 -m pytest\n", 0o755, true},
		{"heredoc", "script.sh", "python3 <<EOF\nEOF\n", 0o600, true},
		{"script path", taskShFile, "./scripts/old.py --x\n", 0o600, true},
		{"yaml", "task.yml", "run: |\n  python3 -m pytest\n", 0o600, true},
		{"docker", "Dockerfile", "RUN cargo build --release\n", 0o600, true},
		{"go exec", mainGoFile, `package main; import "os/exec"; func x(){ exec.Command("python3", "-V") }`, 0o600, true},
		{
			"go shell",
			mainGoFile,
			`package main; import "os/exec"; func x(){ exec.Command("sh", "-c", "python3 -m pytest") }`,
			0o600,
			true,
		},
		{
			"go variable",
			mainGoFile,
			`package main; import "os/exec"; func x(){ p := "python" + "3"; exec.Command(p, "-V") }`,
			0o600,
			true,
		},
		{"mise", "mise.toml", "[tools]\nuv = \"1.0\"\n", 0o600, true},
		{"package dependency", buildShFile, "dnf install -y \\\n  python3 python3-bcc gcc\n", 0o600, false},
		{"package then execute", buildShFile, "dnf install python3 && python3 -m pytest\n", 0o600, true},
		{"historical prose", "old.md", "Historical file: `old.py`; hash abcdef.\n", 0o600, false},
		{"historical filename tree", "old.md", "```text\nphase2/old.py\n```\n", 0o600, false},
		{"comment", buildShFile, "# python3 -m pytest was retired\n", 0o600, false},
		{"go ordinary string", mainGoFile, `package main; var note = "historical python3 -m pytest"`, 0o600, false},
		{"external bcc", buildShFile, "dnf install python3-bcc\n", 0o600, false},
		{"scheduler name", "doc.md", "The scx_rusty scheduler was measured.\n", 0o600, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := checkFile(tt.path, tt.mode, []byte(tt.body))
			if err != nil {
				t.Fatal(err)
			}

			if (len(got) > 0) != tt.bad {
				t.Fatalf("violations=%v, want bad=%v", got, tt.bad)
			}
		})
	}
}

func TestCompilersAndEmbeddedScripts(t *testing.T) {
	for _, tt := range []struct{ path, body string }{
		{taskShFile, "pytest tests\n"},
		{taskShFile, "ruff check .\n"},
		{taskShFile, "rustup install stable\n"},
		{"task.pkr.hcl", "command: cargo build\n"},
		{mainGoFile, `package main; import "os/exec"; func x(){ exec.Command("rustc", "main.rs") }`},
		{mainGoFile, "package main\nvar script = `#!/bin/sh\npython3 -m x\n`\n"},
	} {
		got, err := checkFile(tt.path, 0o600, []byte(tt.body))
		if err != nil || len(got) == 0 {
			t.Errorf("%s: violations=%v, error=%v", tt.body, got, err)
		}
	}

	got, err := checkFile("firmware.yaml", 0o600, []byte("python: \"Python 3.14.8\"\n"))
	if err != nil || len(got) != 0 {
		t.Fatalf("version metadata: %v, %v", got, err)
	}
}

func TestArchiveFallbackAndExclusions(t *testing.T) {
	root := t.TempDir()
	write := func(name, body string) {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("build/generated.py", "x")
	write("bin/k8labs", "#!/bin/sh\npython3 -m x\n")
	write(".agent/cache.rs", "x")
	write("docs/history.md", "Legacy runner was old.py.\n")
	write("scripts/new.sh", "#!/bin/sh\npython3 -m test\n")

	got, err := scan(root)
	if err != nil {
		t.Fatal(err)
	}

	if len(got) != 1 || !strings.Contains(got[0], "scripts/new.sh") {
		t.Fatalf("unexpected: %v", got)
	}
}
