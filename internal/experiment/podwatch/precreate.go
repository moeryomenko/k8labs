package podwatch

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
)

// Session buffers watch events before create responses are available.
type Session struct {
	reader    Reader
	namespace string
	names     map[string]bool
	expected  map[string]types.UID
	stream    watch.Interface
	events    chan watch.Event
	terminal  chan error
	cancel    context.CancelFunc
	done      chan struct{}
	mu        sync.Mutex
	bound     bool
	closeOnce sync.Once
}

// Start opens a namespaced watch from a fresh list version before any create.
// A pre-existing planned name is an error. This performs no mutations.
func Start(ctx context.Context, reader Reader, namespace string, names []string) (*Session, error) {
	planned, plannedErr := validatePlannedPodNames(reader, namespace, names)
	if plannedErr != nil {
		return nil, plannedErr
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	list, err := reader.List(ctx, metav1.ListOptions{})
	if err != nil {
		cancel()
		return nil, err
	}
	if err := validateInitialPodList(namespace, planned, cancel, list); err != nil {
		return nil, err
	}
	stream, err := reader.Watch(ctx, metav1.ListOptions{ResourceVersion: list.ResourceVersion, AllowWatchBookmarks: true})
	if err != nil {
		cancel()
		return nil, err
	}
	if stream == nil {
		cancel()
		return nil, errors.New("watch returned no stream")
	}
	s := &Session{
		reader:    reader,
		namespace: namespace,
		names:     planned,
		stream:    stream,
		events:    make(chan watch.Event, 1024),
		terminal:  make(chan error, 1),
		cancel:    cancel,
		done:      make(chan struct{}),
	}
	go func() {
		defer close(s.done)
		defer close(s.events)
		for {
			select {
			case <-ctx.Done():
				s.terminal <- ctx.Err()
				return
			case event, ok := <-stream.ResultChan():
				if !ok {
					s.terminal <- ErrContinuity
					return
				}
				if event.Object != nil {
					event.Object = event.Object.DeepCopyObject()
				}
				select {
				case s.events <- event:
				case <-ctx.Done():
					s.terminal <- ctx.Err()
					return
				default:
					s.terminal <- errors.New("watch event buffer overflow")
					return
				}
			}
		}
	}()
	return s, nil
}

func validateInitialPodList(
	namespace string,
	planned map[string]bool,
	cancel context.CancelFunc,
	list *corev1.PodList,
) error {
	if list == nil || list.ResourceVersion == "" {
		cancel()
		return errors.New("missing list resource version")
	}
	for podIndex := range list.Items {
		p := &list.Items[podIndex]
		if p.Namespace != namespace {
			cancel()
			return errors.New("watch namespace mismatch")
		}
		if planned[p.Name] {
			cancel()
			return errors.New("planned pod already exists")
		}
	}
	return nil
}

func validatePlannedPodNames(reader Reader, namespace string, names []string) (map[string]bool, error) {
	if reader == nil || namespace == "" || len(names) == 0 {
		return nil, errors.New("missing watch inputs")
	}
	planned := map[string]bool{}
	for _, name := range names {
		if name == "" || planned[name] {
			return nil, errors.New("invalid planned names")
		}
		planned[name] = true
	}
	return planned, nil
}

// Bind fixes the exact UIDs returned by create. It can be called only once.
func (s *Session) Bind(created map[string]types.UID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bound || len(created) != len(s.names) {
		return errors.New("invalid or repeated create binding")
	}
	seen := map[types.UID]bool{}
	copyMap := map[string]types.UID{}
	for name, uid := range created {
		if !s.names[name] || uid == "" || seen[uid] {
			return errors.New("create UID mismatch")
		}
		seen[uid] = true
		copyMap[name] = uid
	}
	s.expected = copyMap
	s.bound = true
	return nil
}

// Next returns the next managed event. Watch expiry causes a UID relist and
// always returns ErrContinuity when identities still match.
func (s *Session) Next(ctx context.Context) (Event, error) {
	s.mu.Lock()
	bound := s.bound
	s.mu.Unlock()
	if !bound {
		return Event{}, errors.New("create responses not bound")
	}
	for {
		select {
		case <-ctx.Done():
			return Event{}, ctx.Err()
		case event, ok := <-s.events:
			if !ok {
				select {
				case err := <-s.terminal:
					return Event{}, err
				default:
					return Event{}, ErrContinuity
				}
			}
			if event.Type == watch.Error {
				if status, ok := event.Object.(*metav1.Status); ok &&
					(status.Code == 410 || status.Reason == metav1.StatusReasonExpired) {
					return Event{}, s.relist(ctx)
				}
				return Event{}, errors.New("watch error")
			}
			if event.Type == watch.Bookmark {
				continue
			}
			if event.Type != watch.Added && event.Type != watch.Modified && event.Type != watch.Deleted {
				return Event{}, errors.New("unsupported watch event")
			}
			pod, ok := event.Object.(*corev1.Pod)
			if !ok {
				return Event{}, errors.New("invalid watch object")
			}
			if pod.Namespace != s.namespace {
				return Event{}, errors.New("watch namespace mismatch")
			}
			uid, managed := s.expected[pod.Name]
			if !managed {
				continue
			}
			if uid != pod.UID || event.Type == watch.Deleted {
				return Event{}, fmt.Errorf("managed pod identity lost: %s", pod.Name)
			}
			if pod.ResourceVersion == "" {
				return Event{}, errors.New("missing event resource version")
			}
			return Event{Pod: *pod.DeepCopy(), ResourceVersion: pod.ResourceVersion}, nil
		}
	}
}

func (s *Session) relist(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	list, err := s.reader.List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	if list == nil || list.ResourceVersion == "" {
		return errors.New("missing relist resource version")
	}
	seen := map[string]bool{}
	for i := range list.Items {
		p := &list.Items[i]
		if p.Namespace != s.namespace {
			return errors.New("relist namespace mismatch")
		}
		uid, ok := s.expected[p.Name]
		if !ok {
			continue
		}
		if p.UID != uid || seen[p.Name] {
			return errors.New("relist UID mismatch")
		}
		seen[p.Name] = true
	}
	if len(seen) != len(s.expected) {
		return errors.New("managed pod missing after expiry")
	}
	return ErrContinuity
}
func (s *Session) Close() { s.closeOnce.Do(func() { s.cancel(); s.stream.Stop(); <-s.done }) }
