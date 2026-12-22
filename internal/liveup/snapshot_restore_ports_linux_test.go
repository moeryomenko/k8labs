//go:build linux

package liveup

import "testing"

func TestRecordedPublicationsFollowCapturedAllocationOrder(t *testing.T) {
	const (
		hostPortField  = "hostPort"
		guestPortField = "vmPort"
	)

	api := map[string]any{guestPortField: int64(recoveredAPIGuestPort), hostPortField: int64(20000)}
	ssh := map[string]any{guestPortField: int64(22), hostPortField: int64(20001)}
	etcd := map[string]any{guestPortField: int64(2379), hostPortField: int64(20002)}
	object := map[string]any{"status": map[string]any{"publishedPorts": []any{etcd, ssh, api}}}

	ports, err := recordedPublications(object)
	if err != nil || len(ports) != 3 || ports[0].Guest != recoveredAPIGuestPort || ports[2].Guest != 2379 {
		t.Fatalf("recorded publications %v, error %v", ports, err)
	}

	object = map[string]any{"status": map[string]any{"publishedPorts": []any{api, api}}}
	if _, err := recordedPublications(object); err == nil {
		t.Fatal("duplicate CAPH publication accepted")
	}
}
