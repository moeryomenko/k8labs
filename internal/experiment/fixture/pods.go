package fixture

import (
	"context"
	"errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/moeryomenko/k8labs/internal/kube"
)

const (
	RunLabel   = "k8labs.io/run-id"
	OwnerLabel = "k8labs.io/owner-uid"
)

type PodRef struct {
	Name string
	UID  types.UID
}
type PodCleaner struct {
	Workload     kube.Workload
	Namespace    string
	NamespaceUID types.UID
	RunID        string
	OwnerUID     string
}

// Cleanup deletes only explicitly recorded Pod UIDs in an exactly identified
// namespace. Caller must hold the lease and persist cleanup intent first.
// A partial or uncertain delete is returned for later observation and recovery.
func (c PodCleaner) Cleanup(ctx context.Context, refs []PodRef) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	if c.Workload.Reader == nil || c.Workload.Client == nil || c.Workload.Identity.SystemNamespaceUID == "" ||
		c.Namespace == "" ||
		c.NamespaceUID == "" ||
		c.RunID == "" ||
		c.OwnerUID == "" ||
		len(refs) == 0 {
		return errors.New("incomplete cleanup identity")
	}

	return verifyPodsBeforeCleanup(c, ctx, refs)
}

func verifyPodsBeforeCleanup(c PodCleaner, ctx context.Context, refs []PodRef) error {
	names := map[string]bool{}

	uids := map[types.UID]bool{}
	for _, r := range refs {
		if r.Name == "" || r.UID == "" || names[r.Name] || uids[r.UID] {
			return errors.New("invalid pod references")
		}

		names[r.Name] = true
		uids[r.UID] = true
	}

	if err := c.verifyNamespace(ctx); err != nil {
		return err
	}

	for _, ref := range refs {
		if _, err := c.observe(ctx, ref); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}

	return deleteObservedPods(c, ctx, refs)
}

func deleteObservedPods(c PodCleaner, ctx context.Context, refs []PodRef) error {
	for _, ref := range refs {
		if err := c.verifyNamespace(ctx); err != nil {
			return err
		}

		pod, err := c.observe(ctx, ref)
		if apierrors.IsNotFound(err) {
			continue
		}

		if err != nil {
			return err
		}

		uid, version := pod.UID, pod.ResourceVersion
		if version == "" {
			return errors.New("missing pod resource version")
		}

		err = c.Workload.Client.Delete(ctx, pod, client.Preconditions{UID: &uid, ResourceVersion: &version})
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("pod delete uncertain: %w", err)
		}

		_, err = c.observe(ctx, ref)
		if err == nil {
			return errors.New("pod deletion not yet observed")
		}

		if !apierrors.IsNotFound(err) {
			return err
		}
	}

	return nil
}

func (c PodCleaner) verifyNamespace(ctx context.Context) error {
	var system corev1.Namespace
	if err := c.Workload.Reader.Get(ctx, client.ObjectKey{Name: "kube-system"}, &system); err != nil {
		return err
	}

	if system.UID != c.Workload.Identity.SystemNamespaceUID {
		return errors.New("workload cluster identity changed")
	}

	var ns corev1.Namespace
	if err := c.Workload.Reader.Get(ctx, client.ObjectKey{Name: c.Namespace}, &ns); err != nil {
		return err
	}

	if ns.UID != c.NamespaceUID || ns.Labels[RunLabel] != c.RunID || ns.Labels[OwnerLabel] != c.OwnerUID {
		return errors.New("namespace ownership mismatch")
	}

	return nil
}

func (c PodCleaner) observe(ctx context.Context, ref PodRef) (*corev1.Pod, error) {
	var pod corev1.Pod
	if err := c.Workload.Reader.Get(ctx, client.ObjectKey{Namespace: c.Namespace, Name: ref.Name}, &pod); err != nil {
		return nil, err
	}

	if pod.UID != ref.UID || pod.Labels[RunLabel] != c.RunID || pod.Labels[OwnerLabel] != c.OwnerUID {
		return nil, fmt.Errorf("pod %s ownership mismatch", ref.Name)
	}

	return &pod, nil
}
