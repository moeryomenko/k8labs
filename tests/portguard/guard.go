// Package portguard checks shipped inputs for retired language entry points.
package portguard

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const toolNames = `(?:python(?:[23](?:\.\d+)?)?|pypy[23]?|pip[23]?|pipx|pytest|ruff|tox|nox|mypy|poetry|pdm|uv|cargo|rustc|rustup)`

var (
	executable = regexp.MustCompile(`(?i)^` + toolNames + `$`)
	command    = regexp.MustCompile(
		`(?i)(?:^|[;&|]|\$\(|\x60|\b(?:exec|sudo|nohup|time|command|then|do|run|cmd|entrypoint)\s+|:\s*)(?:\s*[-\["' ]*)?(?:env\s+(?:-S\s+)?(?:[A-Za-z_][A-Za-z0-9_]*=[^\s]+\s+)*|sudo\s+|exec\s+|command\s+|nohup\s+|time\s+)*(?:/[^\s"']*/)?` + toolNames + `(?:$|[\s"'\]);|&])`,
	)
	scriptCommand = regexp.MustCompile(
		`(?i)(?:^|[;&|]|\$\(|\x60|\b(?:exec|sudo|nohup|time|command|then|do|run|cmd|entrypoint)\s+|:\s*)(?:\s*[-\["' ]*)?(?:(?:env|sudo|exec|command|bash|sh)\s+)*(?:[./A-Za-z0-9_-]+)\.(?:py|pyw|pyz|rs)(?:$|[\s"'\]);|&])`,
	)
	shebang           = regexp.MustCompile(`(?i)^\s*#![^\n]*(?:python|pypy|cargo|rustc)(?:[\s0-9./-]|$)`)
	packageAssignment = regexp.MustCompile(`(?i)^\s*(?:python(?:_version)?|requires-python|uv|rustc|cargo)\s*=`)
	segments          = regexp.MustCompile(`(?:&&|\|\||;|\|)`)
	packageInvocation = regexp.MustCompile(
		`(?i)\b(?:python[23]?|pypy[23]?|cargo|rustc|uv)\s+(?:-m|-c|run|test|build|sync)\b`,
	)
	versionMetadata = regexp.MustCompile(`(?i)^\s*python:\s*["']?python\s+\d+(?:\.\d+)*["']?\s*$`)
)

func excluded(path string) bool {
	switch filepath.ToSlash(path) {
	case "bin/k8labs", "bin/k8labs-guest", "bin/k8labs-experiments.test", "k8labs":
		return true
	}
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		switch part {
		case ".git",
			".beads",
			".dolt",
			".agents",
			".agent",
			".plans",
			".specs",
			".venv",
			"venv",
			"node_modules",
			"build",
			"target",
			"dist",
			"coverage",
			"__pycache__":
			return true
		}
	}
	return false
}

func retiredFile(path string) bool {
	base := strings.ToLower(filepath.Base(path))
	switch base {
	case "cargo.toml",
		"cargo.lock",
		"pyproject.toml",
		"uv.lock",
		"pipfile",
		"pipfile.lock",
		"poetry.lock",
		"pdm.lock",
		"requirements.txt":
		return true
	}
	switch strings.ToLower(filepath.Ext(base)) {
	case ".py", ".pyi", ".pyw", ".pyc", ".pyo", ".pyz", ".rs":
		return true
	}
	return false
}
func isTool(s string) bool { return executable.MatchString(strings.TrimSpace(filepath.Base(s))) }
func invocation(s string) bool {
	return shebang.MatchString(s) || command.MatchString(s) || scriptCommand.MatchString(s)
}

// Every pattern below contains one of these literals. This avoids applying
// regular expressions to ordinary prose and script lines.
func mayContainInvocation(line string) bool {
	line = strings.ToLower(line)
	for _, marker := range []string{"python", "pypy", "pip", "pytest", "ruff", "tox", "nox", "mypy", "poetry", "pdm", "uv", "cargo", "rustc", "rustup", ".py", ".rs"} {
		if strings.Contains(line, marker) {
			return true
		}
	}
	return false
}

// textInvocations scans command-bearing text, ignoring prose comments and
// package-install arguments while still checking later shell commands.
func textInvocations(path string, raw []byte) []string {
	text := strings.ReplaceAll(string(raw), "\\\r\n", " ")
	text = strings.ReplaceAll(text, "\\\n", " ")
	md := strings.EqualFold(filepath.Ext(path), ".md")
	inFence := false
	scanFence := false
	var violations []string
	scanner := bufio.NewScanner(strings.NewReader(text))
	scanner.Buffer(make([]byte, 4096), 4<<20)
	for line := 1; scanner.Scan(); line++ {
		s := scanner.Text()
		trim := strings.TrimSpace(s)
		if md && strings.HasPrefix(trim, "```") {
			if !inFence {
				inFence = true
				kind := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(trim, "```")))
				scanFence = kind == "" || kind == "sh" || kind == "shell" || kind == "bash" || kind == "console" ||
					kind == "dockerfile"
				if kind == "python" || kind == "rust" {
					violations = append(violations, fmt.Sprintf("line %d: retired language code fence", line))
				}
			} else {
				inFence = false
				scanFence = false
			}
			continue
		}
		if md && !inFence {
			if !strings.HasPrefix(trim, "$") && !strings.HasPrefix(trim, "python") && !strings.HasPrefix(trim, "cargo ") &&
				!strings.HasPrefix(trim, "rustc ") {
				continue
			}
		}
		if md && inFence && !scanFence {
			continue
		}
		if !mayContainInvocation(s) {
			continue
		}
		if shebang.MatchString(trim) {
			violations = append(violations, fmt.Sprintf("line %d: retired interpreter shebang", line))
			continue
		}
		if strings.HasPrefix(trim, "#") || strings.HasPrefix(trim, "//") {
			continue
		}
		if versionMetadata.MatchString(s) {
			continue
		}
		if strings.EqualFold(filepath.Ext(path), ".toml") && packageAssignment.MatchString(trim) {
			violations = append(violations, fmt.Sprintf("line %d: retired toolchain configuration", line))
			continue
		}
		for _, segment := range segments.Split(s, -1) {
			if isPackageInstall(segment) {
				continue
			}
			if invocation(segment) {
				violations = append(violations, fmt.Sprintf("line %d: retired language invocation", line))
				break
			}
		}
	}
	if err := scanner.Err(); err != nil {
		violations = append(violations, "text exceeds scan limit")
	}
	return violations
}

var packageInstall = regexp.MustCompile(
	`(?i)\b(?:dnf|yum|apt(?:-get)?|apk|zypper|rpm|pacman)\b[^;&|]*\b(?:install|add|-S)\b`,
)

func isPackageInstall(s string) bool {
	return packageInstall.MatchString(s) && !packageInvocation.MatchString(s)
}

func literal(expr ast.Expr, depth int) (string, bool) {
	if depth > 8 {
		return "", false
	}
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			s, err := strconv.Unquote(e.Value)
			return s, err == nil
		}
	case *ast.ParenExpr:
		return literal(e.X, depth+1)
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			a, ok := literal(e.X, depth+1)
			if !ok {
				return "", false
			}
			b, ok := literal(e.Y, depth+1)
			return a + b, ok
		}
	case *ast.Ident:
		if e.Obj != nil {
			if v, ok := e.Obj.Decl.(*ast.ValueSpec); ok && len(v.Names) == len(v.Values) {
				for i, n := range v.Names {
					if n.Name == e.Name {
						return literal(v.Values[i], depth+1)
					}
				}
			}
			if a, ok := e.Obj.Decl.(*ast.AssignStmt); ok && len(a.Lhs) == len(a.Rhs) {
				for i, left := range a.Lhs {
					if id, ok := left.(*ast.Ident); ok && id.Name == e.Name {
						return literal(a.Rhs[i], depth+1)
					}
				}
			}
		}
	}
	return "", false
}

func goInvocations(path string, raw []byte) ([]string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, raw, 0)
	if err != nil {
		return nil, err
	}
	var violations []string
	ast.Inspect(f, func(n ast.Node) bool {
		if v, ok := n.(*ast.BasicLit); ok && v.Kind == token.STRING {
			if s, err := strconv.Unquote(v.Value); err == nil && strings.Contains(s, "\n") &&
				len(textInvocations("embedded.sh", []byte(s))) > 0 {
				violations = append(violations, fmt.Sprintf("line %d: retired embedded script", fset.Position(v.Pos()).Line))
			}
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		name := sel.Sel.Name
		if name != "Command" && name != "CommandContext" && name != "Exec" && name != "Run" {
			return true
		}
		start := 0
		if name == "CommandContext" {
			start = 1
		}
		if start >= len(call.Args) {
			return true
		}
		program, known := literal(call.Args[start], 0)
		bad := known && (isTool(program) || retiredFile(program))
		if known && (filepath.Base(program) == "sh" || filepath.Base(program) == "bash" || filepath.Base(program) == "env") {
			for _, arg := range call.Args[start+1:] {
				if v, ok := literal(arg, 0); ok && (invocation(v) || isTool(v)) {
					bad = true
				}
			}
		}
		if bad {
			violations = append(violations, fmt.Sprintf("line %d: retired subprocess", fset.Position(call.Pos()).Line))
		}
		return true
	})
	return violations, nil
}

func candidate(path string, mode fs.FileMode, raw []byte) bool {
	base := strings.ToLower(filepath.Base(path))
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".go", ".sh", ".bash", ".zsh", ".yml", ".yaml", ".toml", ".md", ".mk", ".make", ".dockerfile", ".hcl":
		return true
	}
	return mode&0o111 != 0 || bytes.HasPrefix(raw, []byte("#!")) || base == "makefile" || base == "dockerfile" ||
		base == "containerfile" ||
		base == "taskfile" ||
		base == "justfile" ||
		base == "procfile"
}

func checkFile(path string, mode fs.FileMode, raw []byte) ([]string, error) {
	if retiredFile(path) {
		return []string{"retired source or packaging file"}, nil
	}
	if !candidate(path, mode, raw) {
		return nil, nil
	}
	if filepath.Ext(path) == ".go" {
		return goInvocations(path, raw)
	}
	return textInvocations(path, raw), nil
}

// paths returns tracked files; an archive without Git metadata is scanned with
// the same exclusions via WalkDir.
func paths(root string) ([]string, error) {
	if _, err := os.Stat(filepath.Join(root, ".git")); err == nil {
		cmd := exec.Command("git", "-C", root, "ls-files", "--cached", "-z")
		return readTrackedPaths(cmd)
	}
	var out []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, e := filepath.Rel(root, path)
		if e != nil {
			return e
		}
		if rel == "." {
			return nil
		}
		if excluded(rel) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.IsDir() {
			out = append(out, rel)
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}

func readTrackedPaths(cmd *exec.Cmd) ([]string, error) {
	data, e := cmd.Output()
	if e != nil {
		return nil, fmt.Errorf("list repository files: %w", e)
	}
	var out []string
	for _, p := range strings.Split(string(data), "\x00") {
		if p != "" && !excluded(p) {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out, nil
}

func scan(root string) ([]string, error) {
	names, err := paths(root)
	if err != nil {
		return nil, err
	}
	var violations []string
	for _, name := range names {
		slash := filepath.ToSlash(name)
		if slash == "tests/portguard/guard.go" || slash == "tests/portguard/guard_test.go" {
			continue
		}
		p := filepath.Join(root, name)
		info, e := os.Lstat(p)
		if errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e != nil {
			return nil, e
		}
		if retiredFile(name) {
			violations = append(violations, slash+": retired source or packaging file")
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("cannot inspect shipped symlink %s", slash)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("cannot inspect nonregular file %s", slash)
		}
		if info.Size() > 4<<20 {
			if candidate(name, info.Mode(), nil) {
				return nil, fmt.Errorf("source exceeds scan limit: %s", slash)
			}
			continue
		}
		f, e := os.Open(p)
		if e != nil {
			return nil, e
		}
		raw, e := io.ReadAll(io.LimitReader(f, (4<<20)+1))
		closeErr := f.Close()
		if e != nil || closeErr != nil {
			return nil, errors.Join(e, closeErr)
		}
		found, e := checkFile(name, info.Mode(), raw)
		if e != nil {
			return nil, fmt.Errorf("%s: %w", slash, e)
		}
		for _, v := range found {
			violations = append(violations, slash+": "+v)
		}
	}
	return violations, nil
}
