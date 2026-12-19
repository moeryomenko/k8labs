// verify checks an exported disposable Kind qualification entirely offline.
package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"github.com/moeryomenko/k8labs/internal/experiment/placement"
	"github.com/moeryomenko/k8labs/internal/experiment/preflight"
	qual "github.com/moeryomenko/k8labs/internal/experiment/singleplacement"
)

func artifactPaths() []string {
	return []string{
		"binding.json",
		"result.json",
		"least/observations.json",
		"least/pods-intent.json",
		"least/pods-journal.json",
		"least/ready.json",
		"most/observations.json",
		"most/pods-intent.json",
		"most/pods-journal.json",
		"most/ready.json",
	}
}

var (
	hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)
	uuid  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

func read(root *os.Root, path string, limit int64) ([]byte, error) {
	for _, part := range []string{strings.Split(path, "/")[0], path} {
		info, e := root.Lstat(part)
		if e != nil {
			return nil, e
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("symlink in evidence path")
		}
	}
	f, e := root.Open(path)
	if e != nil {
		return nil, e
	}
	defer func() { _ = f.Close() }()
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() {
		return nil, errors.New("evidence is not a regular file")
	}
	data, e := io.ReadAll(io.LimitReader(f, limit+1))
	if e != nil {
		return nil, e
	}
	if int64(len(data)) > limit {
		return nil, errors.New("evidence exceeds size limit")
	}
	return data, nil
}

func readDir(root *os.Root, name string) ([]os.DirEntry, error) {
	info, err := root.Lstat(name)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("invalid evidence directory")
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	entries, err := f.ReadDir(20)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(entries) >= 20 {
		return nil, errors.New("too many evidence paths")
	}
	return entries, nil
}

// Validate duplicate keys at every level before decoding into Go values.
func jsonValue(d *json.Decoder) error {
	t, e := d.Token()
	if e != nil {
		return e
	}
	delim, ok := t.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for d.More() {
			if err := decodeObjectMember(d, seen); err != nil {
				return err
			}
			if e := jsonValue(d); e != nil {
				return e
			}
		}
		_, e = d.Token()
		return e
	case '[':
		for d.More() {
			if e := jsonValue(d); e != nil {
				return e
			}
		}
		_, e = d.Token()
		return e
	default:
		return errors.New("invalid JSON")
	}
}

func decodeObjectMember(d *json.Decoder, seen map[string]bool) error {
	key, e := d.Token()
	if e != nil {
		return e
	}
	k, ok := key.(string)
	if !ok || seen[k] {
		return errors.New("duplicate JSON key")
	}
	seen[k] = true
	return nil
}

func decode(raw []byte, dst any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if e := jsonValue(d); e != nil {
		return e
	}
	if _, e := d.Token(); e != io.EOF {
		return errors.New("trailing JSON")
	}
	return json.Unmarshal(raw, dst)
}

type binding struct {
	Format       string                   `json:"format"`
	Protocol     string                   `json:"protocol"`
	ClusterUID   string                   `json:"cluster_uid"`
	Namespace    string                   `json:"namespace"`
	NamespaceUID string                   `json:"namespace_uid"`
	RunID        string                   `json:"run_id"`
	OwnerID      string                   `json:"owner_id"`
	Control      preflight.WorkerRef      `json:"control_plane"`
	Workers      []preflight.WorkerRef    `json:"workers"`
	Boots        map[string]string        `json:"worker_boot_ids"`
	Capacity     []preflight.SlotEvidence `json:"capacity"`
	CPU          int64                    `json:"cpu_millicores"`
	Memory       int64                    `json:"memory_bytes"`
	Image        string                   `json:"pause_image"`
	Scheduler    string                   `json:"scheduler_sha256"`
	Default      struct {
		UID        string
		SpecDigest string
	} `json:"default_scheduler"`
}
type journal struct {
	Namespace    string            `json:"namespace"`
	NamespaceUID string            `json:"namespace_uid"`
	RunID        string            `json:"run_id"`
	OwnerID      string            `json:"owner_id"`
	Planned      []string          `json:"planned"`
	Names        []string          `json:"attempted"`
	Created      map[string]string `json:"created"`
	Clean        bool              `json:"cleanup_verified"`
}
type ready struct {
	UID     string `json:"uid"`
	Node    string `json:"node"`
	Phase   string `json:"phase"`
	Image   string `json:"image"`
	ImageID string `json:"image_id"`
	Ready   bool   `json:"ready"`
}
type observed struct {
	Snapshots []placement.Observation `json:"snapshots"`
	Result    placement.Result        `json:"result"`
}

func eqSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	x := append([]string(nil), a...)
	y := append([]string(nil), b...)
	sort.Strings(x)
	sort.Strings(y)
	for i := range x {
		if x[i] == "" || x[i] != y[i] || i > 0 && x[i] == x[i-1] {
			return false
		}
	}
	return true
}
func fail(s string) error { return errors.New(s) }

func verify(dir string) error {
	root, e := os.OpenRoot(dir)
	if e != nil {
		return e
	}
	defer func() { _ = root.Close() }()
	entries, e := readDir(root, ".")
	if e != nil {
		return e
	}
	expected := map[string]bool{
		"binding.json": true,
		"result.json":  true,
		"SHA256SUMS":   true,
		"markers.log":  true,
		"result.txt":   true,
		leastLabel:     true,
		mostLabel:      true,
	}
	if len(entries) != len(expected) {
		return fail("unexpected or incomplete evidence directory")
	}
	if err := validateEvidenceLayout(root, entries, expected); err != nil {
		return err
	}
	sums, e := read(root, "SHA256SUMS", 65536)
	if e != nil {
		return e
	}
	hashes := map[string]string{}
	if err := parseChecksumManifest(sums, hashes); err != nil {
		return err
	}
	files := map[string][]byte{}
	if err := readVerifiedArtifacts(root, hashes, files); err != nil {
		return err
	}
	markers, e := read(root, "markers.log", 65536)
	if e != nil {
		return e
	}
	resultText, e := read(root, "result.txt", 65536)
	if e != nil {
		return e
	}
	if err := validateResultMetadata(resultText); err != nil {
		return err
	}
	pass := map[string]bool{}
	passOrder := []string{}
	markerNodes := map[string]string{}
	var boot, run, ns, nsUID, clusterUID, cpUID string
	for _, line := range strings.Split(strings.TrimSpace(string(markers)), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return fail("invalid marker")
		}
		if fields[0] == "SINGLE-ERROR" || fields[0] == "SINGLE-FAIL" {
			return fail("failure marker")
		}
		if fields[0] == "SINGLE-PASS" {
			if len(fields) != 2 || pass[fields[1]] {
				return fail("duplicate pass marker")
			}
			pass[fields[1]] = true
			passOrder = append(passOrder, fields[1])
			continue
		}
		pairs, err := parseInfoMarker(fields)
		if err != nil {
			return err
		}
		switch {
		case pairs["boot"] != "":
			if boot != "" || pairs["kernel"] == "" {
				return fail("duplicate boot marker")
			}
			boot = pairs["boot"]
		case pairs["run"] != "":
			if run != "" {
				return fail("duplicate run marker")
			}
			run, ns = pairs["run"], pairs["namespace"]
		case pairs["namespace-uid"] != "":
			if nsUID != "" {
				return fail("duplicate namespace marker")
			}
			nsUID, clusterUID = pairs["namespace-uid"], pairs["kube-system-uid"]
		case pairs["worker"] != "":
			if markerNodes[pairs["worker"]] != "" {
				return fail("duplicate worker marker")
			}
			markerNodes[pairs["worker"]] = pairs["uid"]
		case pairs["control-plane"] != "":
			if pairs["control-plane"] != "k8labs-single-control-plane" || cpUID != "" {
				return fail("invalid control-plane marker")
			}
			cpUID = pairs["uid"]
		default:
			return fail("unknown identity marker")
		}
	}
	for _, p := range []string{"tools", "private-docker", "cluster-created", "four-ready-nodes", "qualification-child", "cluster-deleted", "artifact-export", "complete"} {
		if !pass[p] {
			return fmt.Errorf("missing pass marker %s", p)
		}
	}
	if !reflect.DeepEqual(
		passOrder,
		[]string{
			"tools",
			"private-docker",
			"cluster-created",
			"four-ready-nodes",
			"qualification-child",
			"cluster-deleted",
			"artifact-export",
			"complete",
		},
	) {
		return fail("invalid marker order")
	}
	if !uuid.MatchString(boot) || run != "k8labs-"+boot || ns != "k8labs-qualification-"+boot[:8] ||
		!uuid.MatchString(nsUID) ||
		!uuid.MatchString(clusterUID) ||
		!uuid.MatchString(cpUID) ||
		len(markerNodes) != 3 {
		return fail("invalid run identities")
	}
	var b binding
	var result qual.Summary
	if e := decode(files["binding.json"], &b); e != nil {
		return e
	}
	if e := decode(files["result.json"], &result); e != nil {
		return e
	}
	sum := sha256.Sum256(files["binding.json"])
	if b.Format != "k8labs.single-placement-binding/v1" || b.Protocol != "k8labs.disposable-kind-dynamic-cpu/v1" ||
		result.Format != "k8labs.single-placement-qualification/v1" ||
		result.Protocol != b.Protocol ||
		result.BindingSHA256 != hex.EncodeToString(sum[:]) ||
		string(result.ClusterUID) != clusterUID ||
		string(result.NamespaceUID) != nsUID ||
		b.ClusterUID != clusterUID ||
		b.NamespaceUID != nsUID ||
		b.Namespace != ns ||
		b.RunID != run ||
		b.OwnerID != "disposable-"+boot ||
		b.Control.Name != "k8labs-single-control-plane" ||
		string(b.Control.UID) != cpUID ||
		b.Scheduler != qual.SchedulerDigest ||
		b.Image != qual.PauseImage ||
		!uuid.MatchString(b.Default.UID) ||
		!hex64.MatchString(b.Default.SpecDigest) {
		return fail("binding identity mismatch")
	}
	if !result.CleanupVerified || !result.DefaultSchedulerUnchanged || !result.ExternalSchedulerStopped ||
		result.Bound != 12 ||
		result.Rejected != 3 ||
		result.Ready != 12 ||
		!reflect.DeepEqual(result.Profiles, []string{leastLabel, mostLabel}) ||
		result.CPUMillicores != b.CPU ||
		result.MemoryBytes != b.Memory ||
		b.Memory != qual.MemoryBytes {
		return fail("incomplete result")
	}
	workers := []string{"k8labs-single-worker", "k8labs-single-worker2", "k8labs-single-worker3"}
	if err := validateWorkerBindings(markerNodes, boot, nsUID, clusterUID, cpUID, &b); err != nil {
		return err
	}
	cpu, e := qual.SelectCPU(b.Capacity)
	if e != nil {
		return fail("invalid capacity")
	}
	if err := validateNodeCapacity(&b, workers, cpu); err != nil {
		return err
	}
	allUIDs := map[string]bool{}
	for _, profile := range []string{leastLabel, mostLabel} {
		if e = verifyProfile(profile, files, b, workers, allUIDs); e != nil {
			return fmt.Errorf("%s: %w", profile, e)
		}
	}
	return nil
}

func validateNodeCapacity(b *binding, workers []string, cpu int64) error {
	if cpu != b.CPU {
		return fail("invalid capacity")
	}
	names := []string{}
	for _, s := range b.Capacity {
		names = append(names, s.Worker)
	}
	if !eqSet(names, workers) {
		return fail("capacity worker mismatch")
	}
	return nil
}

func readVerifiedArtifacts(root *os.Root, hashes map[string]string, files map[string][]byte) error {
	for _, p := range artifactPaths() {
		raw, e := read(root, p, 1<<20)
		if e != nil {
			return fmt.Errorf("%s: %w", p, e)
		}
		sum := sha256.Sum256(raw)
		if hashes[p] != hex.EncodeToString(sum[:]) {
			return fmt.Errorf("checksum mismatch: %s", p)
		}
		var anyJSON any
		if e = decode(raw, &anyJSON); e != nil {
			return fmt.Errorf("%s: %w", p, e)
		}
		files[p] = raw
	}
	return nil
}

func validateWorkerBindings(markerNodes map[string]string, boot, nsUID, clusterUID, cpUID string, b *binding) error {
	if len(b.Workers) != 3 || len(b.Boots) != 3 {
		return fail("invalid worker binding")
	}
	seen := map[string]bool{clusterUID: true, nsUID: true, cpUID: true}
	for _, w := range b.Workers {
		if !uuid.MatchString(string(w.UID)) || seen[string(w.UID)] || markerNodes[w.Name] != string(w.UID) ||
			b.Boots[w.Name] != boot {
			return fail("worker identity mismatch")
		}
		seen[string(w.UID)] = true
	}
	return nil
}

func parseInfoMarker(fields []string) (map[string]string, error) {
	if fields[0] != "SINGLE-INFO" {
		return nil, fail("unknown marker")
	}
	pairs := map[string]string{}
	for _, f := range fields[1:] {
		k, v, ok := strings.Cut(f, "=")
		if !ok || v == "" || pairs[k] != "" {
			return nil, fail("invalid identity marker")
		}
		pairs[k] = v
	}
	return pairs, nil
}

func parseChecksumManifest(sums []byte, hashes map[string]string) error {
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for sc.Scan() {
		line := sc.Text()
		if len(line) < 67 || line[64:66] != "  " || !hex64.MatchString(line[:64]) {
			return fail("invalid checksum line")
		}
		name := line[66:]
		if hashes[name] != "" {
			return fail("duplicate checksum")
		}
		hashes[name] = line[:64]
	}
	if sc.Err() != nil || len(hashes) != len(artifactPaths()) {
		return fail("invalid checksum manifest")
	}
	return nil
}

func validateEvidenceLayout(root *os.Root, entries []os.DirEntry, expected map[string]bool) error {
	for _, x := range entries {
		if !expected[x.Name()] || x.Type()&os.ModeSymlink != 0 {
			return fail("unexpected evidence path")
		}
	}
	for _, p := range []string{leastLabel, mostLabel} {
		children, e := readDir(root, p)
		if e != nil || len(children) != 4 {
			return fail("invalid profile directory")
		}
		allowed := map[string]bool{
			"observations.json": true,
			"pods-intent.json":  true,
			"pods-journal.json": true,
			"ready.json":        true,
		}
		for _, x := range children {
			if !allowed[x.Name()] || !x.Type().IsRegular() {
				return fail("invalid profile path")
			}
		}
	}
	return nil
}

func validateResultMetadata(resultText []byte) error {
	meta := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(resultText)), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok || meta[k] != "" {
			return fail("invalid result metadata")
		}
		meta[k] = v
	}
	if len(meta) != 4 || meta["mode"] != "cluster" || meta["status"] != "0" ||
		meta["base_sha256"] != "28680fe5b371a5a82ebf43a31926e086a168e59949d03969c5093e7071f90b7f" ||
		!hex64.MatchString(meta["test_sha256"]) {
		return fail("unsuccessful run metadata")
	}
	return nil
}

func verifyProfile(
	profile string,
	files map[string][]byte,
	b binding,
	workers []string,
	allUIDs map[string]bool,
) error {
	var intent, j journal
	var observations observed
	var readiness map[string]ready
	for _, item := range []struct {
		name   string
		target any
	}{{"pods-intent.json", &intent}, {"pods-journal.json", &j}, {"observations.json", &observations}, {"ready.json", &readiness}} {
		if e := decode(files[profile+"/"+item.name], item.target); e != nil {
			return e
		}
	}
	expected := make([]string, 15)
	for i := range expected {
		expected[i] = fmt.Sprintf("placement-%02d", i+1)
	}
	identity := func(x journal) bool {
		return x.Namespace == b.Namespace && x.NamespaceUID == b.NamespaceUID && x.RunID == b.RunID &&
			x.OwnerID == b.OwnerID &&
			eqSet(x.Planned, expected)
	}
	if !identity(intent) || !identity(j) || intent.Clean || len(intent.Names) != 0 || len(intent.Created) != 0 ||
		!j.Clean ||
		!eqSet(j.Names, expected) ||
		len(j.Created) != 15 ||
		len(readiness) != 12 {
		return fail("invalid intent or journal")
	}
	for _, name := range expected {
		uid := j.Created[name]
		if !uuid.MatchString(uid) || allUIDs[uid] {
			return fail("missing or duplicate created UID")
		}
		allUIDs[uid] = true
	}
	return verifyProfileObservations(&b, workers, &j, &observations, readiness)
}

func verifyProfileObservations(
	b *binding,
	workers []string,
	j *journal,
	observations *observed,
	readiness map[string]ready,
) error {
	if err := validateObservedPlacement(workers, j, observations); err != nil {
		return err
	}
	var first map[string]placement.Pod
	for _, snap := range observations.Snapshots {
		if len(snap.Pods) != 15 {
			return fail("unexpected snapshot population")
		}
		counts := map[string]int{}
		current := map[string]placement.Pod{}
		if err := validateSnapshotPods(j, readiness, snap, counts, current); err != nil {
			return err
		}
		for _, w := range workers {
			if counts[w] != 4 {
				return fail("worker distribution mismatch")
			}
		}
		if first == nil {
			first = current
		} else {
			if err := validatePodContinuity(first, current); err != nil {
				return err
			}
		}
	}
	return validateReadyImages(b, j, readiness)
}

func validatePodContinuity(first, current map[string]placement.Pod) error {
	for name, p := range current {
		old := first[name]
		if old.Metadata.Creation != p.Metadata.Creation || old.Spec.Node != p.Spec.Node ||
			scheduledTime(old) != scheduledTime(p) {
			return fail("contradictory observation")
		}
	}
	return nil
}

func validateSnapshotPods(
	j *journal,
	readiness map[string]ready,
	snap placement.Observation,
	counts map[string]int,
	current map[string]placement.Pod,
) error {
	for _, p := range snap.Pods {
		name := p.Metadata.Name
		if j.Created[name] != p.Metadata.UID || current[name].Metadata.UID != "" {
			return fail("snapshot identity mismatch")
		}
		current[name] = p
		if p.Spec.Node != "" {
			r, ok := readiness[name]
			if !ok || r.UID != p.Metadata.UID || r.Node != p.Spec.Node {
				return fail("ready identity mismatch")
			}
			counts[p.Spec.Node]++
		} else if _, ok := readiness[name]; ok {
			return fail("unbound pod reported ready")
		}
	}
	if len(counts) != 3 {
		return fail("worker distribution mismatch")
	}
	return nil
}

func validateObservedPlacement(workers []string, j *journal, observations *observed) error {
	if len(observations.Snapshots) < 2 || len(observations.Snapshots) > 1000 || observations.Snapshots[0].At < 0 {
		return fail("invalid observations")
	}
	observedResult, e := placement.WatchWithControlPlane(j.Created, workers, observations.Snapshots, true)
	if e != nil {
		return fmt.Errorf("watch: %w", e)
	}
	observedResult.Simulated = false
	if observedResult.Bound != 12 || observedResult.Rejected != 3 || observations.Result.Simulated ||
		!reflect.DeepEqual(observedResult, observations.Result) {
		return fail("stored placement result differs from observations")
	}
	return nil
}

func validateReadyImages(b *binding, j *journal, readiness map[string]ready) error {
	for name, r := range readiness {
		if j.Created[name] != r.UID || !r.Ready || r.Phase != "Running" || r.Image != b.Image {
			return fail("invalid ready record")
		}
		valid := false
		for _, id := range []string{"sha256:ee6521f290b2168b6e0935a181d4cff9be1ac3f505666ef0e3c98fae8199917a", "sha256:7c38f24774e3cbd906d2d33c38354ccf787635581c122965132c9bd309754d4a", "sha256:873ed75102791e5b0b8a7fcd41606c92fcec98d56d05ead4ac5131650004c136"} {
			if strings.HasSuffix(r.ImageID, id) {
				valid = true
			}
		}
		if !valid {
			return fail("ready image digest mismatch")
		}
	}
	return nil
}

func scheduledTime(p placement.Pod) string {
	for _, c := range p.Status.Conditions {
		if c.Type == "PodScheduled" && c.Status == "True" {
			return c.Transition.String()
		}
	}
	return ""
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: verify EVIDENCE_DIRECTORY")
		os.Exit(2)
	}
	if e := verify(os.Args[1]); e != nil {
		fmt.Fprintln(os.Stderr, "verification failed:", e)
		os.Exit(1)
	}
	fmt.Println(
		"Verified internally consistent disposable Kind placement export (12 bound and 3 CPU-rejected per profile). Self-reported hashes and markers do not authenticate provenance or prove an independent live campaign.",
	)
}
