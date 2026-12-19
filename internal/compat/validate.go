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
	"github.com/spf13/pflag"

	"github.com/moeryomenko/k8labs/internal/cache"
	"github.com/moeryomenko/k8labs/internal/config"
	"github.com/moeryomenko/k8labs/internal/validation"
)

const (
	addonsDirFlag = "addons-dir"
	manifestFlag  = "manifest"
	pathValueName = "PATH"
)

type legacyPathError struct {
	flag      string
	valueName string
}

func (e legacyPathError) Error() string {
	return fmt.Sprintf(
		"error: a value is required for '--%s <%s>' but none was supplied\n\nFor more information, try '--help'.",
		e.flag,
		e.valueName,
	)
}

type legacyPathValue struct {
	value     *string
	flag      string
	valueName string
}

func (v *legacyPathValue) String() string { return *v.value }

func (v *legacyPathValue) Set(value string) error {
	if value == "" {
		return legacyPathError{flag: v.flag, valueName: v.valueName}
	}

	*v.value = value

	return nil
}
func (*legacyPathValue) Type() string { return "string" }

func validationPathFlag(f *pflag.FlagSet, flag, valueName, usage string) {
	target := ""
	f.Var(&legacyPathValue{value: &target, flag: flag, valueName: valueName}, flag, usage)
}

func installValidationPathErrors(root *cobra.Command) {
	previous := root.FlagErrorFunc()
	root.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		if pathErr, ok := errors.AsType[legacyPathError](err); ok {
			return previous(c, pathErr)
		}

		if required, ok := errors.AsType[*pflag.ValueRequiredError](err); ok {
			if pathErr, ok := validationPathRequired(required.GetSpecifiedName()); ok {
				return previous(c, pathErr)
			}
		}

		return previous(c, err)
	})
}

func validationPathRequired(flag string) (legacyPathError, bool) {
	switch flag {
	case "config", addonsDirFlag, manifestFlag:
		return legacyPathError{flag: flag, valueName: pathValueName}, true
	default:
		return legacyPathError{}, false
	}
}

type legacyUsageError struct{ message string }

func (e legacyUsageError) Error() string { return e.message }

// Usage marks the failure as a CLI usage error.
func (legacyUsageError) Usage() {}

func validateManifestArgs(_ *cobra.Command, args []string) error {
	for _, arg := range args {
		if arg == "" {
			return legacyUsageError{
				message: "error: a value is required for '[PATH]...' but none was supplied\n\nFor more information, try '--help'.",
			}
		}
	}

	return nil
}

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
	encoder := json.NewEncoder(cmd.OutOrStdout())
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)

	return encoder.Encode(value)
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

	override, _ := cmd.Flags().GetString(manifestFlag)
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
		v.selectedCluster,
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
	selectedCluster string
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

	debugConfigLoaded(cmd, configPath, len(c.Clusters))

	selected, err := selectedValidationCluster(cmd, c)
	if err != nil {
		return v, err
	}

	lockPath := lockPathForConfig(c.Management.LockFile, configPath)

	raw, inventory, err := loadValidationLock(lockPath)
	if err != nil {
		return v, err
	}

	debugLockLoaded(cmd, lockPath, len(inventory.Artifacts), len(inventory.Images))

	v = configuredValidationContext{
		config:          c,
		cwd:             cwd,
		configPath:      configPath,
		selectedCluster: selected,
		lock:            raw,
		inventory:       inventory,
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

const explicitEmptyCAPINameSentinel = "__k8labs_explicit_empty_capi_name__"

func validationClusterCAPI(
	cl config.Cluster,
	key string,
) (updated config.Cluster, expected, sentinel string) {
	expected = cl.CAPIObjectName(key)
	if expected != "" {
		return cl, expected, ""
	}

	cl.CAPIName = explicitEmptyCAPINameSentinel

	return cl, explicitEmptyCAPINameSentinel, explicitEmptyCAPINameSentinel
}

func normalizeCAPISentinelError(err error, sentinel string) error {
	if err == nil || sentinel == "" || !strings.Contains(err.Error(), sentinel) {
		return err
	}

	var issues validation.ManifestError
	if errors.As(err, &issues) {
		normalized := make(validation.ManifestError, len(issues))
		for index, issue := range issues {
			normalized[index] = strings.ReplaceAll(issue, sentinel, "")
		}

		return normalized
	}

	return errors.New(strings.ReplaceAll(err.Error(), sentinel, ""))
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

	cl, expected, sentinel := validationClusterCAPI(cl, name)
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

	checkErr = normalizeCAPISentinelError(checkErr, sentinel)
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

	addon, _ := cmd.Flags().GetString(addonsDirFlag)
	if addon != "" || cmd.Flags().Changed(addonsDirFlag) {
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
	return validateManifestOptions(paths, validation.ValidateOptions{
		Cluster:   &cl,
		ConfigKey: name,
		Lock:      lock,
		BaseImage: baseImage,
		Expected:  expected,
		AddonDir:  addon,
		Deep:      deep,
		ImageRoot: imageRoot,
	})
}

func checkManifestSet(paths []string, addon, imageRoot, expected string, deep bool) error {
	return validateManifestOptions(paths, validation.ValidateOptions{
		Expected:  expected,
		AddonDir:  addon,
		Deep:      deep,
		ImageRoot: imageRoot,
	})
}

func validateManifestOptions(paths []string, options validation.ValidateOptions) error {
	objects, _, _, err := validation.ParseManifestSetDetailed(paths)
	if err != nil {
		return err
	}

	if err := checkSupportedManifestKinds(objects); err != nil {
		return err
	}

	_, problems, err := validation.ValidateManifests(paths, options)
	if err != nil {
		return err
	}

	if len(problems) != 0 {
		return problems
	}

	return nil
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
	objects, _, _, _ := validation.ParseManifestSetDetailed(paths)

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
		checkErr, err = validateConfiguredManifests(cmd, inv, selection, addon, deep)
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
	cmd *cobra.Command,
	inv manifestInvocation,
	selection manifestSelection,
	addon string,
	deep bool,
) (checkErr, resultErr error) {
	lockPath, err := configuredManifestLockPath(inv, selection)
	if err != nil {
		return nil, err
	}

	raw, inventory, err := loadValidationLock(lockPath)
	if err != nil {
		return nil, err
	}

	debugLockLoaded(cmd, lockPath, len(inventory.Artifacts), len(inventory.Images))

	cl := inv.config.Clusters[selection.cluster]
	cl, expected, sentinel := validationClusterCAPI(cl, selection.cluster)

	checkErr = checkConfiguredSet(
		selection.paths,
		selection.cluster,
		cl,
		addon,
		manifestImageSearchRoot(inv),
		expected,
		inv.config.Global.BaseImage,
		raw,
		deep,
	)

	return normalizeCAPISentinelError(checkErr, sentinel), nil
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

		debugConfigLoaded(cmd, path, len(c.Clusters))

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

	debugConfigLoaded(cmd, path, len(c.Clusters))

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

	if err := validateLockBytes(path, raw); err != nil {
		return nil, cache.Inventory{}, err
	}

	inventory, err := cache.ReadInventory(raw)
	if err != nil {
		return nil, cache.Inventory{}, fmt.Errorf("lock file error: invalid %s", path)
	}

	return raw, inventory, nil
}
