// Package cli implements the offline experiment command surface.
package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/spf13/cobra"

	"github.com/moeryomenko/k8labs/internal/compat"
	"github.com/moeryomenko/k8labs/internal/experiment/collectorcli"
	"github.com/moeryomenko/k8labs/internal/experiment/plan"
	"github.com/moeryomenko/k8labs/internal/hostcli"
	"github.com/moeryomenko/k8labs/internal/labcli"
	"github.com/moeryomenko/k8labs/internal/release"
)

type UsageError struct{ Err error }

func (e UsageError) Error() string { return e.Err.Error() }
func (e UsageError) Unwrap() error { return e.Err }

// usageMarker lets packages below internal/cli report usage failures without
// importing this package.
type usageMarker interface{ Usage() }

func hasUsageMarker(err error) bool {
	var marker usageMarker

	return errors.As(err, &marker)
}

func ExitCode(err error) int {
	if _, ok := errors.AsType[UsageError](err); ok || hasUsageMarker(err) {
		return 2
	}

	return 1
}

func args(n int) cobra.PositionalArgs {
	return func(c *cobra.Command, a []string) error {
		if err := cobra.ExactArgs(n)(c, a); err != nil {
			return UsageError{err}
		}

		return nil
	}
}

// Execute classifies command discovery errors as usage failures.
func Execute(ctx context.Context, root *cobra.Command, argv []string) error {
	if len(argv) == 0 {
		if err := printHelpToStderr(root); err != nil {
			return UsageError{err}
		}

		return UsageError{fmt.Errorf("no command given")}
	}

	if err := validateArgvFlags(root, argv); err != nil {
		return UsageError{err}
	}

	if _, _, err := root.Find(argv); err != nil {
		return UsageError{err}
	}

	root.SetArgs(argv)

	return classifyExecuteError(root, root.ExecuteContext(ctx))
}

func classifyExecuteError(root *cobra.Command, err error) error {
	if err == nil {
		return nil
	}

	if hasVerbosityConflict(root) {
		return UsageError{fmt.Errorf("the argument '--quiet' cannot be used with '--verbose'")}
	}

	if _, ok := errors.AsType[UsageError](err); ok {
		return err
	}

	if hasUsageMarker(err) {
		return UsageError{err}
	}

	return err
}

func printHelpToStderr(root *cobra.Command) error {
	out := root.OutOrStdout()
	root.SetOut(root.ErrOrStderr())

	defer root.SetOut(out)

	return root.Help()
}

func hasVerbosityConflict(root *cobra.Command) bool {
	quiet := root.PersistentFlags().Lookup("quiet")
	verbose := root.PersistentFlags().Lookup("verbose")

	return quiet != nil && verbose != nil && quiet.Changed && verbose.Changed
}

func New(out, errOut io.Writer) *cobra.Command {
	versionBytes, err := release.JSON()
	if err != nil {
		panic(err)
	}

	root := &cobra.Command{
		Use:           "k8labs",
		Version:       strings.TrimSpace(string(versionBytes)),
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetVersionTemplate("{{.Version}}\n")
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return UsageError{err} })
	root.SetOut(out)
	root.SetErr(errOut)

	experiment := &cobra.Command{Use: commandExperiment}
	experiment.PersistentPreRunE = func(c *cobra.Command, _ []string) error {
		dry, err := c.Root().PersistentFlags().GetBool("dry-run")
		if err != nil {
			return err
		}

		if dry {
			return UsageError{fmt.Errorf("--dry-run is unsupported for experiment commands")}
		}

		return nil
	}
	root.AddCommand(experiment)
	registerPlanning(experiment)
	registerPreflight(experiment)
	registerInspection(experiment)
	registerQuota(experiment)
	registerData(experiment)
	collectorcli.Register(experiment)
	registerReplay(experiment)
	registerWorkflow(experiment)
	registerAnalysis(experiment)
	registerModes(experiment)
	compat.Register(root)
	labcli.RegisterWithTiming(root, compat.Timing)
	hostcli.RegisterImageWith(root, nil, compat.Timing)

	if root.PersistentFlags().Lookup("dry-run") == nil {
		root.PersistentFlags().Bool("dry-run", false, "preview without mutation")
	}

	if root.PersistentFlags().Lookup(commandCluster) == nil {
		root.PersistentFlags().String(commandCluster, "", "select cluster")
	}

	hostcli.RegisterWithTiming(root, compat.Timing)
	guardGroups(root)

	return root
}

func readLock() ([]byte, error) {
	dir, err := os.Getwd()
	if err != nil {
		return nil, err
	}

	for {
		b, err := os.ReadFile(filepath.Join(dir, "versions.lock.yaml"))
		if err == nil {
			return b, nil
		}

		if !os.IsNotExist(err) {
			return nil, err
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			executable, e := os.Executable()
			if e != nil {
				return nil, e
			}

			executable, e = filepath.EvalSymlinks(executable)
			if e != nil {
				return nil, e
			}

			path := filepath.Join(filepath.Dir(filepath.Dir(executable)), "share", "k8labs", "versions.lock.yaml")

			b, e := os.ReadFile(path)
			if e != nil {
				return nil, fmt.Errorf("versions.lock.yaml not found in working tree or installation: %w", e)
			}

			return b, nil
		}

		dir = parent
	}
}

func validatePlan(path string) error {
	b, e := os.ReadFile(path)
	if e != nil {
		return e
	}

	var got map[string]any

	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()

	if e := dec.Decode(&got); e != nil {
		return e
	}

	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("trailing plan data")
	}

	seed, ok := got["seed"].(json.Number)
	if !ok {
		return fmt.Errorf("invalid seed")
	}

	seedValue, e := seed.Int64()
	if e != nil {
		return fmt.Errorf("invalid seed: %w", e)
	}

	lock, e := readLock()
	if e != nil {
		return e
	}

	expected, e := plan.Compile(capacityCaseID, modeSmoke, seedValue, lock)
	if e != nil {
		return e
	}

	var want map[string]any

	dec = json.NewDecoder(bytes.NewReader(expected))
	dec.UseNumber()

	if e := dec.Decode(&want); e != nil {
		return e
	}

	if !reflect.DeepEqual(got, want) {
		return fmt.Errorf("unsupported or altered design")
	}

	return nil
}

func guardGroups(cmd *cobra.Command) {
	for _, child := range cmd.Commands() {
		guardGroups(child)
	}

	if cmd.HasSubCommands() && cmd.Run == nil && cmd.RunE == nil {
		cmd.RunE = func(c *cobra.Command, args []string) error {
			if len(args) > 0 {
				return UsageError{fmt.Errorf("unknown command %q for %s", args[0], c.CommandPath())}
			}

			return c.Help()
		}
	}
}

func checkCPUFreezeInputs(policyPath, sizePath string) error {
	b, err := os.ReadFile(policyPath)
	if err != nil {
		return err
	}

	var p struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}

	if p.Status != "PASS" {
		return fmt.Errorf("CPU policy freeze is not PASS")
	}

	b, err = os.ReadFile(sizePath)
	if err != nil {
		return err
	}

	var size struct {
		Status    string `json:"status"`
		Scenarios []struct {
			Status string `json:"status"`
		} `json:"scenarios"`
	}
	if err := json.Unmarshal(b, &size); err != nil {
		return err
	}

	if size.Status != "PASS" || len(size.Scenarios) == 0 {
		return fmt.Errorf("CPU sample-size freeze is missing or failed")
	}

	for _, scenario := range size.Scenarios {
		if scenario.Status != "complete" {
			return fmt.Errorf("CPU sample-size freeze is incomplete")
		}
	}

	return nil
}
