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
	if err := validatePublishInventoryScope(ctx, client, root, inv); err != nil {
		return err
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

	lock, err := acquireInventoryLock(fd)
	if err != nil {
		return err
	}

	defer func() { retErr = errors.Join(retErr, lock.Close()) }()

	old, err := readPublishedInventory(fd, inv)
	if err != nil {
		return err
	}

	if err := validatePublishInventoryTargets(ctx, client, inv, old); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	return publishInventoryFile(ctx, fd, inv)
}

func validatePublishInventoryScope(
	ctx context.Context,
	client kubernetes.Interface,
	root string,
	inv LiveInventory,
) error {
	if ctx == nil || client == nil || root == "" || len(validation.IsDNS1123Label(inv.Namespace)) != 0 ||
		len(validation.IsDNS1123Subdomain(inv.Node)) != 0 ||
		inv.RunID == "" ||
		len(validation.IsValidLabelValue(inv.RunID)) != 0 ||
		len(inv.Targets) > 256 {
		return errors.New("invalid inventory scope")
	}

	return nil
}

func acquireInventoryLock(fd int) (*os.File, error) {
	lockFD, err := unix.Openat(
		fd,
		".inventory.lock",
		unix.O_CREAT|unix.O_RDWR|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC,
		0o600,
	)
	if err != nil {
		return nil, err
	}

	lock := os.NewFile(uintptr(lockFD), ".inventory.lock")
	if err := validateInventoryLockFile(lock, lockFD); err != nil {
		return nil, errors.Join(err, lock.Close())
	}

	return lock, nil
}

func validateInventoryLockFile(lock *os.File, lockFD int) error {
	info, err := lock.Stat()
	if err != nil {
		return err
	}

	if !info.Mode().IsRegular() {
		return errors.New("inventory lease is not regular")
	}

	return unix.Flock(lockFD, unix.LOCK_EX|unix.LOCK_NB)
}

func readPublishedInventory(fd int, inv LiveInventory) (LiveInventory, error) {
	oldFD, err := unix.Openat(fd, "expected.json", unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err == nil {
		return readExistingInventoryFile(oldFD, inv)
	}

	if !errors.Is(err, os.ErrNotExist) {
		return LiveInventory{}, err
	}

	return LiveInventory{}, nil
}

func readExistingInventoryFile(oldFD int, inv LiveInventory) (LiveInventory, error) {
	var old LiveInventory

	f := os.NewFile(uintptr(oldFD), "expected.json")

	info, e := f.Stat()
	if e != nil {
		return LiveInventory{}, errors.Join(e, f.Close())
	}

	if !info.Mode().IsRegular() {
		return LiveInventory{}, errors.Join(errors.New("inventory is not regular"), f.Close())
	}

	raw, e := io.ReadAll(io.LimitReader(f, (4<<20)+1))

	closeErr := f.Close()
	if e != nil || closeErr != nil {
		return LiveInventory{}, errors.Join(e, closeErr)
	}

	if e := evidencefile.ValidateJSON(raw, 4<<20); e != nil {
		return LiveInventory{}, e
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()

	if e := dec.Decode(&old); e != nil {
		return LiveInventory{}, e
	}

	if !publishedInventoryScopeMatches(old, inv) {
		return LiveInventory{}, errors.New("existing inventory belongs to another scope")
	}

	return old, nil
}

func publishedInventoryScopeMatches(old, inv LiveInventory) bool {
	return old.RunID == inv.RunID && old.Node == inv.Node && old.Namespace == inv.Namespace
}

func validatePublishInventoryTargets(
	ctx context.Context,
	client kubernetes.Interface,
	inv LiveInventory,
	old LiveInventory,
) error {
	previous, err := indexPreviousPublishedTargets(old)
	if err != nil {
		return err
	}

	seen := map[string]bool{}

	names := map[string]bool{}
	for _, p := range inv.Targets {
		if err := validatePublishedTarget(seen, names, previous, p); err != nil {
			return err
		}

		pod, e := client.CoreV1().Pods(inv.Namespace).Get(ctx, p.Name, metav1.GetOptions{})
		if e != nil {
			return e
		}

		if err := validatePublishedPod(inv, p, pod); err != nil {
			return err
		}
	}

	return checkRemovedPublishedTargets(ctx, client, inv, old, seen)
}

func indexPreviousPublishedTargets(old LiveInventory) (map[string]LiveTarget, error) {
	previous := map[string]LiveTarget{}
	for _, target := range old.Targets {
		if _, exists := previous[target.UID]; exists {
			return nil, errors.New("duplicate prior target")
		}

		previous[target.UID] = target
	}

	return previous, nil
}

func validatePublishedPod(inv LiveInventory, p LiveTarget, pod *corev1.Pod) error {
	if pod == nil {
		return errors.New("observed Pod unavailable")
	}

	if publishedPodMismatch(inv, p, pod) {
		return errors.New("observed Pod does not match inventory")
	}

	return validatePublishedPodReadiness(pod)
}

func checkRemovedPublishedTargets(
	ctx context.Context,
	client kubernetes.Interface,
	inv LiveInventory,
	old LiveInventory,
	seen map[string]bool,
) error {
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

	return nil
}

func publishInventoryFile(ctx context.Context, fd int, inv LiveInventory) (retErr error) {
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
	if err := writeSyncInventoryTemp(tmp, data); err != nil {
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

func writeSyncInventoryTemp(tmp *os.File, data []byte) error {
	if _, err := tmp.Write(data); err != nil {
		return errors.Join(err, tmp.Close())
	}

	if err := tmp.Sync(); err != nil {
		return errors.Join(err, tmp.Close())
	}

	if err := tmp.Close(); err != nil {
		return err
	}

	return nil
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
