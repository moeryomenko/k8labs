package podwatch

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
)

type fakeReader struct {
	lists  []*corev1.PodList
	stream *watch.RaceFreeFakeWatcher
	ready  chan struct{}
	calls  int
}

func (f *fakeReader) List(_ context.Context, _ metav1.ListOptions) (*corev1.PodList, error) {
	i := f.calls

	f.calls++
	if i >= len(f.lists) {
		i = len(f.lists) - 1
	}

	return f.lists[i].DeepCopy(), nil
}

func (f *fakeReader) Watch(_ context.Context, _ metav1.ListOptions) (watch.Interface, error) {
	close(f.ready)
	return f.stream, nil
}

func TestP08WatchExpiryRelistsAndInvalidatesContinuity(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(map[bool]string{false: "same UID", true: "replacement UID"}[changed], func(t *testing.T) {
			p := corev1.Pod{Name: valueProbe, UID: originalLabel}
			old := &corev1.PodList{ResourceVersion: "1", Items: []corev1.Pod{p}}
			next := old.DeepCopy()

			next.ResourceVersion = "2"
			if changed {
				next.Items[0].UID = "replacement"
			}

			reader := &fakeReader{
				lists:  []*corev1.PodList{old, next},
				stream: watch.NewRaceFreeFake(),
				ready:  make(chan struct{}),
			}

			result := make(chan error, 1)
			go func() {
				result <- Observe(context.Background(), reader, map[string]types.UID{valueProbe: originalLabel}, func(Event) error { return nil })
			}()

			<-reader.ready
			reader.stream.Error(&metav1.Status{Code: 410, Reason: metav1.StatusReasonExpired})

			err := <-result
			if err == nil || reader.calls != 2 {
				t.Fatalf("err=%v calls=%d", err, reader.calls)
			}

			if !changed && !errors.Is(err, ErrContinuity) {
				t.Fatalf("continuity error: %v", err)
			}

			if changed && errors.Is(err, ErrContinuity) {
				t.Fatal("replacement not detected")
			}
		})
	}
}
