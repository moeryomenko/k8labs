package create

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// CommandSpec is one external program invocation without shell interpretation.
type CommandSpec struct {
	Program string
	Args    []string
}

// Argv returns the program followed by its arguments.
func (s CommandSpec) Argv() []string {
	argv := make([]string, 0, len(s.Args)+1)
	argv = append(argv, s.Program)
	argv = append(argv, s.Args...)

	return argv
}

// String renders the command for diagnostics.
func (s CommandSpec) String() string {
	return strings.Join(s.Argv(), " ")
}

// Arguments returns the space-joined arguments without the program.
func Arguments(spec CommandSpec) string {
	return strings.Join(spec.Args, " ")
}

// ExecOptions bounds one tool invocation.
type ExecOptions struct {
	Timeout time.Duration
}

// CopyMode records how a VM disk reached the snapshot directory.
type CopyMode string

const (
	// CopyModeReflink shares extents with the source file.
	CopyModeReflink CopyMode = "reflink"
	// CopyModeFull writes a byte-for-byte copy.
	CopyModeFull CopyMode = "full"
)

// Display returns the lowercase name used in metadata and reports.
func (m CopyMode) Display() string {
	if m == "" {
		return string(CopyModeFull)
	}

	return string(m)
}

// CommandRunner runs the external tools a snapshot needs.
//
// Every method receives the exact spec that would run, so tests can record and
// answer commands without touching a host, and a production adapter can execute
// them.
type CommandRunner interface {
	Run(ctx context.Context, spec CommandSpec, options ExecOptions) (string, error)
	CopyReflink(ctx context.Context, source, destination string) (CopyMode, error)
}

func executeCommand(
	ctx context.Context,
	runner CommandRunner,
	spec CommandSpec,
	options ExecOptions,
) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}

	if runner == nil {
		return "", errors.New("missing command runner")
	}

	return runner.Run(ctx, spec, options)
}

// ShellQuote quotes one argument for /bin/sh.
func ShellQuote(argument string) string {
	if argument != "" && plainShellArgument(argument) {
		return argument
	}

	return "'" + strings.ReplaceAll(argument, "'", `'\''`) + "'"
}

func plainShellArgument(argument string) bool {
	for index := 0; index < len(argument); index++ {
		character := argument[index]
		if character >= '0' && character <= '9' ||
			character >= 'A' && character <= 'Z' ||
			character >= 'a' && character <= 'z' {
			continue
		}

		if !strings.ContainsRune("_-./:=@%+", rune(character)) {
			return false
		}
	}

	return true
}

func shellLine(program string, args []string) string {
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, ShellQuote(program))

	for _, argument := range args {
		parts = append(parts, ShellQuote(argument))
	}

	return strings.Join(parts, " ")
}

// RunDiscardingStdout runs spec with stdout redirected to /dev/null.
//
// Binary payloads such as podman cp output must not travel through a runner's
// captured text stdout.
func RunDiscardingStdout(
	ctx context.Context,
	runner CommandRunner,
	spec CommandSpec,
	options ExecOptions,
) error {
	line := shellLine(spec.Program, spec.Args) + " >/dev/null"
	redirected := CommandSpec{Program: "sh", Args: []string{"-c", line}}

	_, err := executeCommand(ctx, runner, redirected, options)

	return err
}

// CopySpec builds `cp --reflink=auto <source> <destination>`.
func CopySpec(source, destination string) CommandSpec {
	return CommandSpec{
		Program: "cp",
		Args:    []string{"--reflink=auto", source, destination},
	}
}

// DetectCopyMode reports whether path has more than one hard link.
func DetectCopyMode(path string) CopyMode {
	info, err := os.Stat(path)
	if err != nil {
		return CopyModeFull
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink <= 1 {
		return CopyModeFull
	}

	return CopyModeReflink
}

// CopiedDisk records one simulated VM disk copy.
type CopiedDisk struct {
	Machine     string
	Source      string
	Destination string
	CopyMode    CopyMode
}

// RecordingRunner records every invocation and answers by command substring.
//
// Run answers are keyed either by exact joined arguments or by the longest
// matching substring. Copies copy the source file with ordinary file I/O and
// record the configured copy mode.
type RecordingRunner struct {
	mu       sync.Mutex
	argv     [][]string
	stdout   map[string]string
	failing  map[string]string
	copyMode CopyMode
	copies   []CopiedDisk
}

// NewRecordingRunner returns a recording runner that simulates reflink copies.
func NewRecordingRunner() *RecordingRunner {
	return &RecordingRunner{
		stdout:   map[string]string{},
		failing:  map[string]string{},
		copyMode: CopyModeReflink,
	}
}

// WithCopyMode records copies as mode instead of reflinks.
func (r *RecordingRunner) WithCopyMode(mode CopyMode) *RecordingRunner {
	r.copyMode = mode

	return r
}

// WithStdout answers invocations whose joined arguments match key with stdout.
func (r *RecordingRunner) WithStdout(key, stdout string) *RecordingRunner {
	if r.stdout == nil {
		r.stdout = map[string]string{}
	}

	r.stdout[key] = stdout

	return r
}

// Failing makes invocations whose joined arguments match key fail with reason.
func (r *RecordingRunner) Failing(key, reason string) *RecordingRunner {
	if r.failing == nil {
		r.failing = map[string]string{}
	}

	r.failing[key] = reason

	return r
}

// Argv returns the recorded invocations, program first.
func (r *RecordingRunner) Argv() [][]string {
	r.mu.Lock()
	defer r.mu.Unlock()

	recorded := make([][]string, 0, len(r.argv))

	for _, argv := range r.argv {
		recorded = append(recorded, append([]string(nil), argv...))
	}

	return recorded
}

// Copies returns the recorded disk copies in order.
func (r *RecordingRunner) Copies() []CopiedDisk {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]CopiedDisk(nil), r.copies...)
}

func (r *RecordingRunner) Run(
	ctx context.Context,
	spec CommandSpec,
	_ ExecOptions,
) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}

	r.mu.Lock()
	r.argv = append(r.argv, spec.Argv())

	failure, fails := lookupAnswer(r.failing, Arguments(spec))
	output, answered := lookupAnswer(r.stdout, Arguments(spec))
	r.mu.Unlock()

	if fails {
		return "", commandFailure(spec, failure)
	}

	if !answered {
		return "", nil
	}

	return output, nil
}

func (r *RecordingRunner) CopyReflink(
	ctx context.Context,
	source, destination string,
) (CopyMode, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}

	spec := CopySpec(source, destination)

	r.mu.Lock()
	r.argv = append(r.argv, spec.Argv())

	failure, fails := lookupAnswer(r.failing, "cp --reflink=auto")

	mode := r.copyMode
	if mode == "" {
		mode = CopyModeReflink
	}
	r.mu.Unlock()

	if fails {
		return "", commandFailure(spec, failure)
	}

	if err := copyBytes(source, destination); err != nil {
		return "", err
	}

	r.mu.Lock()
	r.copies = append(r.copies, CopiedDisk{
		Machine:     vmMachine(destination),
		Source:      source,
		Destination: destination,
		CopyMode:    mode,
	})
	r.mu.Unlock()

	return mode, nil
}

func commandFailure(spec CommandSpec, reason string) error {
	return fmt.Errorf(
		"command %q failed with exit code 1\n  stderr:\n    %s",
		spec.String(),
		reason,
	)
}

func lookupAnswer(answers map[string]string, arguments string) (string, bool) {
	if answers == nil {
		return "", false
	}

	if value, ok := answers[arguments]; ok {
		return value, true
	}

	keys := make([]string, 0, len(answers))
	for key := range answers {
		keys = append(keys, key)
	}

	sort.Strings(keys)

	best := ""
	bestValue := ""
	found := false

	for _, key := range keys {
		if key != "" && strings.Contains(arguments, key) && len(key) > len(best) {
			best = key
			bestValue = answers[key]
			found = true
		}
	}

	return bestValue, found
}

func copyBytes(source, destination string) (result error) {
	from, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("read %s: %w", source, err)
	}

	defer func() { result = errors.Join(result, from.Close()) }()

	to, err := os.OpenFile(destination, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create %s: %w", destination, err)
	}

	if _, err := io.Copy(to, from); err != nil {
		return errors.Join(fmt.Errorf("copy %s to %s: %w", source, destination, err), to.Close())
	}

	if err := to.Close(); err != nil {
		return fmt.Errorf("close %s: %w", destination, err)
	}

	return nil
}

func vmMachine(path string) string {
	base := filepath.Base(path)
	base = strings.TrimSuffix(base, VMSuffix)

	return strings.TrimPrefix(base, VMPrefix)
}
