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
	v, err := loadConfiguredValidation(cmd)
	if err != nil {
		return err
	}
	override, _ := cmd.Flags().GetString("manifest")
	addon, _ := cmd.Flags().GetString("addons-dir")
	if addon != "" {
		addon = config.ExpandPath(addon, v.cwd, v.home)
	}
	deep, _ := cmd.Flags().GetBool("deep")
	imageRoot := filepath.Dir(config.ExpandPath(v.config.Global.BaseImage, v.cwd, v.home))
	names := sortedClusterNames(v.config.Clusters)
	reports, err := validateConfiguredClusters(cmd, v, names, override, addon, imageRoot, deep)
	if err != nil {
		return err
	}
	if override != "" {
		paths := []string{config.ExpandPath(override, v.cwd, v.home)}
		checkErr := checkManifestSet(paths, addon, imageRoot, "", deep)
		reports = append(reports, makeManifestReport("--manifest", paths, checkErr))
	}
	problems := manifestReportProblems(reports)
	report := validationReport{
		len(problems) == 0,
		v.configPath,
		names,
		v.config.DefaultCluster,
		config.ExpandPath(v.config.Management.LockFile, filepath.Dir(v.configPath), v.home),
		len(v.inventory.Artifacts),
		len(v.inventory.Images),
		reports,
		[]string{},
	}
	return reportValidation(cmd, names, reports, problems, report)
}

type configuredValidationContext struct {
	config          config.Config
	cwd, configPath string
	home            string
	lock            []byte
	inventory       cache.Inventory
}

func loadConfiguredValidation(cmd *cobra.Command) (configuredValidationContext, error) {
	var v configuredValidationContext
	cwd, err := os.Getwd()
	if err != nil {
		return v, err
	}
	explicit, _ := cmd.Flags().GetString("config")
	c, configPath, err := config.Discover(explicit, cwd)
	if err != nil {
		return v, err
	}
	if _, err := selectedCluster(cmd, c); err != nil {
		return v, err
	}
	configPath, err = filepath.Abs(configPath)
	if err != nil {
		return v, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return v, err
	}
	raw, err := os.ReadFile(config.ExpandPath(c.Management.LockFile, filepath.Dir(configPath), home))
	if err != nil {
		return v, err
	}
	inventory, err := cache.ReadInventory(raw)
	if err != nil {
		return v, err
	}
	v.config = c
	v.cwd = cwd
	v.configPath = configPath
	v.home = home
	v.lock = raw
	v.inventory = inventory
	return v, nil
}

func sortedClusterNames(clusters map[string]config.Cluster) []string {
	names := make([]string, 0, len(clusters))
	for name := range clusters {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func validateConfiguredClusters(
	cmd *cobra.Command,
	v configuredValidationContext,
	names []string,
	override, addon, imageRoot string,
	deep bool,
) ([]manifestReport, error) {
	reports := []manifestReport{}
	for _, name := range names {
		report, include, err := validateConfiguredCluster(cmd, v, name, override, addon, imageRoot, deep)
		if err != nil {
			return nil, err
		}
		if include {
			reports = append(reports, report)
		}
	}
	return reports, nil
}

func validateConfiguredCluster(
	cmd *cobra.Command,
	v configuredValidationContext,
	name, override, addon, imageRoot string,
	deep bool,
) (report manifestReport, include bool, resultErr error) {
	cl := v.config.Clusters[name]
	path := config.ExpandPath(cl.Manifest, v.cwd, v.home)
	if st, statErr := os.Stat(path); statErr != nil || !st.Mode().IsRegular() {
		if override != "" {
			return manifestReport{}, false, nil
		}
		return manifestReport{}, false, fmt.Errorf("clusters.%s.manifest does not exist: %s", name, path)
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
	checkErr := checkConfiguredClusterManifest(
		name, cl, paths, selectedAddon, imageRoot, expected, v.lock, v.config.Global.BaseImage, deep,
	)
	return makeManifestReport(name, paths, checkErr), true, nil
}

func checkConfiguredClusterManifest(
	name string,
	cl config.Cluster,
	paths []string,
	selectedAddon, imageRoot, expected string,
	raw []byte,
	baseImage string,
	deep bool,
) error {
	checkErr := checkManifestSet(paths, selectedAddon, imageRoot, expected, deep)
	if checkErr == nil {
		checkErr = validation.CheckTopology(paths, name, cl, raw)
	}
	templateErr := validation.CheckTemplates(paths, name, cl, baseImage, raw)
	return mergeValidationIssues(checkErr, templateErr)
}

func manifestReportProblems(reports []manifestReport) []string {
	var problems []string
	for _, r := range reports {
		problems = append(problems, r.Problems...)
	}
	return problems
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

func dedupePaths(paths []string) []string {
	if len(paths) < 2 {
		return paths
	}
	seen := make(map[string]bool, len(paths))
	unique := make([]string, 0, len(paths))
	for _, path := range paths {
		if seen[path] {
			continue
		}
		seen[path] = true
		unique = append(unique, path)
	}
	return unique
}

func makeManifestReport(label string, paths []string, checkErr error) manifestReport {
	paths = dedupePaths(paths)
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
	inv, err := loadManifestInvocation(cmd)
	if err != nil {
		return err
	}
	selection, err := resolveManifestSelection(cmd, inv, args)
	if err != nil {
		return err
	}
	addon := resolveManifestAddon(cmd, inv, selection.cluster)
	options := manifestCheckOptions(cmd, inv, selection.cluster)
	checkErr := checkManifestSet(selection.paths, addon, options.root, options.expected, options.deep)
	if _, ok := errors.AsType[*os.PathError](checkErr); ok {
		return checkErr
	}
	if inv.haveConfig {
		topology := validateManifestTopology(
			inv.config,
			selection.cluster,
			inv.configPath,
			inv.cwd,
			selection.paths,
			inv.home,
			selection.configuredPaths,
			checkErr,
		)
		if topology.fatal != nil {
			return topology.fatal
		}
		checkErr = topology.checkErr
	}
	return reportManifestValidation(cmd, selection.paths, selection.cluster, checkErr)
}

type manifestInvocation struct {
	config     config.Config
	haveConfig bool
	configPath string
	cwd, home  string
}

func loadManifestInvocation(cmd *cobra.Command) (manifestInvocation, error) {
	var inv manifestInvocation
	cwd, err := os.Getwd()
	if err != nil {
		return inv, err
	}
	explicit, _ := cmd.Flags().GetString("config")
	c, haveConfig, configPath, err := discoverManifestConfig(cwd, explicit)
	if err != nil {
		return inv, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return inv, err
	}
	inv = manifestInvocation{config: c, haveConfig: haveConfig, configPath: configPath, cwd: cwd, home: home}
	return inv, nil
}

func discoverManifestConfig(
	cwd, explicit string,
) (cfg config.Config, haveConfig bool, configPath string, resultErr error) {
	if explicit != "" {
		c, path, err := config.Discover(explicit, cwd)
		if err != nil {
			return config.Config{}, false, "", err
		}
		return c, true, path, nil
	}
	dir := cwd
	for {
		if _, err := os.Stat(filepath.Join(dir, "k8labs.yaml")); err == nil {
			c, path, err := config.Discover("", cwd)
			if err != nil {
				return config.Config{}, false, "", err
			}
			return c, true, path, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return config.Config{}, false, "", nil
}

type manifestSelection struct {
	paths           []string
	cluster         string
	configuredPaths bool
}

func resolveManifestSelection(
	cmd *cobra.Command,
	inv manifestInvocation,
	args []string,
) (manifestSelection, error) {
	selection := manifestSelection{paths: make([]string, 0, len(args))}
	for _, p := range args {
		selection.paths = append(selection.paths, config.ExpandPath(p, inv.cwd, inv.home))
	}
	selection.paths = dedupePaths(selection.paths)
	selection.cluster, _ = cmd.Flags().GetString(commandCluster)
	if inv.haveConfig && len(selection.paths) == 0 {
		cluster, err := selectedCluster(cmd, inv.config)
		if err != nil {
			return manifestSelection{}, err
		}
		selection.cluster = cluster
	} else if inv.haveConfig && selection.cluster == "" {
		selection.cluster = inv.config.DefaultCluster
	}
	selection.configuredPaths = len(selection.paths) == 0
	if selection.configuredPaths {
		if !inv.haveConfig {
			return manifestSelection{}, fmt.Errorf("no manifest paths or configuration")
		}
		selection.paths = configuredManifestPaths(inv.config, selection.cluster, inv.cwd, inv.home)
	}
	return selection, nil
}

func configuredManifestPaths(c config.Config, cluster, cwd, home string) []string {
	paths := []string{config.ExpandPath(c.Clusters[cluster].Manifest, cwd, home)}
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
	return paths
}

func resolveManifestAddon(cmd *cobra.Command, inv manifestInvocation, cluster string) string {
	addon, _ := cmd.Flags().GetString("addons-dir")
	if addon != "" {
		return config.ExpandPath(addon, inv.cwd, inv.home)
	}
	if !inv.haveConfig {
		return addon
	}
	configured := config.ExpandPath(inv.config.Clusters[cluster].Manifest, inv.cwd, inv.home)
	candidate := filepath.Join(filepath.Dir(configured), "addons")
	if st, e := os.Stat(candidate); e == nil && st.IsDir() {
		return candidate
	}
	return addon
}

type manifestCheckSelection struct {
	deep     bool
	root     string
	expected string
}

func manifestCheckOptions(
	cmd *cobra.Command,
	inv manifestInvocation,
	cluster string,
) manifestCheckSelection {
	var options manifestCheckSelection
	options.deep, _ = cmd.Flags().GetBool("deep")
	if inv.haveConfig {
		options.root = filepath.Dir(config.ExpandPath(inv.config.Global.BaseImage, inv.cwd, inv.home))
		options.expected = cluster
		if inv.config.Clusters[cluster].CAPIName != "" {
			options.expected = inv.config.Clusters[cluster].CAPIName
		}
	}
	return options
}

type manifestTopologyResult struct {
	checkErr error
	fatal    error
}

func validateManifestTopology(
	c config.Config,
	cluster, configPath, cwd string,
	paths []string,
	home string,
	configuredPaths bool,
	checkErr error,
) manifestTopologyResult {
	lockRoot := cwd
	if configuredPaths {
		lockRoot = filepath.Dir(configPath)
	}
	raw, err := os.ReadFile(config.ExpandPath(c.Management.LockFile, lockRoot, home))
	if err != nil {
		return manifestTopologyResult{fatal: err}
	}
	if checkErr == nil {
		checkErr = validation.CheckTopology(paths, cluster, c.Clusters[cluster], raw)
	}
	templateErr := validation.CheckTemplates(paths, cluster, c.Clusters[cluster], c.Global.BaseImage, raw)
	return manifestTopologyResult{checkErr: mergeValidationIssues(checkErr, templateErr)}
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
