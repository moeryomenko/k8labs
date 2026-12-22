//go:build linux

// Package liveup binds the fresh lifecycle graph to explicitly provisioned lab inputs.
package liveup

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/moeryomenko/k8labs/internal/bootstrap"
	"github.com/moeryomenko/k8labs/internal/config"
	"github.com/moeryomenko/k8labs/internal/execx"
	"github.com/moeryomenko/k8labs/internal/kube"
	"github.com/moeryomenko/k8labs/internal/lockfile"
	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/reconcile"
)

type Options struct {
	Config                      config.Config
	ConfigPath, Cluster, Inputs string
}

type target struct {
	root, name, namespace, workload, contextName, kubeconfig string
	kind, podman                                             string
	env                                                      []string
	lock, cert, core, bundle                                 []byte
	providerImage, providerSHA, kindImage                    string
	nodes                                                    int
	runner                                                   *bootstrap.KubectlProcess
	lease                                                    *ownership.Lease
	owner                                                    ownership.Identity
}

func Run(ctx context.Context, in Options) error {
	t, err := prepare(in)
	if err != nil {
		return err
	}

	netns, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		return err
	}

	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if err := privateDir(runtimeDir); err != nil {
		return fmt.Errorf("XDG_RUNTIME_DIR: %w", err)
	}

	lockRoot := filepath.Join(runtimeDir, "k8labs-live")
	if err := ensurePrivate(lockRoot); err != nil {
		return err
	}

	t.lease, err = ownership.AcquireLease(ctx, lockRoot, []ownership.Scope{{Level: ownership.Host, Name: netns}})
	if err != nil {
		return err
	}
	defer t.lease.Release()

	material, err := t.agentMaterial(ctx)
	if err != nil {
		return fmt.Errorf("verify HostAgent before startup: %w", err)
	}

	clear(material.ManagerKey)

	id, err := installation(t.root)
	if err != nil {
		return err
	}

	t.owner = ownership.Identity{Installation: id, Network: netns, ClusterUID: t.name, OwnerUID: id, Generation: 1}
	hash := sha256.New()

	for _, data := range [][]byte{t.lock, t.bundle, []byte(t.name), []byte(id), []byte(material.Address), material.CA, material.ManagerCert, material.SSHPublicKey} {
		sum := sha256.Sum256(data)
		_, _ = hash.Write(sum[:])
	}

	graph := kube.Bootstrap{
		VerifyInventory:    t.check,
		Inspect:            t.observe,
		EnsureKind:         effect(kube.EnsureKindID, t.ensureKind),
		InstallCertManager: effect(kube.InstallCertManagerID, t.installCertManager),
		InstallCAPI:        effect(kube.InstallCAPIID, t.installCAPI),
		InstallCAPH:        effect(kube.InstallCAPHID, t.installCAPH),
		EnsureWorkload:     effect(kube.EnsureWorkloadID, t.applyWorkload),
	}
	guard := kube.BootstrapGuard{
		Owner: t.owner, PlanDigest: hex.EncodeToString(hash.Sum(nil)),
		Journal: ownership.Store{Path: filepath.Join(t.root, "operations.json")},
		Lock:    func(ctx context.Context) (func(), error) { return func() {}, t.check(ctx) },
		Check:   t.check, ObserveOwner: t.observeOwner,
	}

	return graph.RunGuarded(ctx, guard)
}

func effect(id string, fn func(context.Context) error) reconcile.Action {
	return reconcile.Action{ID: id, Run: func(ctx context.Context, _ *reconcile.LabOperation) (reconcile.Result, error) {
		return reconcile.Result{}, fn(ctx)
	}}
}

func prepare(in Options) (*target, error) {
	if err := privateDir(in.Inputs); err != nil {
		return nil, err
	}

	cl, ok := in.Config.Clusters[in.Cluster]
	if !ok {
		return nil, errors.New("unknown live workload cluster")
	}

	name := in.Config.Management.Name
	for _, v := range []string{name, cl.Namespace, cl.CAPIObjectName(in.Cluster)} {
		if !validName(v) {
			return nil, errors.New("invalid live cluster or namespace name")
		}
	}

	root := in.Inputs

	t := &target{
		root:        root,
		name:        name,
		namespace:   cl.Namespace,
		workload:    cl.CAPIObjectName(in.Cluster),
		contextName: "kind-" + name,
		kubeconfig:  filepath.Join(root, "management.kubeconfig"),
		env:         os.Environ(),
		nodes:       1,
	}
	for _, w := range cl.Workers {
		t.nodes += int(w.Replicas)
	}

	if err := t.loadInputs(in); err != nil {
		return nil, err
	}

	if err := t.configureTools(in.Config.Global.Tools); err != nil {
		return nil, err
	}

	return t, nil
}

func validName(value string) bool {
	return value != "" && len(value) <= 63 &&
		strings.Trim(value, "abcdefghijklmnopqrstuvwxyz0123456789-") == "" &&
		!strings.HasPrefix(value, "-") && !strings.HasSuffix(value, "-")
}

func (t *target) loadInputs(in Options) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}

	t.lock, err = readBounded(
		config.ExpandPath(in.Config.Management.LockFile, filepath.Dir(in.ConfigPath), home),
		1<<20,
		false,
	)
	if err != nil {
		return err
	}

	if err := lockfile.Validate(t.lock); err != nil {
		return err
	}

	if err := t.extractPins(); err != nil {
		return err
	}

	for key, dst := range map[string]*[]byte{"cert-manager.yaml": &t.cert, "core-components.yaml": &t.core, "workload.yaml": &t.bundle} {
		*dst, err = readBounded(filepath.Join(t.root, key), 32<<20, true)
		if err != nil {
			return err
		}
	}

	if err := t.validateBundle(); err != nil {
		return err
	}

	return t.verifyProviderInputs()
}

func (t *target) configureTools(tools config.Tools) error {
	var err error

	t.kind, err = resolve(tools.Kind)
	if err != nil {
		return err
	}

	t.podman, err = resolve(tools.Podman)
	if err != nil {
		return err
	}

	kubectl, err := resolve(tools.Kubectl)
	if err != nil {
		return err
	}

	t.env = append(stripEnv(t.env), "KIND_EXPERIMENTAL_PROVIDER=podman")
	t.runner, err = bootstrap.NewKubectlProcess(kubectl, t.kubeconfig, t.env)

	return err
}

func stripEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if key != "KIND_EXPERIMENTAL_PROVIDER" && key != "KUBECONFIG" {
			out = append(out, entry)
		}
	}

	return out
}

func resolve(tool string) (string, error) {
	path, err := exec.LookPath(tool)
	if err != nil {
		return "", err
	}

	return filepath.Abs(path)
}

func privateDir(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return errors.New("absolute private live input directory required")
	}

	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return errors.New("live directory may not contain symbolic links")
	}

	// #nosec G703 -- This is the explicitly selected, canonical lab directory.
	info, err := os.Stat(path)
	if err != nil {
		return err
	}

	if !ownedPrivateDirectory(info) {
		return errors.New("live directory must be owned by this user with mode 0700")
	}

	return nil
}

func ownedPrivateDirectory(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.IsDir() && info.Mode().Perm() == 0o700 && int(stat.Uid) == os.Getuid()
}

func ensurePrivate(path string) error {
	// #nosec G703 -- The parent was checked as the caller-owned XDG runtime directory.
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}

	return privateDir(path)
}

func readBounded(path string, limit int64, private bool) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}

	if !info.Mode().IsRegular() || info.Size() > limit || private && info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("unsafe live input %s", filepath.Base(path))
	}

	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(data)) > limit {
		return nil, errors.New("live input exceeds size limit")
	}

	return data, err
}

func installation(root string) (string, error) {
	path := filepath.Join(root, "installation")

	data, err := readBounded(path, 128, true)
	if err == nil {
		id := string(data)

		raw, decodeErr := hex.DecodeString(id)
		if decodeErr != nil || len(raw) != 16 {
			return "", errors.New("invalid installation identity")
		}

		return id, nil
	}

	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	var raw [16]byte
	if _, err = rand.Read(raw[:]); err != nil {
		return "", err
	}

	id := hex.EncodeToString(raw[:])

	return id, writeOnce(path, []byte(id))
}

func writeOnce(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".live-up-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()

	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}

	closeErr := f.Close()

	if err != nil {
		return err
	}

	if closeErr != nil {
		return closeErr
	}

	if err := os.Link(f.Name(), path); err != nil {
		return err
	}

	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}

	defer func() { _ = dir.Close() }()

	return dir.Sync()
}

func (t *target) check(ctx context.Context) error {
	if err := privateDir(t.root); err != nil {
		return err
	}

	return t.lease.Check(ctx)
}

func (t *target) observeOwner(ctx context.Context, id string) (ownership.Identity, error) {
	if err := t.check(ctx); err != nil {
		return ownership.Identity{}, err
	}

	if id != kube.EnsureKindID {
		if _, err := t.managementUID(ctx); err != nil {
			return ownership.Identity{}, err
		}
	}

	if id == kube.EnsureWorkloadID {
		if _, err := t.currentWorkload(ctx); err != nil {
			return ownership.Identity{}, err
		}
	}

	return t.owner, nil
}

func (t *target) run(ctx context.Context, path string, args ...string) ([]byte, error) {
	result, err := execx.Run(ctx, execx.Request{Path: path, Args: args, Env: t.env, OutputLimit: 1 << 20})
	if err != nil && len(result.Stderr) > 0 {
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(string(result.Stderr)))
	}

	return result.Stdout, err
}

func (t *target) extractPins() error {
	raw, err := lockfile.Canonical(t.lock)
	if err != nil {
		return err
	}

	var pins struct {
		Kind struct {
			Node string `json:"node_image"`
		} `json:"kind"`
		CAPH struct {
			Source struct {
				SHA string `json:"sha256"`
			}
			Image struct{ Reference string }
		} `json:"cluster_api_hypervisor"`
	}
	if err := json.Unmarshal(raw, &pins); err != nil {
		return err
	}

	t.kindImage, t.providerImage, t.providerSHA = pins.Kind.Node, pins.CAPH.Image.Reference, pins.CAPH.Source.SHA

	return nil
}
