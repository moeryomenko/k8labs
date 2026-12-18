package main

import (
	"reflect"
	"testing"
)

func TestHistoricalShuffle(t *testing.T) {
	profiles := []string{"least-allocated", "most-allocated", "topology-spread"}
	for _, tc := range []struct {
		seed int64
		want []string
	}{
		{0, []string{"least-allocated", "topology-spread", "most-allocated"}},
		{1, []string{"least-allocated", "most-allocated", "topology-spread"}},
		{20261016, []string{"least-allocated", "topology-spread", "most-allocated"}},
	} {
		if got := order(tc.seed, "least-allocated", profiles); !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("seed %d: %v", tc.seed, got)
		}
	}
}

func TestValidate(t *testing.T) {
	if err := validate([]byte("apiVersion: kubescheduler.config.k8s.io/v1\nkind: KubeSchedulerConfiguration\nprofiles:\n- schedulerName: default-scheduler\n")); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"kind: Pod\nprofiles: [x]\n", "apiVersion: kubescheduler.config.k8s.io/v1\nkind: KubeSchedulerConfiguration\nprofiles: []\n", "["} {
		if validate([]byte(s)) == nil {
			t.Fatalf("accepted %q", s)
		}
	}
}
