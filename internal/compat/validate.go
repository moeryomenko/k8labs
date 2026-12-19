package compat

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"

	"github.com/moeryomenko/k8labs/internal/cache"
	"github.com/moeryomenko/k8labs/internal/config"
	"github.com/moeryomenko/k8labs/internal/lockfile"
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

func validationClusterLog(cmd *cobra.Command, message, cluster string) {
	quiet, _ := cmd.Flags().GetBool("quiet")
	if quiet {
		return
	}

	stamp := time.Now().UTC().Format("2006-01-02T15:04:05.000000Z")

	global, _ := cmd.Flags().GetBool(jsonFormat)
	if global {
		fields := struct {
			Message string `json:"message"`
			Cluster string `json:"cluster"`
		}{message, cluster}
		b, _ := json.Marshal(struct {
			Timestamp string `json:"timestamp"`
			Level     string `json:"level"`
			Fields    any    `json:"fields"`
			Target    string `json:"target"`
		}{stamp, infoLevel, fields, "k8labs::dispatch"})
		_, _ = fmt.Fprintln(cmd.ErrOrStderr(), string(b))

		return
	}

	_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s  INFO %s cluster=%q\n", stamp, message, cluster)
}

type legacyIOError struct {
	path  string
	cause error
}

func (e legacyIOError) Error() string {
	return fmt.Sprintf("failed to read %s\n  caused by: %s", e.path, legacyOSError(e.cause))
}

func legacyOSError(err error) string {
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		err = pathErr.Err
	}

	var errno syscall.Errno
	if errors.As(err, &errno) {
		message := errno.Error()
		if message != "" {
			message = strings.ToUpper(message[:1]) + message[1:]
		}

		return fmt.Sprintf("%s (os error %d)", message, int(errno))
	}

	return err.Error()
}

func isPathIOError(err error) bool {
	var pathErr *os.PathError
	return errors.As(err, &pathErr)
}

func legacyIOFromError(err error) error {
	var pathErr *os.PathError
	if !errors.As(err, &pathErr) {
		return err
	}

	return legacyIOError{path: pathErr.Path, cause: pathErr.Err}
}

func expandLegacyPath(path string) (string, error) {
	if !strings.HasPrefix(path, "~") {
		return path, nil
	}

	home := os.Getenv("HOME")
	if home == "" {
		return "", fmt.Errorf("validation error: cannot expand %q: HOME is not set", path)
	}

	return config.ExpandPath(path, "", home), nil
}

func resolveLegacyPath(path, base string) (string, error) {
	expanded, err := expandLegacyPath(path)
	if err != nil {
		return "", err
	}

	if filepath.IsAbs(expanded) {
		return expanded, nil
	}

	return config.JoinPath(base, expanded), nil
}

func lockPathForConfig(lockFile, configPath string) string {
	if filepath.IsAbs(lockFile) {
		return lockFile
	}

	return config.JoinPath(config.ParentPath(configPath), lockFile)
}

func validationImageRoot(baseImage, base string) string {
	expanded, err := expandLegacyPath(baseImage)
	if err != nil {
		return ""
	}

	if !filepath.IsAbs(expanded) {
		expanded = config.JoinPath(base, expanded)
	}

	return config.ParentPath(expanded)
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
	deep, _ := cmd.Flags().GetBool("deep")
	imageRoot := validationImageRoot(v.config.Global.BaseImage, v.cwd)
	names := sortedClusterNames(v.config.Clusters)
	env := validationEnvironment{config: v.config, haveConfig: true, base: v.cwd}

	problems, reports, err := gatherConfiguredReports(cmd, v, env, names, override, imageRoot, deep)
	if err != nil {
		return err
	}

	allManifestProblems := manifestReportProblems(reports)
	report := validationReport{
		len(problems) == 0 && len(allManifestProblems) == 0,
		v.configPath,
		names,
		v.config.DefaultCluster,
		lockPathForConfig(v.config.Management.LockFile, v.configPath),
		len(v.inventory.Artifacts),
		len(v.inventory.Images),
		reports,
		problems,
	}

	return reportValidation(cmd, report)
}

func gatherConfiguredReports(
	cmd *cobra.Command,
	v configuredValidationContext,
	env validationEnvironment,
	names []string,
	override, imageRoot string,
	deep bool,
) (problems []string, reports []manifestReport, resultErr error) {
	problems = make([]string, 0)
	reports = make([]manifestReport, 0)

	for _, name := range names {
		report, problem, err := validateConfiguredCluster(cmd, v, env, name, override, imageRoot, deep)
		if err != nil {
			return nil, nil, err
		}

		if problem != "" {
			problems = append(problems, problem)
			continue
		}

		if report != nil {
			reports = append(reports, *report)
		}
	}

	if override != "" {
		report, problem, err := validateManifestOverride(cmd, v, env, override, imageRoot, deep)
		if err != nil {
			return nil, nil, err
		}

		if problem != "" {
			problems = append(problems, problem)
		}

		if report != nil {
			reports = append(reports, *report)
		}
	}

	return problems, reports, nil
}

type configuredValidationContext struct {
	config          config.Config
	cwd, configPath string
	lock            []byte
	inventory       cache.Inventory
}

type validationEnvironment struct {
	config     config.Config
	haveConfig bool
	base       string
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

	if _, err := selectedValidationCluster(cmd, c); err != nil {
		return v, err
	}

	lockPath := lockPathForConfig(c.Management.LockFile, configPath)

	raw, inventory, err := loadValidationLock(lockPath)
	if err != nil {
		return v, err
	}

	v = configuredValidationContext{
		config:     c,
		cwd:        cwd,
		configPath: configPath,
		lock:       raw,
		inventory:  inventory,
	}

	return v, nil
}

func selectedValidationCluster(cmd *cobra.Command, c config.Config) (string, error) {
	selector := c.DefaultCluster
	if cmd.Flags().Changed(commandCluster) {
		selector, _ = cmd.Flags().GetString(commandCluster)
	}

	if _, ok := c.Clusters[selector]; !ok {
		return "", fmt.Errorf(
			"validation error: unknown cluster %q; defined clusters: %s",
			selector,
			strings.Join(sortedClusterNames(c.Clusters), ", "),
		)
	}

	return selector, nil
}

func sortedClusterNames(clusters map[string]config.Cluster) []string {
	names := make([]string, 0, len(clusters))
	for name := range clusters {
		names = append(names, name)
	}

	sort.Strings(names)

	return names
}

func validateConfiguredCluster(
	cmd *cobra.Command,
	v configuredValidationContext,
	env validationEnvironment,
	name, override, imageRoot string,
	deep bool,
) (*manifestReport, string, error) {
	cl := v.config.Clusters[name]

	path, err := resolveLegacyPath(cl.Manifest, v.cwd)
	if err != nil {
		return nil, "", err
	}

	if !isRegularFile(path) {
		if override != "" {
			validationClusterLog(cmd, "skipping manifest check in favour of --manifest", name)
			return nil, "", nil
		}

		return nil, fmt.Sprintf("clusters.%s.manifest does not exist: %s", name, path), nil
	}

	validationLog(cmd, "cluster manifest found", name, path)

	addon, err := validatorAddons(cmd, env, name)
	if err != nil {
		return nil, "", err
	}

	expected := name
	if cl.CAPIName != "" {
		expected = cl.CAPIName
	}

	paths := []string{path}

	checkErr := checkConfiguredSet(
		paths,
		name,
		cl,
		addon,
		imageRoot,
		expected,
		v.config.Global.BaseImage,
		v.lock,
		deep,
	)
	if isPathIOError(checkErr) {
		return nil, legacyIOFromError(checkErr).Error(), nil
	}

	report := makeManifestReport(name, paths, checkErr)

	return &report, "", nil
}

func validateManifestOverride(
	cmd *cobra.Command,
	v configuredValidationContext,
	env validationEnvironment,
	override, imageRoot string,
	deep bool,
) (*manifestReport, string, error) {
	path, err := resolveLegacyPath(override, v.cwd)
	if err != nil {
		return nil, "", err
	}

	if !isRegularFile(path) {
		return nil, "--manifest does not exist: " + path, nil
	}

	addon, err := validatorAddons(cmd, env, "")
	if err != nil {
		return nil, "", err
	}

	paths := []string{path}

	checkErr := checkManifestSet(paths, addon, imageRoot, "", deep)
	if isPathIOError(checkErr) {
		return nil, legacyIOFromError(checkErr).Error(), nil
	}

	report := makeManifestReport("--manifest", paths, checkErr)

	return &report, "", nil
}

func isRegularFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

func validatorAddons(
	cmd *cobra.Command,
	env validationEnvironment,
	cluster string,
) (string, error) {
	if !env.haveConfig {
		return "", nil
	}

	addon, _ := cmd.Flags().GetString("addons-dir")
	if addon != "" || cmd.Flags().Changed("addons-dir") {
		return resolveLegacyPath(addon, env.base)
	}

	if cluster == "" {
		return "", nil
	}

	cl, ok := env.config.Clusters[cluster]
	if !ok {
		return "", nil
	}

	candidate, err := resolveLegacyPath(
		config.JoinPath(config.ParentPath(cl.Manifest), "addons"),
		env.base,
	)
	if err != nil {
		return "", err
	}

	if st, err := os.Stat(candidate); err == nil && st.IsDir() {
		return candidate, nil
	}

	return "", nil
}

func checkConfiguredSet(
	paths []string,
	name string,
	cl config.Cluster,
	addon, imageRoot, expected, baseImage string,
	lock []byte,
	deep bool,
) error {
	checkErr := checkManifestCore(paths, addon, expected)
	checkErr = mergeValidationIssues(
		checkErr,
		validation.CheckTopology(paths, name, cl, lock),
	)

	checkErr = mergeValidationIssues(
		checkErr,
		validation.CheckTemplates(paths, name, cl, baseImage, lock),
	)
	if deep {
		checkErr = mergeValidationIssues(checkErr, validation.CheckImageFiles(paths, imageRoot))
	}

	return checkErr
}

func checkManifestSet(paths []string, addon, imageRoot, expected string, deep bool) error {
	checkErr := checkManifestCore(paths, addon, expected)
	if deep {
		checkErr = mergeValidationIssues(checkErr, validation.CheckImageFiles(paths, imageRoot))
	}

	return checkErr
}

func checkManifestCore(paths []string, addon, expected string) error {
	objects, duplicates, err := validation.ParseManifestSet(paths)
	if err != nil {
		return err
	}

	if err := checkSupportedManifestKinds(objects); err != nil {
		return err
	}

	issues := make(validation.ManifestError, 0, len(duplicates))
	if err := accumulateValidationIssues(&issues, validation.CheckSchemas(paths)); err != nil {
		return err
	}

	if err := accumulateValidationIssues(&issues, validation.CheckReferences(paths)); err != nil {
		return err
	}

	issues = append(issues, duplicates...)
	if err := accumulateValidationIssues(
		&issues,
		validation.CheckSelectedManifestTopology(paths, expected),
	); err != nil {
		return err
	}

	if err := accumulateValidationIssues(&issues, validation.CheckAddons(paths, addon)); err != nil {
		return err
	}

	if len(issues) != 0 {
		return issues
	}

	return nil
}

func accumulateValidationIssues(issues *validation.ManifestError, err error) error {
	if err == nil {
		return nil
	}

	var found validation.ManifestError
	if errors.As(err, &found) {
		*issues = append(*issues, found...)
		return nil
	}

	return err
}

func checkSupportedManifestKinds(objects []validation.Object) error {
	for _, object := range objects {
		switch object.Kind {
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
			return fmt.Errorf("unsupported manifest kind %s", object.Kind)
		}
	}

	return nil
}

func manifestReportProblems(reports []manifestReport) []string {
	problems := make([]string, 0)
	for _, r := range reports {
		problems = append(problems, r.Problems...)
	}

	return problems
}

func validationProblems(report validationReport) []string {
	problems := make([]string, 0, len(report.Problems))
	problems = append(problems, report.Problems...)
	problems = append(problems, manifestReportProblems(report.Manifests)...)

	return problems
}

func configurationOK(problems []string) bool {
	for _, problem := range problems {
		if !strings.HasPrefix(problem, "clusters.") || !strings.Contains(problem, "does not exist") {
			return false
		}
	}

	return true
}

func reportValidation(cmd *cobra.Command, report validationReport) error {
	var reportErr error
	if !report.OK {
		reportErr = fmt.Errorf(
			"validation error: %s",
			strings.Join(validationProblems(report), "; "),
		)
	}

	if wantsJSON(cmd) {
		if err := printJSON(cmd, report); err != nil {
			return errors.Join(reportErr, err)
		}
	} else {
		if configurationOK(report.Problems) {
			if _, err := fmt.Fprintf(
				cmd.OutOrStdout(),
				"Configuration valid: %s\nDependency lock valid: %s\n  %d cluster(s): %s (default: %s)\n  lock pins %d artifact(s) and %d OCI image(s)\n",
				report.Config,
				report.Lock,
				len(report.Clusters),
				strings.Join(report.Clusters, ", "),
				report.DefaultCluster,
				report.LockArtifacts,
				report.LockOCIImages,
			); err != nil {
				return errors.Join(reportErr, err)
			}
		}

		for _, r := range report.Manifests {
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

func legacyPathKey(path string) string {
	absolute := strings.HasPrefix(path, "/")
	parts := strings.Split(path, "/")

	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}

		kept = append(kept, part)
	}

	key := strings.Join(kept, "/")
	if absolute {
		return "/" + key
	}

	return key
}

func dedupeLegacyPaths(paths []string) []string {
	if len(paths) < 2 {
		return paths
	}

	seen := make(map[string]bool, len(paths))

	unique := make([]string, 0, len(paths))
	for _, path := range paths {
		key := legacyPathKey(path)
		if seen[key] {
			continue
		}

		seen[key] = true

		unique = append(unique, path)
	}

	return unique
}

func makeManifestReport(label string, paths []string, checkErr error) manifestReport {
	paths = dedupeLegacyPaths(paths)
	objects, _, _ := validation.ParseManifestSet(paths)

	report := manifestReport{label, paths, len(objects), checkErr == nil, []string{}}
	if checkErr != nil {
		if issues, ok := errors.AsType[validation.ManifestError](checkErr); ok {
			report.Problems = append(report.Problems, issues...)
		} else {
			issue := checkErr.Error()
			if len(paths) != 0 && !strings.HasPrefix(issue, paths[0]+":") {
				issue = paths[0] + ": " + issue
			}

			report.Problems = append(report.Problems, issue)
		}
	}

	return report
}

func reportManifestValidation(cmd *cobra.Command, report manifestReport) error {
	var reportErr error
	if !report.OK {
		reportErr = fmt.Errorf(
			"validation error: %s:\n  - %s",
			report.Cluster,
			strings.Join(report.Problems, "\n  - "),
		)
	}

	if wantsJSON(cmd) {
		if err := printJSON(cmd, report); err != nil {
			return errors.Join(reportErr, err)
		}
	} else if err := printManifest(cmd, report); err != nil {
		return errors.Join(reportErr, err)
	}

	if !report.OK {
		return reportErr
	}

	return nil
}

type manifestInvocation struct {
	config     config.Config
	haveConfig bool
	configPath string
	configBase string
	cwd        string
}

type manifestSelection struct {
	paths         []string
	cluster       string
	explicitPaths bool
}

// validateManifests checks CAPI manifests, optionally against a configuration.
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

	env := validationEnvironment{
		config:     inv.config,
		haveConfig: inv.haveConfig,
		base:       inv.configBase,
	}

	addon, err := validatorAddons(cmd, env, selection.cluster)
	if err != nil {
		return err
	}

	deep, _ := cmd.Flags().GetBool("deep")

	var checkErr error
	if inv.haveConfig {
		checkErr, err = validateConfiguredManifests(inv, selection, addon, deep)
		if err != nil {
			return err
		}
	} else {
		checkErr = checkManifestSet(selection.paths, addon, manifestImageSearchRoot(inv), "", deep)
	}

	if isPathIOError(checkErr) {
		return legacyIOFromError(checkErr)
	}

	label := selection.cluster
	if label == "" {
		label = "manifests"
	}

	return reportManifestValidation(cmd, makeManifestReport(label, selection.paths, checkErr))
}

func validateConfiguredManifests(
	inv manifestInvocation,
	selection manifestSelection,
	addon string,
	deep bool,
) (checkErr, resultErr error) {
	lockPath, err := configuredManifestLockPath(inv, selection)
	if err != nil {
		return nil, err
	}

	raw, _, err := loadValidationLock(lockPath)
	if err != nil {
		return nil, err
	}

	cl := inv.config.Clusters[selection.cluster]

	expected := selection.cluster
	if cl.CAPIName != "" {
		expected = cl.CAPIName
	}

	paths := selection.paths
	checkErr = checkManifestCore(paths, addon, expected)
	checkErr = mergeValidationIssues(
		checkErr,
		validation.CheckTopology(paths, selection.cluster, cl, raw),
	)

	checkErr = mergeValidationIssues(
		checkErr,
		validation.CheckTemplates(paths, selection.cluster, cl, inv.config.Global.BaseImage, raw),
	)
	if deep {
		checkErr = mergeValidationIssues(
			checkErr,
			validation.CheckImageFiles(paths, manifestImageSearchRoot(inv)),
		)
	}

	return checkErr, nil
}

func configuredManifestLockPath(
	inv manifestInvocation,
	selection manifestSelection,
) (string, error) {
	if selection.explicitPaths {
		return resolveLegacyPath(inv.config.Management.LockFile, inv.configBase)
	}

	return lockPathForConfig(inv.config.Management.LockFile, inv.configPath), nil
}

func manifestImageSearchRoot(inv manifestInvocation) string {
	if !inv.haveConfig {
		return ""
	}

	return validationImageRoot(inv.config.Global.BaseImage, inv.configBase)
}

func loadManifestInvocation(cmd *cobra.Command) (manifestInvocation, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return manifestInvocation{}, err
	}

	explicit, _ := cmd.Flags().GetString("config")
	if explicit != "" {
		c, path, err := config.Discover(explicit, cwd)
		if err != nil {
			return manifestInvocation{}, err
		}

		return manifestInvocation{
			config:     c,
			haveConfig: true,
			configPath: path,
			configBase: config.ParentPath(path),
			cwd:        cwd,
		}, nil
	}

	c, path, err := config.Discover("", cwd)
	if err != nil {
		return manifestInvocation{cwd: cwd}, nil
	}

	if _, ok := c.Clusters[c.DefaultCluster]; !ok || c.DefaultCluster == "" {
		return manifestInvocation{cwd: cwd}, nil
	}

	return manifestInvocation{
		config:     c,
		haveConfig: true,
		configPath: path,
		configBase: config.ParentPath(path),
		cwd:        cwd,
	}, nil
}

func resolveManifestSelection(
	cmd *cobra.Command,
	inv manifestInvocation,
	args []string,
) (manifestSelection, error) {
	selection := manifestSelection{paths: make([]string, 0, len(args))}
	if err := selectManifestCluster(cmd, inv, &selection); err != nil {
		return selection, err
	}

	for _, p := range args {
		resolved, err := resolveLegacyPath(p, inv.cwd)
		if err != nil {
			return selection, err
		}

		selection.paths = append(selection.paths, resolved)
	}

	selection.explicitPaths = len(selection.paths) != 0

	selection.paths = dedupeLegacyPaths(selection.paths)
	if inv.haveConfig && !selection.explicitPaths {
		paths, err := configuredManifestPaths(inv, selection.cluster)
		if err != nil {
			return selection, err
		}

		selection.paths = paths
	}

	if !inv.haveConfig && !selection.explicitPaths {
		return selection, fmt.Errorf(
			"validation error: no manifest paths given and no k8labs.yaml found to name one",
		)
	}

	return selection, nil
}

func selectManifestCluster(cmd *cobra.Command, inv manifestInvocation, selection *manifestSelection) error {
	if !inv.haveConfig {
		return nil
	}

	selector, err := selectedValidationCluster(cmd, inv.config)
	if err != nil {
		return err
	}

	selection.cluster = selector

	return nil
}

func configuredManifestPaths(inv manifestInvocation, cluster string) ([]string, error) {
	selected, err := resolveLegacyPath(inv.config.Clusters[cluster].Manifest, inv.configBase)
	if err != nil {
		return nil, err
	}

	paths := []string{selected}
	seen := map[string]bool{legacyPathKey(selected): true}

	names := make([]string, 0, len(inv.config.Clusters))
	for name := range inv.config.Clusters {
		if name != cluster {
			names = append(names, name)
		}
	}

	sort.Strings(names)

	for _, name := range names {
		path, err := resolveLegacyPath(inv.config.Clusters[name].Manifest, inv.configBase)
		if err != nil {
			return nil, err
		}

		key := legacyPathKey(path)
		if !seen[key] && isRegularFile(path) {
			paths = append(paths, path)
			seen[key] = true
		}
	}

	return paths, nil
}

func loadValidationLock(path string) ([]byte, cache.Inventory, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, cache.Inventory{}, fmt.Errorf("lock file error: failed to read %s", path)
	}

	if _, err := lockfile.Canonical(raw); err != nil {
		return nil, cache.Inventory{}, fmt.Errorf("lock file error: failed to parse %s", path)
	}

	problems, schemaInvalid := validateLegacyLockDocument(raw)
	if schemaInvalid {
		return nil, cache.Inventory{}, fmt.Errorf("lock file error: invalid %s", path)
	}

	if len(problems) != 0 {
		return nil, cache.Inventory{}, fmt.Errorf(
			"lock file error: invalid %s\n  - %s",
			path,
			strings.Join(problems, "\n  - "),
		)
	}

	inventory, err := cache.ReadInventory(raw)
	if err != nil {
		return nil, cache.Inventory{}, fmt.Errorf("lock file error: invalid %s", path)
	}

	if err := lockfile.Validate(raw); err != nil {
		return nil, cache.Inventory{}, fmt.Errorf("lock file error: invalid %s", path)
	}

	return raw, inventory, nil
}

const lockVersionField = "version"

type legacyLockFields struct {
	schemaVersion  uint64
	fedoraRelease  string
	fedoraKernel   string
	kubeVersion    string
	kubeCRIO       string
	kubeCrun       string
	kubeCNI        string
	ciliumVersion  string
	ciliumGateway  string
	clusterAPIVer  string
	certVersion    string
	certURL        string
	certSHA        string
	providerVer    string
	providerCommit string
	providerURL    string
	providerSHA    string
	providerImage  string
	providerPlat   string
	kindVersion    string
	kindNodeImage  string
	packerVersion  string
	cloudVersion   string
}

func validateLegacyLockDocument(raw []byte) ([]string, bool) {
	var value any
	if err := yaml.Unmarshal(raw, &value); err != nil {
		return nil, true
	}

	document, ok := value.(map[string]any)
	if !ok {
		return nil, true
	}

	if err := lockfile.CheckSchema(document); err != nil {
		return nil, true
	}

	fields, ok := requiredLegacyLockFields(document)
	if !ok {
		return nil, true
	}

	extras, ok := decodeLegacyLockExtras(raw)
	if !ok {
		return nil, true
	}

	problems := validateLegacyLockProblems(fields, extras)

	return problems, false
}

func requiredLegacyLockFields(document map[string]any) (legacyLockFields, bool) {
	fields, ok := requiredLegacyLockCore(document)
	if !ok {
		return fields, false
	}

	if !readLockToolFields(document, &fields) {
		return fields, false
	}

	return fields, true
}

func requiredLegacyLockCore(document map[string]any) (legacyLockFields, bool) {
	var fields legacyLockFields
	if !readLockUint(document, "schema_version", &fields.schemaVersion) {
		return fields, false
	}

	if !readLockGroup(document, "fedora", map[string]*string{
		"release": &fields.fedoraRelease,
		"kernel":  &fields.fedoraKernel,
	}) {
		return fields, false
	}

	if !readLockKubernetes(document, &fields) {
		return fields, false
	}

	if !readLockGroup(document, "cilium", map[string]*string{
		lockVersionField: &fields.ciliumVersion,
		"gateway_api":    &fields.ciliumGateway,
	}) {
		return fields, false
	}

	if !readLockGroup(document, "cluster_api", map[string]*string{
		lockVersionField: &fields.clusterAPIVer,
	}) {
		return fields, false
	}

	if !readLockCertManager(document, &fields) {
		return fields, false
	}

	if !readLockProvider(document, &fields) {
		return fields, false
	}

	return fields, true
}

func readLockToolFields(document map[string]any, fields *legacyLockFields) bool {
	if !readLockGroup(document, "kind", map[string]*string{
		lockVersionField: &fields.kindVersion,
		"node_image":     &fields.kindNodeImage,
	}) {
		return false
	}

	if !readLockGroup(document, "packer", map[string]*string{
		lockVersionField: &fields.packerVersion,
	}) {
		return false
	}

	return readLockGroup(document, "cloud_hypervisor", map[string]*string{
		lockVersionField: &fields.cloudVersion,
	})
}

func readLockGroup(document map[string]any, group string, targets map[string]*string) bool {
	mapping, ok := lockMap(document, group)
	return ok && readLockStrings(mapping, targets)
}

func readLockKubernetes(document map[string]any, fields *legacyLockFields) bool {
	kubernetes, ok := lockMap(document, "kubernetes")
	if !ok {
		return false
	}

	return readLockStrings(kubernetes, map[string]*string{
		lockVersionField: &fields.kubeVersion,
		"cri_o":          &fields.kubeCRIO,
		"crun":           &fields.kubeCrun,
		"cni_plugins":    &fields.kubeCNI,
	})
}

func readLockCertManager(document map[string]any, fields *legacyLockFields) bool {
	certManager, ok := lockMap(document, "cert_manager")
	if !ok || !readLockStrings(certManager, map[string]*string{lockVersionField: &fields.certVersion}) {
		return false
	}

	manifest, ok := lockMap(certManager, "manifest")

	return ok && readLockStrings(manifest, map[string]*string{
		"url":    &fields.certURL,
		"sha256": &fields.certSHA,
	})
}

func readLockProvider(document map[string]any, fields *legacyLockFields) bool {
	provider, ok := lockMap(document, "cluster_api_hypervisor")
	if !ok || !readLockStrings(provider, map[string]*string{
		lockVersionField: &fields.providerVer,
		"commit":         &fields.providerCommit,
	}) {
		return false
	}

	source, ok := lockMap(provider, "source")
	if !ok || !readLockStrings(source, map[string]*string{
		"url":    &fields.providerURL,
		"sha256": &fields.providerSHA,
	}) {
		return false
	}

	image, ok := lockMap(provider, "image")

	return ok && readLockStrings(image, map[string]*string{
		"reference": &fields.providerImage,
		"platform":  &fields.providerPlat,
	})
}

func lockMap(document map[string]any, key string) (map[string]any, bool) {
	value, ok := document[key].(map[string]any)
	return value, ok
}

func readLockUint(document map[string]any, key string, target *uint64) bool {
	value, ok := document[key]
	if !ok {
		return false
	}

	switch number := value.(type) {
	case int:
		if number < 0 {
			return false
		}

		*target = uint64(number)

		return true
	case int64:
		if number < 0 {
			return false
		}

		*target = uint64(number)

		return true
	case uint64:
		*target = number
		return true
	default:
		return false
	}
}

func readLockStrings(document map[string]any, targets map[string]*string) bool {
	for key, target := range targets {
		value, ok := document[key].(string)
		if !ok {
			return false
		}

		*target = value
	}

	return true
}

func validateLegacyLockProblems(fields legacyLockFields, extras legacyLockExtras) []string {
	var problems []string
	if fields.schemaVersion != 2 {
		problems = append(problems, fmt.Sprintf(
			"schema_version %d is not supported; this build requires 2",
			fields.schemaVersion,
		))
	}

	problems = appendNonEmptyLockStrings(problems, fields)
	problems = appendLockDigestProblems(problems, fields)
	problems = appendLockReferenceProblems(problems, fields)
	problems = appendOCIImageProblems(problems, extras.images)
	artifactIDs := map[string]bool{}
	problems = appendArtifactProblems(problems, "artifacts", extras.artifacts, artifactIDs)
	problems = appendArtifactProblems(
		problems,
		"guest_upgrade_artifacts",
		extras.guestArtifacts,
		artifactIDs,
	)
	problems = appendUpgradeStageProblems(problems, extras.matrix, artifactIDs)
	problems = appendKernelComparisonProblems(problems, extras.kernel)

	return problems
}

func appendNonEmptyLockStrings(problems []string, fields legacyLockFields) []string {
	for _, entry := range []struct{ location, value string }{
		{"fedora.release", fields.fedoraRelease},
		{"fedora.kernel", fields.fedoraKernel},
		{"kubernetes.version", fields.kubeVersion},
		{"kubernetes.cri_o", fields.kubeCRIO},
		{"kubernetes.crun", fields.kubeCrun},
		{"kubernetes.cni_plugins", fields.kubeCNI},
		{"cilium.version", fields.ciliumVersion},
		{"cluster_api.version", fields.clusterAPIVer},
		{"cert_manager.version", fields.certVersion},
		{"kind.version", fields.kindVersion},
		{"kind.node_image", fields.kindNodeImage},
		{"packer.version", fields.packerVersion},
		{"cloud_hypervisor.version", fields.cloudVersion},
	} {
		if strings.TrimSpace(entry.value) == "" {
			problems = append(problems, entry.location+" must be a non-empty string")
		}
	}

	return problems
}

func appendLockDigestProblems(problems []string, fields legacyLockFields) []string {
	problems = appendLockDigestReference(problems, "kind.node_image", fields.kindNodeImage)
	problems = appendLockDigestReference(
		problems,
		"cluster_api_hypervisor.image.reference",
		fields.providerImage,
	)

	return problems
}

func appendLockDigestReference(problems []string, location, reference string) []string {
	const marker = "@sha256:"

	index := strings.LastIndex(reference, marker)
	if index < 0 {
		return append(problems, location+" must be pinned by a sha256 digest")
	}

	return appendLockSHA256(problems, location+" digest", reference[index+len(marker):])
}

func appendLockSHA256(problems []string, location, digest string) []string {
	if len(digest) != 64 || !lowerHex(digest) {
		return append(problems, location+" must be a lowercase hexadecimal SHA-256 digest")
	}

	return problems
}

func lowerHex(value string) bool {
	for _, character := range value {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}

	return true
}

func appendLockReferenceProblems(problems []string, fields legacyLockFields) []string {
	if len(fields.providerCommit) != 40 || !lowerHex(fields.providerCommit) {
		problems = append(
			problems,
			"cluster_api_hypervisor.commit must be a full lowercase 40-character Git commit",
		)
	}

	if !strings.HasPrefix(fields.providerURL, "https://") || len(fields.providerURL) <= len("https://") {
		problems = append(problems, "cluster_api_hypervisor.source.url must use HTTPS")
	}

	problems = appendLockSHA256(
		problems,
		"cluster_api_hypervisor.source.sha256",
		fields.providerSHA,
	)
	if fields.providerPlat != "linux/amd64" {
		problems = append(
			problems,
			"cluster_api_hypervisor.image.platform must be linux/amd64",
		)
	}

	if !strings.HasPrefix(fields.certURL, "https://") || len(fields.certURL) <= len("https://") {
		problems = append(problems, "cert_manager.manifest.url must use HTTPS")
	}

	problems = appendLockSHA256(problems, "cert_manager.manifest.sha256", fields.certSHA)

	return problems
}

type legacyLockExtras struct {
	kernel         *legacyKernelDoc
	images         []legacyOCIDoc
	artifacts      []legacyArtifactDoc
	guestArtifacts []legacyArtifactDoc
	matrix         []legacyUpgradeStageDoc
}

type legacyLockExtrasDoc struct {
	KernelComparison        *legacyKernelDoc        `yaml:"kernel_comparison"`
	OCIImages               []legacyOCIDoc          `yaml:"oci_images"`
	Artifacts               []legacyArtifactDoc     `yaml:"artifacts"`
	GuestUpgradeArtifacts   []legacyArtifactDoc     `yaml:"guest_upgrade_artifacts"`
	KubernetesUpgradeMatrix []legacyUpgradeStageDoc `yaml:"kubernetes_upgrade_matrix"`
}

type legacyKernelDoc struct {
	Stock  *legacyStockKernelDoc  `yaml:"stock"`
	Custom *legacyCustomKernelDoc `yaml:"custom"`
}

type legacyStockKernelDoc struct {
	Version *string        `yaml:"version"`
	Source  *string        `yaml:"source"`
	RPMs    []legacyRPMDoc `yaml:"rpms"`
}

type legacyRPMDoc struct {
	ID     *string `yaml:"id"`
	URL    *string `yaml:"url"`
	SHA256 *string `yaml:"sha256"`
}

type legacyCustomKernelDoc struct {
	Version          *string `yaml:"version"`
	SourceCommit     *string `yaml:"source_commit"`
	SourceDescribe   *string `yaml:"source_describe"`
	BaseConfig       *string `yaml:"base_config"`
	BaseConfigSHA256 *string `yaml:"base_config_sha256"`
	ConfigFragment   *string `yaml:"config_fragment"`
}

type legacyOCIDoc struct {
	ID        *string `yaml:"id"`
	CachePath *string `yaml:"cache_path"`
	Reference *string `yaml:"reference"`
	Platform  *string `yaml:"platform"`
}

type legacyArtifactDoc struct {
	ID        *string `yaml:"id"`
	CachePath *string `yaml:"cache_path"`
	SHA256    *string `yaml:"sha256"`
	URL       *string `yaml:"url"`
	Component *string `yaml:"component"`
	Version   *string `yaml:"version"`
}

type legacyUpgradeStageDoc struct {
	Kubernetes           *string `yaml:"kubernetes"`
	KubeletArtifact      *string `yaml:"kubelet_artifact"`
	ControlPlaneArtifact *string `yaml:"control_plane_artifact"`
	CRIO                 *string `yaml:"cri_o"`
	CRIOArtifact         *string `yaml:"cri_o_artifact"`
}

func decodeLegacyLockExtras(raw []byte) (legacyLockExtras, bool) {
	var document legacyLockExtrasDoc
	if err := yaml.Unmarshal(raw, &document); err != nil {
		return legacyLockExtras{}, false
	}

	if !validLegacyLockExtras(&document) {
		return legacyLockExtras{}, false
	}

	return legacyLockExtras{
		kernel:         document.KernelComparison,
		images:         document.OCIImages,
		artifacts:      document.Artifacts,
		guestArtifacts: document.GuestUpgradeArtifacts,
		matrix:         document.KubernetesUpgradeMatrix,
	}, true
}

func validLegacyLockExtras(document *legacyLockExtrasDoc) bool {
	if !validKernelComparison(document.KernelComparison) {
		return false
	}

	for index := range document.OCIImages {
		image := &document.OCIImages[index]
		if !allLockStringsPresent(image.ID, image.CachePath, image.Reference, image.Platform) {
			return false
		}
	}

	for index := range document.Artifacts {
		if !validArtifactDoc(&document.Artifacts[index]) {
			return false
		}
	}

	for index := range document.GuestUpgradeArtifacts {
		if !validArtifactDoc(&document.GuestUpgradeArtifacts[index]) {
			return false
		}
	}

	for index := range document.KubernetesUpgradeMatrix {
		stage := &document.KubernetesUpgradeMatrix[index]
		if !allLockStringsPresent(
			stage.Kubernetes,
			stage.KubeletArtifact,
			stage.ControlPlaneArtifact,
			stage.CRIO,
			stage.CRIOArtifact,
		) {
			return false
		}
	}

	return true
}

func validArtifactDoc(artifact *legacyArtifactDoc) bool {
	return allLockStringsPresent(
		artifact.ID,
		artifact.CachePath,
		artifact.SHA256,
		artifact.URL,
	)
}

func validKernelComparison(kernel *legacyKernelDoc) bool {
	if kernel == nil {
		return true
	}

	if kernel.Stock == nil || kernel.Custom == nil {
		return false
	}

	stock := kernel.Stock

	custom := kernel.Custom
	if !allLockStringsPresent(stock.Version, stock.Source) ||
		!allLockStringsPresent(
			custom.Version,
			custom.SourceCommit,
			custom.SourceDescribe,
			custom.BaseConfig,
			custom.BaseConfigSHA256,
			custom.ConfigFragment,
		) {
		return false
	}

	for index := range stock.RPMs {
		rpm := &stock.RPMs[index]
		if !allLockStringsPresent(rpm.ID, rpm.URL, rpm.SHA256) {
			return false
		}
	}

	return true
}

func allLockStringsPresent(values ...*string) bool {
	for _, value := range values {
		if value == nil {
			return false
		}
	}

	return true
}

func appendOCIImageProblems(problems []string, images []legacyOCIDoc) []string {
	seen := map[string]bool{}

	for index := range images {
		image := &images[index]

		id := *image.ID
		if seen[id] {
			problems = append(problems, "duplicate OCI image id: "+id)
		}

		seen[id] = true
		location := fmt.Sprintf("oci_images[%d]", index)

		problems = appendLockDigestReference(problems, location+".reference", *image.Reference)
		if *image.Platform != "linux/amd64" {
			problems = append(problems, location+".platform must be linux/amd64")
		}

		problems = appendLockRelativePath(problems, location+".cache_path", *image.CachePath)
	}

	return problems
}

func appendLockRelativePath(problems []string, location, path string) []string {
	if strings.TrimSpace(path) == "" || filepath.IsAbs(path) || containsParentComponent(path) {
		return append(
			problems,
			location+" must be a non-empty relative path that stays inside the cache",
		)
	}

	return problems
}

func containsParentComponent(path string) bool {
	for _, component := range strings.Split(filepath.ToSlash(path), "/") {
		if component == ".." {
			return true
		}
	}

	return false
}

func appendArtifactProblems(
	problems []string,
	group string,
	artifacts []legacyArtifactDoc,
	seenIDs map[string]bool,
) []string {
	seenPaths := map[string]bool{}

	for index := range artifacts {
		artifact := &artifacts[index]
		location := fmt.Sprintf("%s[%d]", group, index)

		id := *artifact.ID
		switch {
		case strings.TrimSpace(id) == "":
			problems = append(problems, location+".id must be a non-empty string")
		case seenIDs[id]:
			problems = append(problems, "duplicate artifact id: "+id)
		default:
			seenIDs[id] = true
		}

		cachePath := *artifact.CachePath
		if seenPaths[cachePath] {
			problems = append(problems, "duplicate artifact cache path: "+cachePath)
		}

		seenPaths[cachePath] = true
		problems = appendLockRelativePath(problems, location+".cache_path", cachePath)
		problems = appendLockSHA256(problems, location+".sha256", *artifact.SHA256)
		problems = appendLockURL(problems, location+".url", *artifact.URL)
	}

	return problems
}

func appendLockURL(problems []string, location, value string) []string {
	if !strings.HasPrefix(value, "https://") || len(value) <= len("https://") {
		return append(problems, location+" must use HTTPS")
	}

	return problems
}

func appendUpgradeStageProblems(
	problems []string,
	stages []legacyUpgradeStageDoc,
	artifactIDs map[string]bool,
) []string {
	for index := range stages {
		stage := &stages[index]
		location := fmt.Sprintf("kubernetes_upgrade_matrix[%d]", index)

		for _, reference := range []struct {
			field string
			value string
		}{
			{"kubelet_artifact", *stage.KubeletArtifact},
			{"control_plane_artifact", *stage.ControlPlaneArtifact},
			{"cri_o_artifact", *stage.CRIOArtifact},
		} {
			if !artifactIDs[reference.value] {
				problems = append(
					problems,
					location+"."+reference.field+" must reference a locked artifact",
				)
			}
		}

		if strings.TrimSpace(*stage.Kubernetes) == "" || strings.TrimSpace(*stage.CRIO) == "" {
			problems = append(
				problems,
				location+" must name kubernetes and cri_o versions",
			)
		}
	}

	return problems
}

func appendKernelComparisonProblems(problems []string, kernel *legacyKernelDoc) []string {
	if kernel == nil || kernel.Stock == nil {
		return problems
	}

	for index := range kernel.Stock.RPMs {
		rpm := &kernel.Stock.RPMs[index]
		location := fmt.Sprintf("kernel_comparison.stock.rpms[%d]", index)
		problems = appendLockURL(problems, location+".url", *rpm.URL)
		problems = appendLockSHA256(problems, location+".sha256", *rpm.SHA256)
	}

	return problems
}
