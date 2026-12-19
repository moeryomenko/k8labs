// Package podwatch observes workload Pods without writing to the API.
package podwatch

import (
	"context"
	"errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
)

type Reader interface {
	List(context.Context, metav1.ListOptions) (*corev1.PodList, error)
	Watch(context.Context, metav1.ListOptions) (watch.Interface, error)
}
type Event struct {
	Pod             corev1.Pod
	ResourceVersion string
}

var ErrContinuity = errors.New("watch continuity lost")

// Observe relists on expiration to verify identities and always reports loss of
// continuity. The caller must invalidate timing-sensitive measurements.
func Observe(ctx context.Context, reader Reader, expected map[string]types.UID, consume func(Event) error) error {
	if reader == nil || len(expected) == 0 || consume == nil {
		return errors.New("missing watch inputs")
	}
	seenUID := map[types.UID]bool{}
	for name, uid := range expected {
		if name == "" || uid == "" || seenUID[uid] {
			return errors.New("invalid expected UIDs")
		}
		seenUID[uid] = true
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	list, err := reader.List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	if err := checkList(list, expected); err != nil {
		return err
	}
	for i := range list.Items {
		p := &list.Items[i]
		if _, ok := expected[p.Name]; ok {
			if err := consume(Event{Pod: *p, ResourceVersion: list.ResourceVersion}); err != nil {
				return err
			}
		}
	}
	stream, err := reader.Watch(ctx, metav1.ListOptions{ResourceVersion: list.ResourceVersion, AllowWatchBookmarks: true})
	if err != nil {
		if apierrors.IsResourceExpired(err) {
			return relist(ctx, reader, expected)
		}
		return err
	}
	defer stream.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case event, ok := <-stream.ResultChan():
			if !ok {
				return ErrContinuity
			}
			if event.Type == watch.Error {
				if status, ok := event.Object.(*metav1.Status); ok &&
					(status.Code == 410 || status.Reason == metav1.StatusReasonExpired) {
					return relist(ctx, reader, expected)
				}
				return errors.New("watch error")
			}
			if event.Type == watch.Bookmark {
				continue
			}
			p, ok := event.Object.(*corev1.Pod)
			if !ok {
				return errors.New("invalid watch object")
			}
			uid, managed := expected[p.Name]
			if !managed {
				continue
			}
			if p.UID != uid || event.Type == watch.Deleted {
				return fmt.Errorf("managed Pod identity lost: %s", p.Name)
			}
			if err := consume(Event{Pod: *p.DeepCopy(), ResourceVersion: p.ResourceVersion}); err != nil {
				return err
			}
		}
	}
}

func checkList(list *corev1.PodList, expected map[string]types.UID) error {
	if list == nil || list.ResourceVersion == "" {
		return errors.New("missing list resource version")
	}
	seen := map[string]bool{}
	for i := range list.Items {
		p := &list.Items[i]
		uid, ok := expected[p.Name]
		if !ok {
			continue
		}
		if p.UID != uid || seen[p.Name] {
			return fmt.Errorf("managed Pod identity changed: %s", p.Name)
		}
		seen[p.Name] = true
	}
	if len(seen) != len(expected) {
		return errors.New("managed Pod missing from relist")
	}
	return nil
}

func relist(ctx context.Context, r Reader, expected map[string]types.UID) error {
	list, err := r.List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("relist after expiry: %w", err)
	}
	if err := checkList(list, expected); err != nil {
		return err
	}
	return ErrContinuity
}
