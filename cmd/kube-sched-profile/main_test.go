package main

import (
	"reflect"
	"testing"
)

func TestHistoricalShuffle(t *testing.T) {
	profiles := []string{policyLeastAllocated, policyMostAllocated, topologySpreadLabel}
	for _, tc := range []struct {
		seed int64
		want []string
	}{
		{0, []string{policyLeastAllocated, topologySpreadLabel, policyMostAllocated}},
		{1, []string{policyLeastAllocated, policyMostAllocated, topologySpreadLabel}},
		{20261016, []string{policyLeastAllocated, topologySpreadLabel, policyMostAllocated}},
	} {
		if got := order(tc.seed, policyLeastAllocated, profiles); !reflect.DeepEqual(got, tc.want) {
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
