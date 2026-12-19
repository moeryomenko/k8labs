package singleplacement

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"

	"github.com/moeryomenko/k8labs/internal/experiment/evidence"
	"github.com/moeryomenko/k8labs/internal/experiment/preflight"
	"github.com/moeryomenko/k8labs/internal/kube"
	"github.com/moeryomenko/k8labs/internal/ownership"
)

const PauseImage = "registry.k8s.io/pause:3.10@sha256:ee6521f290b2168b6e0935a181d4cff9be1ac3f505666ef0e3c98fae8199917a"

type Settings struct {
	Client                                                    kubernetes.Interface
	Workload                                                  kube.Workload
	Workers                                                   []preflight.WorkerRef
	ControlPlane                                              preflight.WorkerRef
	Namespace                                                 string
	NamespaceUID                                              types.UID
	RunID, OwnerID                                            string
	Kubeconfig, SchedulerBinary, Image, ArtifactDir, LeaseDir string
}
type Summary struct {
	Format                    string    `json:"format"`
	Protocol                  string    `json:"protocol"`
	BindingSHA256             string    `json:"binding_sha256"`
	ClusterUID                types.UID `json:"cluster_uid"`
	NamespaceUID              types.UID `json:"namespace_uid"`
	CPUMillicores             int64     `json:"cpu_millicores"`
	MemoryBytes               int64     `json:"memory_bytes"`
	Profiles                  []string  `json:"profiles"`
	Bound                     int       `json:"bound_per_profile"`
	Rejected                  int       `json:"rejected_per_profile"`
	Ready                     int       `json:"ready_per_profile"`
	CleanupVerified           bool      `json:"cleanup_verified"`
	DefaultSchedulerUnchanged bool      `json:"default_scheduler_unchanged"`
	ExternalSchedulerStopped  bool      `json:"external_scheduler_stopped"`
}

type Session struct {
	cfg       Settings
	scheduler *scheduler
	release   func()
	closeOnce sync.Once
	closeErr  error
	mu        sync.Mutex
	started   bool
	closed    bool
}

// NewSession has no effects. Callers must register Close before Execute.
// Execute and Close must not be called concurrently.
func NewSession(cfg Settings) (*Session, error) {
	if invalidSessionConfig(cfg) || cfg.Image != PauseImage {
		return nil, errors.New("incomplete explicit qualification identity")
	}
	if len(validation.IsDNS1123Label(cfg.Namespace)) > 0 || len(validation.IsValidLabelValue(cfg.RunID)) > 0 ||
		len(validation.IsValidLabelValue(cfg.OwnerID)) > 0 {
		return nil, errors.New("invalid namespace or ownership labels")
	}
	for _, p := range []string{cfg.Kubeconfig, cfg.SchedulerBinary, cfg.ArtifactDir, cfg.LeaseDir} {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return nil, errors.New("qualification paths must be absolute and clean")
		}
	}
	return &Session{
		cfg:       cfg,
		scheduler: &scheduler{binary: cfg.SchedulerBinary, kubeconfig: cfg.Kubeconfig, directory: cfg.ArtifactDir},
	}, nil
}

func invalidSessionConfig(cfg Settings) bool {
	return cfg.Client == nil || cfg.Workload.Reader == nil || cfg.Workload.Identity.SystemNamespaceUID == "" ||
		len(cfg.Workers) != 3 ||
		cfg.ControlPlane.Name == "" ||
		cfg.ControlPlane.UID == "" ||
		cfg.Namespace == "" ||
		cfg.NamespaceUID == "" ||
		cfg.RunID == "" ||
		cfg.OwnerID == ""
}

// Close stops the owned external scheduler before releasing the run lease.
func (s *Session) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.closeOnce.Do(func() {
		if s.scheduler != nil {
			s.closeErr = s.scheduler.Close()
		}
		if s.release != nil {
			s.release()
		}
	})
	return s.closeErr
}

type schedulerBaseline struct {
	UID        types.UID
	SpecDigest string
}

func (s *Session) defaultScheduler(ctx context.Context) (schedulerBaseline, error) {
	pods, err := s.cfg.Client.CoreV1().
		Pods("kube-system").
		List(ctx, metav1.ListOptions{LabelSelector: "component=kube-scheduler"})
	if err != nil {
		return schedulerBaseline{}, err
	}
	if len(pods.Items) != 1 || pods.Items[0].UID == "" || pods.Items[0].Spec.NodeName != s.cfg.ControlPlane.Name {
		return schedulerBaseline{}, errors.New("default scheduler identity not uniquely verified")
	}
	raw, err := json.Marshal(pods.Items[0].Spec)
	if err != nil {
		return schedulerBaseline{}, err
	}
	hash := sha256.Sum256(raw)
	return schedulerBaseline{UID: pods.Items[0].UID, SpecDigest: hex.EncodeToString(hash[:])}, nil
}

// Execute is an explicit disposable-cluster qualification path. Normal CLI
// dispatch does not register it. The caller must own the environment and lease.
func (s *Session) Execute(ctx context.Context) (summary Summary, err error) {
	s.mu.Lock()
	if s.started || s.closed {
		s.mu.Unlock()
		return summary, errors.New("qualification session already used or closed")
	}
	s.started = true
	s.mu.Unlock()
	stage := "deadline"
	validatedArtifacts := false
	defer func() {
		if e := s.scheduler.Close(); e != nil {
			err = errors.Join(err, e)
		}
		if err != nil {
			if e := writeFailure(s.cfg.ArtifactDir, stage, !validatedArtifacts); e != nil {
				err = errors.Join(err, fmt.Errorf("persist failure: %w", e))
			}
		}
		if e := s.Close(); e != nil {
			err = errors.Join(err, e)
		}
	}()
	if _, ok := ctx.Deadline(); !ok {
		return summary, errors.New("qualification requires a deadline")
	}
	stage = "artifacts"
	info, err := os.Lstat(s.cfg.ArtifactDir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return summary, errors.New("artifact directory must be an existing real directory")
	}
	entries, err := os.ReadDir(s.cfg.ArtifactDir)
	if err != nil {
		return summary, err
	}
	if len(entries) != 0 {
		return summary, errors.New("artifact directory must be empty")
	}
	validatedArtifacts = true
	stage = "lease"
	release, err := ownership.Acquire(
		ctx,
		s.cfg.LeaseDir,
		[]ownership.Scope{{Level: ownership.Cluster, Name: string(s.cfg.Workload.Identity.SystemNamespaceUID)}},
	)
	if err != nil {
		return summary, err
	}
	s.release = release
	stage = nodesLabel
	expected := map[string]types.UID{s.cfg.ControlPlane.Name: s.cfg.ControlPlane.UID}
	boot := make(map[string]string)
	names := make([]string, 0, 3)
	for _, ref := range s.cfg.Workers {
		if ref.Name == "" || ref.UID == "" || expected[ref.Name] != "" {
			return summary, errors.New("invalid worker binding")
		}
		expected[ref.Name] = ref.UID
		names = append(names, ref.Name)
		node, e := s.cfg.Client.CoreV1().Nodes().Get(ctx, ref.Name, metav1.GetOptions{})
		if e != nil {
			return summary, e
		}
		if node.UID != ref.UID || node.Status.NodeInfo.BootID == "" {
			return summary, errors.New("worker UID or boot ID mismatch")
		}
		boot[ref.Name] = node.Status.NodeInfo.BootID
	}
	sort.Strings(names)
	base := podRun{
		Pods:          s.cfg.Client.CoreV1().Pods(s.cfg.Namespace),
		Namespaces:    s.cfg.Client.CoreV1().Namespaces(),
		Nodes:         s.cfg.Client.CoreV1().Nodes(),
		Namespace:     s.cfg.Namespace,
		NamespaceUID:  s.cfg.NamespaceUID,
		RunID:         s.cfg.RunID,
		OwnerID:       s.cfg.OwnerID,
		Workers:       names,
		ExpectedNodes: expected,
		WorkerBootIDs: boot,
		ControlPlane:  s.cfg.ControlPlane.Name,
		Image:         s.cfg.Image,
	}
	stage = fieldNamespace
	if err := base.verifyNamespace(ctx); err != nil {
		return summary, err
	}
	stage = nodesLabel
	if err := base.verifyNodes(ctx); err != nil {
		return summary, err
	}
	stage = "default-scheduler"
	initial, err := s.defaultScheduler(ctx)
	if err != nil {
		return summary, err
	}
	stage = capacityLabel
	slots, err := preflight.FreeSlots(ctx, s.cfg.Workload, s.cfg.Workers)
	if err != nil {
		return summary, err
	}
	cpu, err := SelectCPU(slots)
	if err != nil {
		return summary, err
	}
	stage = "binding"
	binding := map[string]any{
		"format":            "k8labs.single-placement-binding/v1",
		"protocol":          "k8labs.disposable-kind-dynamic-cpu/v1",
		"cluster_uid":       s.cfg.Workload.Identity.SystemNamespaceUID,
		fieldNamespace:      s.cfg.Namespace,
		"namespace_uid":     s.cfg.NamespaceUID,
		"run_id":            s.cfg.RunID,
		"owner_id":          s.cfg.OwnerID,
		"control_plane":     s.cfg.ControlPlane,
		"workers":           s.cfg.Workers,
		"worker_boot_ids":   boot,
		capacityLabel:       slots,
		"cpu_millicores":    cpu,
		"memory_bytes":      MemoryBytes,
		"pause_image":       s.cfg.Image,
		"scheduler_sha256":  SchedulerDigest,
		"default_scheduler": initial,
	}
	bindingBytes, err := json.Marshal(binding)
	if err != nil {
		return summary, err
	}
	bindingBytes = append(bindingBytes, 10)
	bindingHash := evidence.Hash(bindingBytes)
	if err := evidence.WriteNewBytes(filepath.Join(s.cfg.ArtifactDir, "binding.json"), bindingBytes); err != nil {
		return summary, err
	}
	claimHash := sha256.Sum256([]byte(string(s.cfg.Workload.Identity.SystemNamespaceUID) + "\x00" + s.cfg.RunID))
	claim := filepath.Join(s.cfg.LeaseDir, "single-placement-"+hex.EncodeToString(claimHash[:])+".json")
	if err = evidence.WriteNewBytes(claim, bindingBytes); err != nil {
		return summary, fmt.Errorf("run identity already claimed or cannot be persisted: %w", err)
	}
	clusterHash := sha256.Sum256([]byte(string(s.cfg.Workload.Identity.SystemNamespaceUID)))
	dirtyMarker := filepath.Join(s.cfg.LeaseDir, "single-placement-active-"+hex.EncodeToString(clusterHash[:])+".json")
	if err = evidence.WriteNewBytes(dirtyMarker, bindingBytes); err != nil {
		return summary, fmt.Errorf("prior qualification requires recovery: %w", err)
	}
	stage = "scheduler-start"
	if err := s.scheduler.Start(ctx); err != nil {
		return summary, err
	}
	for _, pair := range []struct{ name, scheduler string }{{leastLabel, LeastScheduler}, {valueMost, MostScheduler}} {
		stage = pair.name
		if err := s.scheduler.Verify(ctx); err != nil {
			return summary, err
		}
		fresh, e := preflight.FreeSlots(ctx, s.cfg.Workload, s.cfg.Workers)
		if e != nil {
			return summary, e
		}
		observed, e := SelectCPU(fresh)
		if e != nil || observed != cpu {
			return summary, errors.New("free capacity changed before burst")
		}
		dir := filepath.Join(s.cfg.ArtifactDir, pair.name)
		if e := os.Mkdir(dir, 0o700); e != nil {
			return summary, e
		}
		run := base
		run.Scheduler = pair.scheduler
		run.CPUMillicores = cpu
		run.Directory = dir
		phase, cancel := context.WithTimeout(ctx, 110*time.Second)
		result, e := run.runPods(phase)
		cancel()
		if e != nil {
			return summary, e
		}
		if result.Simulated || result.Bound != 12 || result.Rejected != 3 || len(result.Latencies) != 12 {
			return summary, errors.New("incomplete qualification result")
		}
		if e := s.scheduler.Verify(ctx); e != nil {
			return summary, e
		}
	}
	stage = "restore"
	if err := s.scheduler.Close(); err != nil {
		return summary, err
	}
	final, err := s.defaultScheduler(ctx)
	if err != nil || final != initial {
		return summary, errors.New("default scheduler changed")
	}
	if err := base.verifyNamespace(ctx); err != nil {
		return summary, err
	}
	if err := base.verifyNodes(ctx); err != nil {
		return summary, err
	}
	remaining, err := base.Pods.List(ctx, metav1.ListOptions{})
	if err != nil || len(remaining.Items) != 0 {
		return summary, errors.New("qualification pods remain")
	}
	if err = os.Remove(dirtyMarker); err != nil {
		return summary, fmt.Errorf("clear verified active marker: %w", err)
	}
	summary = Summary{
		Format:                    "k8labs.single-placement-qualification/v1",
		Protocol:                  "k8labs.disposable-kind-dynamic-cpu/v1",
		BindingSHA256:             bindingHash,
		ClusterUID:                s.cfg.Workload.Identity.SystemNamespaceUID,
		NamespaceUID:              s.cfg.NamespaceUID,
		CPUMillicores:             cpu,
		MemoryBytes:               MemoryBytes,
		Profiles:                  []string{leastLabel, valueMost},
		Bound:                     12,
		Rejected:                  3,
		Ready:                     12,
		CleanupVerified:           true,
		DefaultSchedulerUnchanged: true,
		ExternalSchedulerStopped:  true,
	}
	raw, err := json.Marshal(summary)
	if err != nil {
		return summary, err
	}
	if err := evidence.WriteNewBytes(filepath.Join(s.cfg.ArtifactDir, "result.json"), append(raw, 10)); err != nil {
		return summary, err
	}
	return summary, nil
}
