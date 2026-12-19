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
	var entries []fixturePod
	if err := json.Unmarshal(pods, &entries); err != nil || bytes.Equal(bytes.TrimSpace(pods), []byte("null")) {
		return nil, errors.New("inventory pods must be an array")
	}
	var targets []Target
	seen := map[string]bool{}
	for i := range entries {
		p := &entries[i]
		if !uidPattern.MatchString(p.UID) {
			return nil, errors.New("invalid pod UID")
		}
		if p.Containers == nil {
			return nil, errors.New("containers must be an array")
		}
		pod := p.Pod
		if pod == "" {
			pod = p.Name
		}
		qos := p.QoS
		if qos == "" {
			qos = p.QoSClass
		}
		for _, c := range p.Containers {
			name := c.Name
			if name == "" {
				name = c.Container
			}
			var groups []fixtureGroup
			c.Cgroups = bytes.TrimSpace(c.Cgroups)
			switch {
			case len(c.Cgroups) > 0 && c.Cgroups[0] == '{':
				var m map[string]string
				if err := json.Unmarshal(c.Cgroups, &m); err != nil {
					return nil, err
				}
				keys := make([]string, 0, len(m))
				for k := range m {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					groups = append(groups, fixtureGroup{k, m[k]})
				}
			case len(c.Cgroups) > 0 && c.Cgroups[0] == '[':
				if err := json.Unmarshal(c.Cgroups, &groups); err != nil {
					return nil, err
				}
			default:
				return nil, errors.New("cgroups must be an object or array")
			}
			for _, g := range groups {
				t := Target{p.UID, p.Namespace, pod, name, qos, g.Level, p.CellID, g.Path}
				if err := validateTarget(&t); err != nil {
					return nil, err
				}
				key := fmt.Sprintf("%s\x00%s\x00%s", t.UID, t.Container, t.Level)
				if seen[key] {
					return nil, errors.New("duplicate target")
				}
				seen[key] = true
				targets = append(targets, t)
				if len(targets) > 10000 {
					return nil, errors.New("too many targets")
				}
			}
		}
	}
	return targets, nil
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
