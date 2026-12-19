package compat

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/moeryomenko/k8labs/internal/cache"
	"github.com/moeryomenko/k8labs/internal/config"
	"github.com/moeryomenko/k8labs/internal/validation"
)

type manifestReport struct {
	Cluster  string   `json:"cluster"`
	Files    []string `json:"files"`
	Objects  int      `json:"objects"`
	OK       bool     `json:"ok"`
	Problems []string `json:"problems"`
}
type validationReport struct {
	OK             bool             `json:"ok"`
	Config         string           `json:"config"`
	Clusters       []string         `json:"clusters"`
	DefaultCluster string           `json:"default_cluster"`
	Lock           string           `json:"lock"`
	LockArtifacts  int              `json:"lock_artifacts"`
	LockOCIImages  int              `json:"lock_oci_images"`
	Manifests      []manifestReport `json:"manifests"`
	Problems       []string         `json:"problems"`
}

func printManifest(cmd *cobra.Command, report manifestReport) error {
	status := "valid"
	if !report.OK {
		status = "invalid"
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Manifests %s: %s\n", status, report.Cluster); err != nil {
		return err
	}
	for _, file := range report.Files {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  file: %s\n", file); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  %d object(s) checked\n", report.Objects); err != nil {
		return err
	}
	for _, problem := range report.Problems {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  - %s\n", problem); err != nil {
			return err
		}
	}
	return nil
}

func printJSON(cmd *cobra.Command, value any) error {
	b, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), string(b))
	return err
}

func wantsJSON(cmd *cobra.Command) bool {
	output, _ := cmd.Flags().GetString("output")
	global, _ := cmd.Flags().GetBool(jsonFormat)
	return output == jsonFormat || global
}

func validationLog(cmd *cobra.Command, message, cluster, path string) {
	quiet, _ := cmd.Flags().GetBool("quiet")
	if quiet {
		return
	}
	stamp := time.Now().UTC().Format("2006-01-02T15:04:05.000000Z")
	global, _ := cmd.Flags().GetBool(jsonFormat)
	if global {
		var fields any
		if cluster != "" {
			fields = struct {
				Message  string `json:"message"`
				Cluster  string `json:"cluster"`
				Manifest string `json:"manifest"`
			}{message, cluster, path}
		} else {
			fields = struct {
				Message string `json:"message"`
				Config  string `json:"config"`
			}{message, path}
		}
		b, _ := json.Marshal(struct {
			Timestamp string `json:"timestamp"`
			Level     string `json:"level"`
			Fields    any    `json:"fields"`
			Target    string `json:"target"`
		}{stamp, infoLevel, fields, "k8labs::dispatch"})
		_, _ = fmt.Fprintln(cmd.ErrOrStderr(), string(b))
		return
	}
	if cluster != "" {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s  INFO %s cluster=%q manifest=%s\n", stamp, message, cluster, path)
	} else {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s  INFO %s config=%s\n", stamp, message, path)
	}
}

// validateConfigured checks the supported offline manifest subset.
func validateConfigured(cmd *cobra.Command, args []string) error {
	started := time.Now()
	defer timing(cmd, commandValidate, started)
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	explicit, _ := cmd.Flags().GetString("config")
	c, configPath, err := config.Discover(explicit, cwd)
	if err != nil {
		return err
	}
	if _, err := selectedCluster(cmd, c); err != nil {
		return err
	}
	configPath, err = filepath.Abs(configPath)
	if err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(config.ExpandPath(c.Management.LockFile, filepath.Dir(configPath), home))
	if err != nil {
		return err
	}
	inventory, err := cache.ReadInventory(raw)
	if err != nil {
		return err
	}
	override, _ := cmd.Flags().GetString("manifest")
	addon, _ := cmd.Flags().GetString("addons-dir")
	if addon != "" {
		addon = config.ExpandPath(addon, cwd, home)
	}
	deep, _ := cmd.Flags().GetBool("deep")
	imageRoot := filepath.Dir(config.ExpandPath(c.Global.BaseImage, cwd, home))
	names := make([]string, 0, len(c.Clusters))
	for name := range c.Clusters {
		names = append(names, name)
	}
	sort.Strings(names)
	reports := []manifestReport{}
	for _, name := range names {
		cl := c.Clusters[name]
		path := config.ExpandPath(cl.Manifest, cwd, home)
		if st, statErr := os.Stat(path); statErr != nil || !st.Mode().IsRegular() {
			if override != "" {
				continue
			}
			return fmt.Errorf("clusters.%s.manifest does not exist: %s", name, path)
		}
		paths := []string{path}
		validationLog(cmd, "cluster manifest found", name, path)
		selectedAddon := addon
		if selectedAddon == "" {
			candidate := filepath.Join(filepath.Dir(path), "addons")
			if st, e := os.Stat(candidate); e == nil && st.IsDir() {
				selectedAddon = candidate
			}
		}
		expected := name
		if cl.CAPIName != "" {
			expected = cl.CAPIName
		}
		checkErr := checkManifestSet(paths, selectedAddon, imageRoot, expected, deep)
		if checkErr == nil {
			checkErr = validation.CheckTopology(paths, name, cl, raw)
		}
		templateErr := validation.CheckTemplates(paths, name, cl, c.Global.BaseImage, raw)
		checkErr = mergeValidationIssues(checkErr, templateErr)
		reports = append(reports, makeManifestReport(name, paths, checkErr))
	}
	if override != "" {
		paths := []string{config.ExpandPath(override, cwd, home)}
		checkErr := checkManifestSet(paths, addon, imageRoot, "", deep)
		reports = append(reports, makeManifestReport("--manifest", paths, checkErr))
	}
	var problems []string
	for _, r := range reports {
		problems = append(problems, r.Problems...)
	}
	report := validationReport{
		len(problems) == 0,
		configPath,
		names,
		c.DefaultCluster,
		config.ExpandPath(c.Management.LockFile, filepath.Dir(configPath), home),
		len(inventory.Artifacts),
		len(inventory.Images),
		reports,
		[]string{},
	}
	return reportValidation(cmd, names, reports, problems, report)
}

func reportValidation(
	cmd *cobra.Command,
	names []string,
	reports []manifestReport,
	problems []string,
	report validationReport,
) error {
	var reportErr error
	if !report.OK {
		reportErr = fmt.Errorf("validation error: %s", strings.Join(problems, "; "))
	}
	if wantsJSON(cmd) {
		if err := printJSON(cmd, report); err != nil {
			return errors.Join(reportErr, err)
		}
	} else {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Configuration valid: %s\nDependency lock valid: %s\n  %d cluster(s): %s (default: %s)\n  lock pins %d artifact(s) and %d OCI image(s)\n", report.Config, report.Lock, len(names), strings.Join(names, ", "), report.DefaultCluster, report.LockArtifacts, report.LockOCIImages); err != nil {
			return errors.Join(reportErr, err)
		}
		for _, r := range reports {
			if err := printManifest(cmd, r); err != nil {
				return errors.Join(reportErr, err)
			}
		}
	}
	if !report.OK {
		return reportErr
	}
	validationLog(cmd, "validation succeeded", "", report.Config)
	return nil
}

func mergeValidationIssues(first, second error) error {
	if first == nil {
		return second
	}
	if second == nil {
		return first
	}
	var a, b validation.ManifestError
	if errors.As(first, &a) && errors.As(second, &b) {
		return append(a, b...)
	}
	return first
}

func makeManifestReport(label string, paths []string, checkErr error) manifestReport {
	objects, _ := validation.ParseManifests(paths)
	report := manifestReport{label, paths, len(objects), checkErr == nil, []string{}}
	if checkErr != nil {
		if issues, ok := errors.AsType[validation.ManifestError](checkErr); ok {
			report.Problems = append(report.Problems, issues...)
		} else {
			issue := checkErr.Error()
			if !strings.HasPrefix(issue, paths[0]+":") {
				issue = paths[0] + ": " + issue
			}
			report.Problems = append(report.Problems, issue)
		}
	}
	return report
}

func checkManifestSet(paths []string, addon, imageRoot, expected string, deep bool) error {
	objects, err := validation.ParseManifests(paths)
	if err != nil {
		return err
	}
	for _, o := range objects {
		switch o.Kind {
		case "ClusterClass",
			"Cluster",
			"ClusterResourceSet",
			"HypervisorClusterTemplate",
			"HypervisorControlPlaneTemplate",
			"HypervisorMachineTemplate",
			"HypervisorConfigTemplate",
			"Secret",
			"ConfigMap":
		default:
			return fmt.Errorf("unsupported manifest kind %s", o.Kind)
		}
	}
	for _, check := range []func([]string) error{validation.CheckSchemas, validation.CheckReferences} {
		if err := check(paths); err != nil {
			return err
		}
	}
	if err := validation.CheckSelectedManifestTopology(paths, expected); err != nil {
		return err
	}
	if err := validation.CheckAddons(paths, addon); err != nil {
		return err
	}
	if deep {
		return validation.CheckImageFiles(paths, imageRoot)
	}
	return nil
}

func validateManifests(cmd *cobra.Command, args []string) error {
	started := time.Now()
	defer timing(cmd, "validate manifests", started)
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	explicit, _ := cmd.Flags().GetString("config")
	var c config.Config
	var haveConfig bool
	var configPath string
	if explicit != "" {
		c, configPath, err = config.Discover(explicit, cwd)
		if err != nil {
			return err
		}
		haveConfig = true
	} else {
		dir := cwd
		for {
			if _, e := os.Stat(filepath.Join(dir, "k8labs.yaml")); e == nil {
				c, configPath, err = config.Discover("", cwd)
				if err != nil {
					return err
				}
				haveConfig = true
				break
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	paths := make([]string, 0, len(args))
	for _, p := range args {
		paths = append(paths, config.ExpandPath(p, cwd, home))
	}
	cluster, _ := cmd.Flags().GetString(commandCluster)
	if haveConfig && len(paths) == 0 {
		cluster, err = selectedCluster(cmd, c)
		if err != nil {
			return err
		}
	} else if haveConfig && cluster == "" {
		cluster = c.DefaultCluster
	}
	configuredPaths := len(paths) == 0
	if configuredPaths {
		if !haveConfig {
			return fmt.Errorf("no manifest paths or configuration")
		}
		paths = []string{config.ExpandPath(c.Clusters[cluster].Manifest, cwd, home)}
		seen := map[string]bool{paths[0]: true}
		names := make([]string, 0, len(c.Clusters))
		for name := range c.Clusters {
			if name != cluster {
				names = append(names, name)
			}
		}
		sort.Strings(names)
		for _, name := range names {
			p := config.ExpandPath(c.Clusters[name].Manifest, cwd, home)
			if st, e := os.Stat(p); e == nil && st.Mode().IsRegular() && !seen[p] {
				paths = append(paths, p)
				seen[p] = true
			}
		}
	}
	addon, _ := cmd.Flags().GetString("addons-dir")
	if addon != "" {
		addon = config.ExpandPath(addon, cwd, home)
	} else if haveConfig {
		configured := config.ExpandPath(c.Clusters[cluster].Manifest, cwd, home)
		candidate := filepath.Join(filepath.Dir(configured), "addons")
		if st, e := os.Stat(candidate); e == nil && st.IsDir() {
			addon = candidate
		}
	}
	deep, _ := cmd.Flags().GetBool("deep")
	root := ""
	if haveConfig {
		root = filepath.Dir(config.ExpandPath(c.Global.BaseImage, cwd, home))
	}
	expected := ""
	if haveConfig {
		expected = cluster
		if c.Clusters[cluster].CAPIName != "" {
			expected = c.Clusters[cluster].CAPIName
		}
	}
	checkErr := checkManifestSet(paths, addon, root, expected, deep)
	if _, ok := errors.AsType[*os.PathError](checkErr); ok {
		return checkErr
	}
	if haveConfig {
		lockRoot := cwd
		if configuredPaths {
			lockRoot = filepath.Dir(configPath)
		}
		raw, err := os.ReadFile(config.ExpandPath(c.Management.LockFile, lockRoot, home))
		if err != nil {
			return err
		}
		if checkErr == nil {
			checkErr = validation.CheckTopology(paths, cluster, c.Clusters[cluster], raw)
		}
		templateErr := validation.CheckTemplates(paths, cluster, c.Clusters[cluster], c.Global.BaseImage, raw)
		checkErr = mergeValidationIssues(checkErr, templateErr)
	}

	return reportManifestValidation(cmd, paths, cluster, checkErr)
}

func reportManifestValidation(cmd *cobra.Command, paths []string, cluster string, checkErr error) error {
	label := cluster
	if label == "" {
		label = "manifests"
	}
	report := makeManifestReport(label, paths, checkErr)
	var reportErr error
	if !report.OK {
		reportErr = fmt.Errorf("validation error: %s:\n  - %s", label, strings.Join(report.Problems, "\n  - "))
	}
	if wantsJSON(cmd) {
		if err := printJSON(cmd, report); err != nil {
			return errors.Join(reportErr, err)
		}
	} else {
		if err := printManifest(cmd, report); err != nil {
			return errors.Join(reportErr, err)
		}
	}
	if !report.OK {
		return reportErr
	}
	return nil
}
