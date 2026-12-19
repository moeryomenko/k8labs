// Package cpuobserver contains read-only CPU-limits observer primitives.
// Fixture inventory is not proof of live Kubernetes ownership or freshness.
package cpuobserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

type (
	Target     struct{ UID, Namespace, Pod, Container, QoS, Level, CellID, Path string }
	fixturePod struct {
		UID        string             `json:"uid"`
		Namespace  string             `json:"namespace"`
		Pod        string             `json:"pod"`
		Name       string             `json:"name"`
		QoS        string             `json:"qos"`
		QoSClass   string             `json:"qos_class"`
		CellID     string             `json:"cell_id"`
		Containers []fixtureContainer `json:"containers"`
	}
)

type fixtureContainer struct {
	Name      string          `json:"name"`
	Container string          `json:"container"`
	Cgroups   json.RawMessage `json:"cgroups"`
}
type fixtureGroup struct {
	Level string `json:"level"`
	Path  string `json:"path"`
}

var uidPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,255}$`)

func validText(s string) bool {
	return len(s) <= 1024 && utf8.ValidString(s) &&
		strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) && r != '\n' }) < 0
}

func validateTarget(t *Target) error {
	if !uidPattern.MatchString(t.UID) || t.Level == "" || !validText(t.Namespace) || !validText(t.Pod) ||
		!validText(t.Container) ||
		!validText(t.QoS) ||
		!validText(t.Level) ||
		!validText(t.CellID) {
		return errors.New("invalid target identity")
	}

	return validateCgroupPath(t.Path)
}

func validateCgroupPath(cgroupPath string) error {
	if cgroupPath == "" || len(cgroupPath) > 4096 || !utf8.ValidString(cgroupPath) || strings.HasPrefix(cgroupPath, "/") ||
		path.Clean(cgroupPath) != cgroupPath ||
		cgroupPath == "." ||
		cgroupPath == ".." ||
		strings.HasPrefix(cgroupPath, "../") {
		return errors.New("invalid relative cgroup path")
	}

	return nil
}

// ParseFixture accepts the historical pods/items inventory and returns explicit
// targets. Duplicate metric identities fail rather than merge observations.
func ParseFixture(raw []byte) ([]Target, error) {
	pods, podsErr := readFixturePods(raw)
	if podsErr != nil {
		return nil, podsErr
	}

	entries, entriesErr := parseFixturePodEntries(pods)
	if entriesErr != nil {
		return nil, entriesErr
	}

	var targets []Target

	seen := map[string]bool{}
	for i := range entries {
		if err := appendFixturePodTargets(&entries[i], seen, &targets); err != nil {
			return nil, err
		}
	}

	return targets, nil
}

func parseFixturePodEntries(pods json.RawMessage) ([]fixturePod, error) {
	var entries []fixturePod
	if err := json.Unmarshal(pods, &entries); err != nil || bytes.Equal(bytes.TrimSpace(pods), []byte("null")) {
		return nil, errors.New("inventory pods must be an array")
	}

	return entries, nil
}

func appendFixturePodTargets(pod *fixturePod, seen map[string]bool, targets *[]Target) error {
	if !uidPattern.MatchString(pod.UID) {
		return errors.New("invalid pod UID")
	}

	if pod.Containers == nil {
		return errors.New("containers must be an array")
	}

	podName := pod.Pod
	if podName == "" {
		podName = pod.Name
	}

	qos := pod.QoS
	if qos == "" {
		qos = pod.QoSClass
	}

	for _, c := range pod.Containers {
		if err := appendFixtureContainerTargets(pod, podName, qos, &c, seen, targets); err != nil {
			return err
		}
	}

	return nil
}

func appendFixtureContainerTargets(
	pod *fixturePod,
	podName, qos string,
	c *fixtureContainer,
	seen map[string]bool,
	targets *[]Target,
) error {
	name := c.Name
	if name == "" {
		name = c.Container
	}

	c.Cgroups = bytes.TrimSpace(c.Cgroups)

	groups, err := parseFixtureCgroups(c.Cgroups)
	if err != nil {
		return err
	}

	for _, g := range groups {
		if err := appendFixtureGroupTarget(pod, podName, name, qos, g, seen, targets); err != nil {
			return err
		}
	}

	return nil
}

func parseFixtureCgroups(raw json.RawMessage) ([]fixtureGroup, error) {
	var groups []fixtureGroup

	switch {
	case len(raw) > 0 && raw[0] == '{':
		var m map[string]string
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, err
		}

		groups = sortedFixtureGroups(m)
	case len(raw) > 0 && raw[0] == '[':
		if err := json.Unmarshal(raw, &groups); err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("cgroups must be an object or array")
	}

	return groups, nil
}

func sortedFixtureGroups(m map[string]string) []fixtureGroup {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}

	sort.Strings(keys)

	groups := make([]fixtureGroup, 0, len(keys))
	for _, k := range keys {
		groups = append(groups, fixtureGroup{k, m[k]})
	}

	return groups
}

func appendFixtureGroupTarget(
	pod *fixturePod,
	podName, podContainer, qos string,
	g fixtureGroup,
	seen map[string]bool,
	targets *[]Target,
) error {
	t := Target{pod.UID, pod.Namespace, podName, podContainer, qos, g.Level, pod.CellID, g.Path}
	if err := validateTarget(&t); err != nil {
		return err
	}

	key := fmt.Sprintf("%s\x00%s\x00%s", t.UID, t.Container, t.Level)
	if seen[key] {
		return errors.New("duplicate target")
	}

	seen[key] = true

	*targets = append(*targets, t)
	if len(*targets) > 10000 {
		return errors.New("too many targets")
	}

	return nil
}

func readFixturePods(raw []byte) (json.RawMessage, error) {
	if len(raw) == 0 || len(raw) > 4<<20 || !utf8.Valid(raw) {
		return nil, errors.New("invalid inventory size")
	}

	if err := evidencefile.ValidateJSON(raw, 4<<20); err != nil {
		return nil, err
	}

	var top map[string]json.RawMessage

	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&top); err != nil {
		return nil, err
	}

	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("extra or malformed inventory document")
	}

	if top == nil {
		return nil, errors.New("inventory must be an object")
	}

	pods, hasPods := top["pods"]

	items, hasItems := top["items"]
	if hasPods == hasItems {
		return nil, errors.New("inventory requires exactly one pods or items array")
	}

	if hasItems {
		pods = items
	}

	return pods, nil
}
