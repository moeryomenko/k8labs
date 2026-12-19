//go:build linux

package l07_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/lab"
	"github.com/moeryomenko/k8labs/internal/ownership"
)

func fixtureOwner() ownership.Identity {
	return ownership.Identity{
		Installation: "disposable-l07",
		Network:      "none",
		ClusterUID:   "cluster",
		OwnerUID:     "fixture",
		Generation:   1,
	}
}

type message struct {
	Action, Key string
	Present     bool
	Error       string
}
type socketAdapter struct {
	socket string
	crash  bool
}

func (a socketAdapter) rpc(ctx context.Context, action, key string) (message, error) {
	var out message

	d := net.Dialer{}

	c, e := d.DialContext(ctx, "unix", a.socket)
	if e != nil {
		return out, e
	}

	defer func() { _ = c.Close() }()

	if deadline, ok := ctx.Deadline(); ok {
		if e := c.SetDeadline(deadline); e != nil {
			return out, e
		}
	}

	if e := json.NewEncoder(c).Encode(message{Action: action, Key: key}); e != nil {
		return out, e
	}

	e = json.NewDecoder(c).Decode(&out)
	if e != nil {
		return out, e
	}

	if out.Error != "" {
		return out, errors.New(out.Error)
	}

	return out, nil
}

func (a socketAdapter) Observe(ctx context.Context, _ lab.Goal) (lab.Observation, error) {
	m, e := a.rpc(ctx, "inspect", "")
	return lab.Observation{Known: true, Owner: fixtureOwner(), Absent: !m.Present, Healthy: m.Present}, e
}

func (a socketAdapter) Intent(context.Context, lab.Decision) (before, after json.RawMessage, resultErr error) {
	return json.RawMessage(`{"absent":true}`), json.RawMessage(`{"generation":1}`), nil
}

func (a socketAdapter) InspectEffect(
	ctx context.Context,
	_ lab.Decision,
) (identity ownership.Identity, matches bool, evidence json.RawMessage, resultErr error) {
	m, e := a.rpc(ctx, "inspect", "")
	return fixtureOwner(), m.Present, json.RawMessage(`{"observed":true}`), e
}

func (a socketAdapter) ApplyEffect(ctx context.Context, _ lab.Decision, key string) (json.RawMessage, error) {
	_, e := a.rpc(ctx, "apply", key)
	if a.crash && e != nil {
		os.Exit(73)
	}

	return json.RawMessage(`{"ack":true}`), e
}

func (a socketAdapter) Fence(ctx context.Context) error { _, e := a.rpc(ctx, "fence", ""); return e }

func (a socketAdapter) Inspect(
	ctx context.Context,
	_ ownership.Record,
) (identity ownership.Identity, matches bool, evidence json.RawMessage, resultErr error) {
	m, e := a.rpc(ctx, "inspect", "")
	return fixtureOwner(), !m.Present, json.RawMessage(`{"present":false}`), e
}

func (a socketAdapter) Restore(ctx context.Context, r ownership.Record, key string) error {
	if key != "restore/"+r.Key {
		return errors.New("wrong cleanup key")
	}

	_, e := a.rpc(ctx, "restore", key)

	return e
}

func executor(root string, a socketAdapter) lab.Executor {
	return lab.Executor{
		LeaseDir:     root,
		JournalPath:  filepath.Join(root, "journal"),
		PlanDigest:   strings.Repeat("a", 64),
		OperationKey: "run-01",
		Owner:        fixtureOwner(),
		Adapter:      a,
	}
}

func TestL07Process(t *testing.T) {
	mode := os.Getenv("K8LABS_L07_MODE")
	if mode == "" {
		return
	}

	root := os.Getenv("K8LABS_L07_ROOT")
	if !filepath.IsAbs(root) || !strings.HasPrefix(root, filepath.Join(os.TempDir(), "TestL07Unix")) {
		t.Fatal("invalid isolated fixture root")
	}

	a := socketAdapter{socket: filepath.Join(root, "fixture.sock"), crash: mode == "crash"}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	e := executor(root, a)
	if mode == "crash" {
		if err := e.Run(ctx, lab.Up); err != nil {
			t.Fatal(err)
		}

		t.Fatal("lost acknowledgment did not crash")
	}

	if mode == "recover" {
		if err := e.Recover(ctx, a); err != nil {
			t.Fatal(err)
		}

		return
	}

	t.Fatal("unknown fixture mode")
}

func TestL07UnixLostAcknowledgment(t *testing.T) {
	root := t.TempDir()
	socket := filepath.Join(root, "fixture.sock")

	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = listener.Close() }()

	var mu sync.Mutex

	applies := 0

	var keys []string

	fenced := false
	serverErr := make(chan error, 1)

	go func() {
		for {
			c, e := listener.Accept()
			if e != nil {
				return
			}

			func() {
				defer func() { _ = c.Close() }()

				if e := c.SetDeadline(time.Now().Add(5 * time.Second)); e != nil {
					serverErr <- e
					return
				}

				var m message
				if e := json.NewDecoder(c).Decode(&m); e != nil {
					serverErr <- e
					return
				}

				mu.Lock()
				defer mu.Unlock()

				effect := filepath.Join(root, "effect")

				switch m.Action {
				case "inspect":
					_, e := os.Stat(effect)

					m.Present = e == nil
					if e != nil && !os.IsNotExist(e) {
						m.Error = e.Error()
					}
				case "apply":
					applies++

					keys = append(keys, m.Key)

					f, e := os.OpenFile(effect, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
					if e != nil {
						serverErr <- e
						return
					}

					if _, e = f.WriteString(m.Key); e == nil {
						e = f.Sync()
					}

					if closeErr := f.Close(); e == nil {
						e = closeErr
					}

					if e != nil {
						serverErr <- e
						return
					}

					dir, e := os.Open(root)
					if e == nil {
						e = dir.Sync()
						if closeErr := dir.Close(); e == nil {
							e = closeErr
						}
					}

					if e != nil {
						serverErr <- e
						return
					}

					return // durable effect, deliberately drop the reply
				case "fence":
					fenced = true
				case "restore":
					if !fenced || m.Key != "restore/run-01/create" {
						m.Error = "not fenced or wrong key"
						break
					}

					keys = append(keys, m.Key)
					if e := os.Remove(effect); e != nil {
						m.Error = e.Error()
						break
					}

					dir, e := os.Open(root)
					if e == nil {
						e = dir.Sync()
						if closeErr := dir.Close(); e == nil {
							e = closeErr
						}
					}

					if e != nil {
						m.Error = e.Error()
					}
				default:
					m.Error = "unknown request"
				}

				if e := json.NewEncoder(c).Encode(m); e != nil {
					serverErr <- e
				}
			}()
		}
	}()

	child := func(mode string) error {
		cmd := exec.Command(os.Args[0], "-test.run=^TestL07Process$")

		cmd.Env = append(os.Environ(), "K8LABS_L07_MODE="+mode, "K8LABS_L07_ROOT="+root)

		return cmd.Run()
	}
	err = child("crash")

	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 73 {
		t.Fatalf("crash: %v", err)
	}

	if b, e := os.ReadFile(filepath.Join(root, "effect")); e != nil || string(b) != createOperationKey {
		t.Fatalf("durable effect %q %v", b, e)
	}

	store := ownership.Store{Path: filepath.Join(root, "journal")}

	records, dirty, err := store.Read()
	if err != nil || dirty || len(records) != 1 || records[0].Key != createOperationKey ||
		records[0].State != ownership.Intent {
		t.Fatalf("intent: %+v %v %v", records, dirty, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	e := executor(root, socketAdapter{socket: socket})
	if err = e.Run(ctx, lab.Up); err == nil {
		t.Fatal("unfinished operation admitted")
	}

	if err = child("recover"); err != nil {
		t.Fatalf("fresh recovery: %v", err)
	}

	records, dirty, err = store.Read()
	if err != nil || dirty || records[0].Cleanup != "verified" {
		t.Fatalf("recovery journal: %+v %v %v", records, dirty, err)
	}

	if _, err = os.Stat(filepath.Join(root, "effect")); !os.IsNotExist(err) {
		t.Fatal("effect not restored")
	}

	if err = e.Run(ctx, lab.Up); err == nil {
		t.Fatal("rolled back operation replayed")
	}

	mu.Lock()
	defer mu.Unlock()

	if applies != 1 || !fenced || len(keys) != 2 || keys[0] != createOperationKey || keys[1] != "restore/run-01/create" {
		t.Fatalf("applies=%d fenced=%v keys=%v", applies, fenced, keys)
	}

	select {
	case err := <-serverErr:
		t.Fatal(err)
	default:
	}
}
