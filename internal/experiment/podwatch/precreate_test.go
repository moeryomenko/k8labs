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

func TestWatchOpensBeforeCreateAndBuffersUID(t *testing.T) {
	empty := &corev1.PodList{ResourceVersion: "1"}
	pod := corev1.Pod{Name: valueProbe, Namespace: valueRun, UID: createdUidLabel, ResourceVersion: "2"}
	final := &corev1.PodList{ResourceVersion: "3", Items: []corev1.Pod{pod}}
	reader := &fakeReader{
		lists:  []*corev1.PodList{empty, final},
		stream: watch.NewRaceFreeFake(),
		ready:  make(chan struct{}),
	}

	s, err := Start(context.Background(), reader, valueRun, []string{valueProbe})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	reader.stream.Add(pod.DeepCopy())

	if err = s.Bind(map[string]types.UID{valueProbe: createdUidLabel}); err != nil {
		t.Fatal(err)
	}

	got, err := s.Next(context.Background())
	if err != nil || got.Pod.UID != createdUidLabel {
		t.Fatalf("buffered event: %+v %v", got, err)
	}

	reader.stream.Error(&metav1.Status{Code: 410, Reason: metav1.StatusReasonExpired})

	if _, err = s.Next(context.Background()); !errors.Is(err, ErrContinuity) {
		t.Fatalf("expiry was not invalidated: %v", err)
	}

	s.Close()
}

func TestWatchBeforeCreateRejectsExistingNameAndReplacement(t *testing.T) {
	existing := &corev1.PodList{
		ResourceVersion: "1",
		Items:           []corev1.Pod{{Name: valueProbe, Namespace: valueRun, UID: "old"}},
	}

	reader := &fakeReader{lists: []*corev1.PodList{existing}, stream: watch.NewRaceFreeFake(), ready: make(chan struct{})}
	if _, err := Start(context.Background(), reader, valueRun, []string{valueProbe}); err == nil {
		t.Fatal("existing name accepted")
	}

	empty := &corev1.PodList{ResourceVersion: "1"}
	reader = &fakeReader{lists: []*corev1.PodList{empty}, stream: watch.NewRaceFreeFake(), ready: make(chan struct{})}

	s, err := Start(context.Background(), reader, valueRun, []string{valueProbe})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err = s.Bind(map[string]types.UID{valueProbe: originalLabel}); err != nil {
		t.Fatal(err)
	}

	reader.stream.Add(&corev1.Pod{Name: valueProbe, Namespace: valueRun, UID: "replacement", ResourceVersion: "2"})

	if _, err = s.Next(context.Background()); err == nil {
		t.Fatal("replacement UID accepted")
	}
}
