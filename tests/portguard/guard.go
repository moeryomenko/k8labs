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

	for part := range strings.SplitSeq(filepath.ToSlash(path), "/") {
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

type textScanState struct {
	md         bool
	toml       bool
	inFence    bool
	scanFence  bool
	violations []string
}

// textInvocations scans command-bearing text, ignoring prose comments and
// package-install arguments while still checking later shell commands.
func textInvocations(path string, raw []byte) []string {
	text := strings.ReplaceAll(string(raw), "\\\r\n", " ")
	text = strings.ReplaceAll(text, "\\\n", " ")
	ext := filepath.Ext(path)
	st := &textScanState{
		md:   strings.EqualFold(ext, ".md"),
		toml: strings.EqualFold(ext, ".toml"),
	}
	scanner := bufio.NewScanner(strings.NewReader(text))
	scanner.Buffer(make([]byte, 4096), 4<<20)

	for line := 1; scanner.Scan(); line++ {
		st.processLine(line, scanner.Text())
	}

	if err := scanner.Err(); err != nil {
		st.violations = append(st.violations, "text exceeds scan limit")
	}

	return st.violations
}

func (st *textScanState) processLine(line int, s string) {
	trim := strings.TrimSpace(s)
	if st.md && strings.HasPrefix(trim, "```") {
		st.toggleFence(line, trim)
		return
	}

	if st.skipMarkdown(trim) || !mayContainInvocation(s) {
		return
	}

	if shebang.MatchString(trim) {
		st.violations = append(st.violations, fmt.Sprintf("line %d: retired interpreter shebang", line))
		return
	}

	if st.skipCommentOrConfig(line, s, trim) {
		return
	}

	st.checkSegments(line, s)
}

func (st *textScanState) toggleFence(line int, trim string) {
	if st.inFence {
		st.inFence = false
		st.scanFence = false

		return
	}

	st.inFence = true
	kind := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(trim, "```")))

	st.scanFence = kind == "" || kind == "sh" || kind == "shell" || kind == "bash" || kind == "console" ||
		kind == "dockerfile"
	if kind == "python" || kind == "rust" {
		st.violations = append(st.violations, fmt.Sprintf("line %d: retired language code fence", line))
	}
}

func skipMarkdownText(trim string) bool {
	return !strings.HasPrefix(trim, "$") && !strings.HasPrefix(trim, "python") &&
		!strings.HasPrefix(trim, "cargo ") && !strings.HasPrefix(trim, "rustc ")
}

func (st *textScanState) skipMarkdown(trim string) bool {
	if st.md && !st.inFence {
		return skipMarkdownText(trim)
	}

	return st.md && st.inFence && !st.scanFence
}

func (st *textScanState) skipCommentOrConfig(line int, s, trim string) bool {
	if strings.HasPrefix(trim, "#") || strings.HasPrefix(trim, "//") {
		return true
	}

	if versionMetadata.MatchString(s) {
		return true
	}

	if st.toml && packageAssignment.MatchString(trim) {
		st.violations = append(st.violations, fmt.Sprintf("line %d: retired toolchain configuration", line))
		return true
	}

	return false
}

func (st *textScanState) checkSegments(line int, s string) {
	for _, segment := range segments.Split(s, -1) {
		if isPackageInstall(segment) {
			continue
		}

		if invocation(segment) {
			st.violations = append(st.violations, fmt.Sprintf("line %d: retired language invocation", line))
			break
		}
	}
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
		return basicLiteral(e)
	case *ast.ParenExpr:
		return literal(e.X, depth+1)
	case *ast.BinaryExpr:
		return addLiteral(e, depth)
	case *ast.Ident:
		return identLiteral(e, depth)
	}

	return "", false
}

func basicLiteral(e *ast.BasicLit) (string, bool) {
	if e.Kind == token.STRING {
		s, err := strconv.Unquote(e.Value)
		return s, err == nil
	}

	return "", false
}

func addLiteral(e *ast.BinaryExpr, depth int) (string, bool) {
	if e.Op != token.ADD {
		return "", false
	}

	a, ok := literal(e.X, depth+1)
	if !ok {
		return "", false
	}

	b, ok := literal(e.Y, depth+1)

	return a + b, ok
}

func identLiteral(e *ast.Ident, depth int) (string, bool) {
	if e.Obj == nil {
		return "", false
	}

	if v, ok := e.Obj.Decl.(*ast.ValueSpec); ok && len(v.Names) == len(v.Values) {
		return valueSpecLiteral(e, v, depth)
	}

	if a, ok := e.Obj.Decl.(*ast.AssignStmt); ok && len(a.Lhs) == len(a.Rhs) {
		return assignLiteral(e, a, depth)
	}

	return "", false
}

func valueSpecLiteral(e *ast.Ident, v *ast.ValueSpec, depth int) (string, bool) {
	for i, n := range v.Names {
		if n.Name == e.Name {
			return literal(v.Values[i], depth+1)
		}
	}

	return "", false
}

func assignLiteral(e *ast.Ident, a *ast.AssignStmt, depth int) (string, bool) {
	for i, left := range a.Lhs {
		if id, ok := left.(*ast.Ident); ok && id.Name == e.Name {
			return literal(a.Rhs[i], depth+1)
		}
	}

	return "", false
}

type goInvocationVisitor struct {
	fset       *token.FileSet
	violations []string
}

func (v *goInvocationVisitor) inspect(n ast.Node) bool {
	if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
		v.checkEmbeddedScript(lit)
	}

	call, ok := n.(*ast.CallExpr)
	if !ok {
		return true
	}

	if v.retiredCall(call) {
		v.violations = append(v.violations, fmt.Sprintf("line %d: retired subprocess", v.fset.Position(call.Pos()).Line))
	}

	return true
}

func (v *goInvocationVisitor) checkEmbeddedScript(lit *ast.BasicLit) {
	if s, err := strconv.Unquote(lit.Value); err == nil && strings.Contains(s, "\n") &&
		len(textInvocations("embedded.sh", []byte(s))) > 0 {
		v.violations = append(v.violations, fmt.Sprintf("line %d: retired embedded script", v.fset.Position(lit.Pos()).Line))
	}
}

func isSubprocessMethod(name string) bool {
	return name == "Command" || name == "CommandContext" || name == "Exec" || name == "Run"
}

func isShellProgram(program string) bool {
	base := filepath.Base(program)
	return base == "sh" || base == "bash" || base == "env"
}

func shellArgsInvoke(args []ast.Expr) bool {
	bad := false

	for _, arg := range args {
		if v, ok := literal(arg, 0); ok && (invocation(v) || isTool(v)) {
			bad = true
		}
	}

	return bad
}

func (v *goInvocationVisitor) retiredCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}

	name := sel.Sel.Name
	if !isSubprocessMethod(name) {
		return false
	}

	start := 0
	if name == "CommandContext" {
		start = 1
	}

	if start >= len(call.Args) {
		return false
	}

	program, known := literal(call.Args[start], 0)
	if !known {
		return false
	}

	bad := isTool(program) || retiredFile(program)
	if isShellProgram(program) {
		shellBad := shellArgsInvoke(call.Args[start+1:])
		return bad || shellBad
	}

	return bad
}

func goInvocations(path string, raw []byte) ([]string, error) {
	fset := token.NewFileSet()

	f, err := parser.ParseFile(fset, path, raw, 0)
	if err != nil {
		return nil, err
	}

	v := &goInvocationVisitor{fset: fset}
	ast.Inspect(f, v.inspect)

	return v.violations, nil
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

	for p := range strings.SplitSeq(string(data), "\x00") {
		if p != "" && !excluded(p) {
			out = append(out, p)
		}
	}

	sort.Strings(out)

	return out, nil
}

func skipScannedName(slash string) bool {
	return slash == "tests/portguard/guard.go" || slash == "tests/portguard/guard_test.go"
}

func metadataRejection(name, slash string, info fs.FileInfo) (violations []string, done bool, err error) {
	if retiredFile(name) {
		return []string{slash + ": retired source or packaging file"}, true, nil
	}

	if info.Mode()&os.ModeSymlink != 0 {
		return nil, true, fmt.Errorf("cannot inspect shipped symlink %s", slash)
	}

	if !info.Mode().IsRegular() {
		return nil, true, fmt.Errorf("cannot inspect nonregular file %s", slash)
	}

	if info.Size() > 4<<20 {
		if candidate(name, info.Mode(), nil) {
			return nil, true, fmt.Errorf("source exceeds scan limit: %s", slash)
		}

		return nil, true, nil
	}

	return nil, false, nil
}

func scanRegularFile(root, name, slash string, info fs.FileInfo) ([]string, error) {
	f, e := os.Open(filepath.Join(root, name))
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

	violations := make([]string, 0, len(found))
	for _, v := range found {
		violations = append(violations, slash+": "+v)
	}

	return violations, nil
}

func scanName(root, name string) ([]string, error) {
	slash := filepath.ToSlash(name)
	if skipScannedName(slash) {
		return nil, nil
	}

	info, e := os.Lstat(filepath.Join(root, name))
	if errors.Is(e, os.ErrNotExist) {
		return nil, nil
	}

	if e != nil {
		return nil, e
	}

	violations, done, e := metadataRejection(name, slash, info)
	if e != nil || done {
		return violations, e
	}

	return scanRegularFile(root, name, slash, info)
}

func scan(root string) ([]string, error) {
	names, err := paths(root)
	if err != nil {
		return nil, err
	}

	var violations []string

	for _, name := range names {
		found, e := scanName(root, name)
		if e != nil {
			return nil, e
		}

		violations = append(violations, found...)
	}

	return violations, nil
}
