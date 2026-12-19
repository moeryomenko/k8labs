package cpuobserver

import (
	"errors"
	"sort"

	"golang.org/x/sys/unix"
)

// Cgroup is a relative cgroup path and its associated fixture metadata.
type Cgroup struct {
	Path      string `json:"path"`
	Level     string `json:"level"`
	Container string `json:"container"`
	Namespace string `json:"namespace"`
	Pod       string `json:"pod"`
	QoS       string `json:"qos"`
	CellID    string `json:"cell_id"`
}

// CgroupsForUID lists existing directories for one explicit UID. An empty
// result does not prove that the Pod or its cgroups do not exist.
func CgroupsForUID(root, uid string, targets []Target) (output []Cgroup, retErr error) {
	result := []Cgroup{}
	if !uidPattern.MatchString(uid) {
		return result, errors.New("invalid pod UID")
	}

	if len(targets) > 1024 {
		return result, errors.New("too many targets")
	}

	fd, err := unix.Open(root, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return result, err
	}

	defer func() { retErr = errors.Join(retErr, unix.Close(fd)) }()

	seen := map[string]bool{}

	for i := range targets {
		t := &targets[i]
		if t.UID != uid {
			continue
		}

		if err := recordTarget(seen, t); err != nil {
			return nil, err
		}

		child, e := unix.Openat2(
			fd,
			t.Path,
			&unix.OpenHow{
				Flags:   unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC,
				Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
			},
		)
		if e != nil {
			return nil, e
		}

		if e := unix.Close(child); e != nil {
			return nil, e
		}

		result = append(result, Cgroup{t.Path, t.Level, t.Container, t.Namespace, t.Pod, t.QoS, t.CellID})
	}

	sort.Slice(result, func(i, j int) bool {
		if result[i].Path != result[j].Path {
			return result[i].Path < result[j].Path
		}

		return result[i].Level < result[j].Level
	})

	return result, nil
}

func recordTarget(seen map[string]bool, t *Target) error {
	if err := validateTarget(t); err != nil {
		return err
	}

	key := t.Container + "\x00" + t.Level
	if seen[key] {
		return errors.New("duplicate metric identity")
	}

	seen[key] = true

	return nil
}
