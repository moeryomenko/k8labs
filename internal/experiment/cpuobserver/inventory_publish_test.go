package cpuobserver

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestInventoryPublishAndObserve(t *testing.T) {
	root, p, _ := podFixture(t)
	target := LiveTarget{UID: testUID, Name: "workload", CellID: "cell-1", BlockID: 1}
	inv := LiveInventory{RunID: "run-1", Namespace: "cpu-limits", Node: "worker-a", Targets: []LiveTarget{target}}
	output := t.TempDir()
	client := fake.NewSimpleClientset(&p)
	if err := PublishInventory(context.Background(), output, client, inv); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(output, "expected.json")
	source := LiveSource(clientFor(p), root, path, "cpu-limits", "worker-a", "run-1")
	if view, err := source(context.Background()); err != nil || len(view.Targets) != 4 {
		t.Fatalf("view=%+v err=%v", view, err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	bad := inv
	bad.Node = "worker-b"
	if err := PublishInventory(context.Background(), output, client, bad); err == nil {
		t.Fatal("wrong scope accepted")
	}
	changed := inv
	changed.Targets = append([]LiveTarget(nil), inv.Targets...)
	changed.Targets[0].BlockID = 2
	if err := PublishInventory(context.Background(), output, client, changed); err == nil {
		t.Fatal("reassigned existing UID to another block")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("failed update changed inventory")
	}
	empty := inv
	empty.Targets = []LiveTarget{}
	if err := PublishInventory(context.Background(), output, client, empty); err == nil {
		t.Fatal("removed live target")
	}
	if err := client.CoreV1().Pods(inv.Namespace).Delete(context.Background(), p.Name, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := PublishInventory(context.Background(), output, client, empty); err != nil {
		t.Fatal(err)
	}
	if _, err := source(context.Background()); err == nil {
		t.Fatal("empty inventory became ready")
	}
}
func TestInventoryPublishRejectsCanceledAndLinkedRoot(t *testing.T) {
	root, p, _ := podFixture(t)
	_ = root
	inv := LiveInventory{RunID: "run-1", Namespace: "cpu-limits", Node: "worker-a", Targets: []LiveTarget{{UID: testUID, Name: p.Name, CellID: "cell-1", BlockID: 1}}}
	client := fake.NewSimpleClientset(&p)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out := t.TempDir()
	if err := PublishInventory(ctx, out, client, inv); err == nil {
		t.Fatal("canceled accepted")
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(out, link); err != nil {
		t.Fatal(err)
	}
	if err := PublishInventory(context.Background(), link, client, inv); err == nil {
		t.Fatal("linked root accepted")
	}
}
