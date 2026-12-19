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
	if err := validateObserveInputs(reader, expected, consume); err != nil {
		return err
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

	if err := consumeInitial(list, expected, consume); err != nil {
		return err
	}

	return watchObserved(ctx, reader, expected, consume, list.ResourceVersion)
}

func validateObserveInputs(reader Reader, expected map[string]types.UID, consume func(Event) error) error {
	if reader == nil || len(expected) == 0 || consume == nil {
		return errors.New("missing watch inputs")
	}

	return validateExpectedUIDs(expected)
}

func validateExpectedUIDs(expected map[string]types.UID) error {
	seenUID := map[types.UID]bool{}
	for name, uid := range expected {
		if name == "" || uid == "" || seenUID[uid] {
			return errors.New("invalid expected UIDs")
		}

		seenUID[uid] = true
	}

	return nil
}

func consumeInitial(list *corev1.PodList, expected map[string]types.UID, consume func(Event) error) error {
	for i := range list.Items {
		p := &list.Items[i]
		if _, ok := expected[p.Name]; ok {
			if err := consume(Event{Pod: *p, ResourceVersion: list.ResourceVersion}); err != nil {
				return err
			}
		}
	}

	return nil
}

func watchObserved(
	ctx context.Context,
	reader Reader,
	expected map[string]types.UID,
	consume func(Event) error,
	resourceVersion string,
) error {
	stream, err := reader.Watch(ctx, metav1.ListOptions{ResourceVersion: resourceVersion, AllowWatchBookmarks: true})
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

			if err := observeEvent(ctx, reader, expected, consume, event); err != nil {
				return err
			}
		}
	}
}

func observeEvent(
	ctx context.Context,
	reader Reader,
	expected map[string]types.UID,
	consume func(Event) error,
	event watch.Event,
) error {
	if event.Type == watch.Error {
		if isExpiredWatchStatus(event.Object) {
			return relist(ctx, reader, expected)
		}

		return errors.New("watch error")
	}

	if event.Type == watch.Bookmark {
		return nil
	}

	p, ok := event.Object.(*corev1.Pod)
	if !ok {
		return errors.New("invalid watch object")
	}

	uid, managed := expected[p.Name]
	if !managed {
		return nil
	}

	if p.UID != uid || event.Type == watch.Deleted {
		return fmt.Errorf("managed Pod identity lost: %s", p.Name)
	}

	return consume(Event{Pod: *p.DeepCopy(), ResourceVersion: p.ResourceVersion})
}

func isExpiredWatchStatus(object any) bool {
	status, ok := object.(*metav1.Status)
	return ok && (status.Code == 410 || status.Reason == metav1.StatusReasonExpired)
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
