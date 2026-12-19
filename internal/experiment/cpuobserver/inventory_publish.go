package cpuobserver

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"

	"golang.org/x/sys/unix"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

// PublishInventory atomically updates a node-local expected.json after checking
// Pod identities through an explicitly supplied client. Prior targets may only
// be removed after the API reports their names absent. The caller must fence
// concurrent workload replacement and provide an authenticated node channel.
// Publication and observations remain unqualified for experiment admission.
func PublishInventory(ctx context.Context, root string, client kubernetes.Interface, inv LiveInventory) (retErr error) {
	if ctx == nil || client == nil || root == "" || len(validation.IsDNS1123Label(inv.Namespace)) != 0 ||
		len(validation.IsDNS1123Subdomain(inv.Node)) != 0 ||
		inv.RunID == "" ||
		len(validation.IsValidLabelValue(inv.RunID)) != 0 ||
		len(inv.Targets) > 256 {
		return errors.New("invalid inventory scope")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, unix.Close(fd)) }()
	lockFD, err := unix.Openat(
		fd,
		".inventory.lock",
		unix.O_CREAT|unix.O_RDWR|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC,
		0o600,
	)
	if err != nil {
		return err
	}
	lock := os.NewFile(uintptr(lockFD), ".inventory.lock")
	defer func() { retErr = errors.Join(retErr, lock.Close()) }()
	info, err := lock.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("inventory lease is not regular")
	}
	if err := unix.Flock(lockFD, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return err
	}
	old := LiveInventory{}
	oldFD, err := unix.Openat(fd, "expected.json", unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err == nil {
		f := os.NewFile(uintptr(oldFD), "expected.json")
		info, e := f.Stat()
		if e != nil {
			return errors.Join(e, f.Close())
		}
		if !info.Mode().IsRegular() {
			return errors.Join(errors.New("inventory is not regular"), f.Close())
		}
		raw, e := io.ReadAll(io.LimitReader(f, (4<<20)+1))
		closeErr := f.Close()
		if e != nil || closeErr != nil {
			return errors.Join(e, closeErr)
		}
		if e := evidencefile.ValidateJSON(raw, 4<<20); e != nil {
			return e
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if e := dec.Decode(&old); e != nil {
			return e
		}
		if old.RunID != inv.RunID || old.Node != inv.Node || old.Namespace != inv.Namespace {
			return errors.New("existing inventory belongs to another scope")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	seen := map[string]bool{}
	names := map[string]bool{}
	previous := map[string]LiveTarget{}
	for _, target := range old.Targets {
		if _, exists := previous[target.UID]; exists {
			return errors.New("duplicate prior target")
		}
		previous[target.UID] = target
	}
	for _, p := range inv.Targets {
		if err := validatePublishedTarget(seen, names, previous, p); err != nil {
			return err
		}
		pod, e := client.CoreV1().Pods(inv.Namespace).Get(ctx, p.Name, metav1.GetOptions{})
		if e != nil {
			return e
		}
		if pod == nil {
			return errors.New("observed Pod unavailable")
		}
		if publishedPodMismatch(inv, p, pod) {
			return errors.New("observed Pod does not match inventory")
		}
		if err := validatePublishedPodReadiness(pod); err != nil {
			return err
		}
	}
	for _, p := range old.Targets {
		if !seen[p.UID] {
			_, e := client.CoreV1().Pods(inv.Namespace).Get(ctx, p.Name, metav1.GetOptions{})
			if !apierrors.IsNotFound(e) {
				if e != nil {
					return e
				}
				return errors.New("prior target still exists")
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := json.Marshal(inv)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	var nonce [16]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return err
	}
	name := ".inventory-" + hex.EncodeToString(nonce[:])
	tmpFD, err := unix.Openat(fd, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	published := false
	defer func() {
		if !published {
			retErr = errors.Join(retErr, unix.Unlinkat(fd, name, 0))
		}
	}()
	tmp := os.NewFile(uintptr(tmpFD), name)
	if _, err = tmp.Write(data); err != nil {
		return errors.Join(err, tmp.Close())
	}
	if err = tmp.Sync(); err != nil {
		return errors.Join(err, tmp.Close())
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := unix.Renameat(fd, name, fd, "expected.json"); err != nil {
		return err
	}
	published = true
	return unix.Fsync(fd)
}

func validatePublishedTarget(seen, names map[string]bool, previous map[string]LiveTarget, p LiveTarget) error {
	if !podUUID.MatchString(p.UID) || len(validation.IsDNS1123Subdomain(p.Name)) != 0 || p.CellID == "" ||
		len(validation.IsValidLabelValue(p.CellID)) != 0 ||
		p.BlockID < 1 ||
		seen[p.UID] ||
		names[p.Name] {
		return errors.New("invalid or duplicate target")
	}
	seen[p.UID] = true
	names[p.Name] = true
	if prior, exists := previous[p.UID]; exists && prior != p {
		return errors.New("existing target identity changed")
	}
	return nil
}

func publishedPodMismatch(inv LiveInventory, p LiveTarget, pod *corev1.Pod) bool {
	return string(pod.UID) != p.UID || pod.Namespace != inv.Namespace || pod.Name != p.Name ||
		pod.Spec.NodeName != inv.Node ||
		pod.DeletionTimestamp != nil ||
		pod.ResourceVersion == "" ||
		pod.Status.Phase != corev1.PodRunning ||
		pod.Labels["cpu-limits.k8labs.io/run-id"] != inv.RunID ||
		pod.Labels["cpu-limits.k8labs.io/cell-id"] != p.CellID
}

func validatePublishedPodReadiness(pod *corev1.Pod) error {
	ready := 0
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady {
			ready++
			if c.Status != corev1.ConditionTrue {
				return errors.New("pod not ready")
			}
		}
	}
	if ready != 1 {
		return errors.New("pod readiness unavailable")
	}
	return nil
}
