// Package singleplacement is an opt-in disposable Kind qualification binary.
package singleplacement

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/moeryomenko/k8labs/internal/experiment/preflight"
	qual "github.com/moeryomenko/k8labs/internal/experiment/singleplacement"
	"github.com/moeryomenko/k8labs/internal/kube"
)

type values []string

func (v *values) String() string     { return strings.Join(*v, ",") }
func (v *values) Set(s string) error { *v = append(*v, s); return nil }

func TestQualification(t *testing.T) {
	if flag.Lookup("confirm-disposable-kind").Value.String() != "true" &&
		os.Getenv("K8LABS_FAKE_GINKGO_PREFLIGHT") != "1" {
		t.Skip("explicit disposable Kind qualification not enabled")
	}

	RegisterFailHandler(Fail)
	RunSpecs(t, "Single-cluster placement qualification")
}

func TestQualificationFlagsFailBeforeClusterAccess(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(
		self,
		"-test.run=^TestQualification$",
		"--confirm-disposable-kind",
		"--qualification-kubeconfig=/nonexistent",
		"--context=kind-k8labs-single",
		"--kube-system-uid=cluster",
		"--namespace=k8labs-qualification-test",
		"--namespace-uid=ns",
		"--run-id=run",
		"--owner-id=owner",
		"--scheduler-binary=/nonexistent-scheduler",
		"--scheduler-sha256="+qual.SchedulerDigest,
		"--image="+qual.PauseImage,
		"--artifact-dir=/nonexistent-artifacts",
		"--lease-dir=/nonexistent-leases",
		"--control-plane=k8labs-single-control-plane=cp",
		"--worker=k8labs-single-worker=w1",
		"--worker=k8labs-single-worker2=w2",
		"--worker=k8labs-single-worker3=w3",
	)

	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "/nonexistent") || strings.Contains(string(out), "flag redefined") ||
		strings.Contains(string(out), "flag provided but not defined") {
		t.Fatalf("flags or fail-closed check failed: %v: %s", err, out)
	}
}

func ref(raw string) (preflight.WorkerRef, error) {
	name, uid, ok := strings.Cut(raw, "=")
	if !ok || name == "" || uid == "" {
		return preflight.WorkerRef{}, fmt.Errorf("invalid NAME=UID")
	}

	return preflight.WorkerRef{Name: name, UID: types.UID(uid)}, nil
}

type qualificationOptions struct {
	kubeconfig      *string
	contextName     *string
	clusterUID      *string
	namespace       *string
	namespaceUID    *string
	runID           *string
	ownerID         *string
	schedulerBinary *string
	schedulerSHA    *string
	image           *string
	artifactDir     *string
	leaseDir        *string
	controlPlane    *string
	workers         *values
}

func explicitSettings(ctx context.Context, opts qualificationOptions) (qual.Settings, error) {
	if *opts.contextName != "kind-k8labs-single" || !strings.HasPrefix(*opts.namespace, "k8labs-qualification-") ||
		*opts.schedulerSHA != qual.SchedulerDigest ||
		*opts.image != qual.PauseImage {
		return qual.Settings{}, fmt.Errorf("qualification context, namespace, scheduler or image not approved")
	}

	if !filepath.IsAbs(*opts.kubeconfig) || filepath.Clean(*opts.kubeconfig) != *opts.kubeconfig {
		return qual.Settings{}, fmt.Errorf("absolute explicit kubeconfig required")
	}

	raw, err := clientcmd.LoadFromFile(*opts.kubeconfig)
	if err != nil {
		return qual.Settings{}, err
	}

	if raw.CurrentContext != *opts.contextName {
		return qual.Settings{}, fmt.Errorf("kubeconfig current context mismatch")
	}

	selected := raw.Contexts[*opts.contextName]
	if selected == nil {
		return qual.Settings{}, fmt.Errorf("missing explicit context")
	}

	cluster := raw.Clusters[selected.Cluster]

	auth := raw.AuthInfos[selected.AuthInfo]
	if cluster == nil || auth == nil || cluster.InsecureSkipTLSVerify || cluster.ProxyURL != "" ||
		len(cluster.CertificateAuthorityData) == 0 ||
		len(auth.ClientCertificateData) == 0 ||
		len(auth.ClientKeyData) == 0 ||
		auth.Exec != nil ||
		auth.AuthProvider != nil ||
		auth.Token != "" ||
		auth.TokenFile != "" ||
		auth.Impersonate != "" {
		return qual.Settings{}, fmt.Errorf("unsupported kubeconfig credentials")
	}

	endpoint, err := url.Parse(cluster.Server)
	if err != nil || endpoint.Scheme != "https" || endpoint.User != nil || endpoint.RawQuery != "" ||
		endpoint.Fragment != "" ||
		(endpoint.Path != "" && endpoint.Path != "/") {
		return qual.Settings{}, fmt.Errorf("invalid API endpoint")
	}

	ip := net.ParseIP(endpoint.Hostname())
	if ip == nil || !ip.IsLoopback() {
		return qual.Settings{}, fmt.Errorf("disposable API must use loopback")
	}

	clientConfig := clientcmd.NewNonInteractiveClientConfig(*raw, *opts.contextName, &clientcmd.ConfigOverrides{}, nil)

	config, err := clientConfig.ClientConfig()
	if err != nil {
		return qual.Settings{}, err
	}

	clientset, err := kubernetes.NewForConfig(config)
	if err != nil {
		return qual.Settings{}, err
	}

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		return qual.Settings{}, err
	}

	reader, err := crclient.New(config, crclient.Options{Scheme: scheme})
	if err != nil {
		return qual.Settings{}, err
	}

	bound, err := kube.BindWorkload(ctx, reader, reader, kube.Identity{SystemNamespaceUID: types.UID(*opts.clusterUID)})
	if err != nil {
		return qual.Settings{}, err
	}

	cp, err := ref(*opts.controlPlane)
	if err != nil || cp.Name != "k8labs-single-control-plane" {
		return qual.Settings{}, fmt.Errorf("invalid control-plane binding")
	}

	want := map[string]bool{"k8labs-single-worker": true, "k8labs-single-worker2": true, "k8labs-single-worker3": true}

	if len(*opts.workers) != 3 {
		return qual.Settings{}, fmt.Errorf("three worker bindings required")
	}

	var refs []preflight.WorkerRef

	for _, v := range *opts.workers {
		worker, e := ref(v)
		if e != nil || !want[worker.Name] {
			return qual.Settings{}, fmt.Errorf("invalid worker binding")
		}

		delete(want, worker.Name)
		refs = append(refs, worker)
	}

	return qual.Settings{
		Client:          clientset,
		Workload:        bound,
		Workers:         refs,
		ControlPlane:    cp,
		Namespace:       *opts.namespace,
		NamespaceUID:    types.UID(*opts.namespaceUID),
		RunID:           *opts.runID,
		OwnerID:         *opts.ownerID,
		Kubeconfig:      *opts.kubeconfig,
		SchedulerBinary: *opts.schedulerBinary,
		Image:           *opts.image,
		ArtifactDir:     *opts.artifactDir,
		LeaseDir:        *opts.leaseDir,
	}, nil
}

func TestMain(m *testing.M) {
	kubeconfig := flag.String("qualification-kubeconfig", "", "explicit disposable Kind kubeconfig")
	contextName := flag.String("context", "", "explicit context")
	clusterUID := flag.String("kube-system-uid", "", "kube-system UID")
	namespace := flag.String("namespace", "", "owned namespace")
	namespaceUID := flag.String("namespace-uid", "", "owned namespace UID")
	runID := flag.String("run-id", "", "run label")
	ownerID := flag.String("owner-id", "", "owner label")
	schedulerBinary := flag.String("scheduler-binary", "", "pinned scheduler binary")
	schedulerSHA := flag.String("scheduler-sha256", "", "pinned scheduler digest")
	image := flag.String("image", "", "preloaded pinned image")
	artifactDir := flag.String("artifact-dir", "", "empty artifact directory")
	leaseDir := flag.String("lease-dir", "", "shared lease directory")
	controlPlane := flag.String("control-plane", "", "control plane NAME=UID")
	optIn := flag.Bool("confirm-disposable-kind", false, "explicitly authorize disposable qualification")

	var workers values
	flag.Var(&workers, "worker", "worker NAME=UID, repeated three times")
	opts := qualificationOptions{
		kubeconfig: kubeconfig, contextName: contextName, clusterUID: clusterUID, namespace: namespace, namespaceUID: namespaceUID, runID: runID, ownerID: ownerID, schedulerBinary: schedulerBinary, schedulerSHA: schedulerSHA, image: image, artifactDir: artifactDir, leaseDir: leaseDir, controlPlane: controlPlane, workers: &workers,
	}

	_ = Describe("isolated Kind placement", func() {
		It("measures both disposable scheduler profiles", Serial, SpecTimeout(5*time.Minute), func(ctx SpecContext) {
			bounded, cancel := context.WithTimeout(ctx, 4*time.Minute+30*time.Second)
			defer cancel()

			if !*optIn && os.Getenv("K8LABS_FAKE_GINKGO_PREFLIGHT") == "1" {
				exerciseFakePreflight(bounded)
				return
			}

			settings, err := explicitSettings(bounded, opts)
			if err != nil {
				err = errors.Join(err, qual.WriteFailure(*artifactDir, "settings"))
			}

			Expect(err).NotTo(HaveOccurred())

			session, err := qual.NewSession(settings)
			if err != nil {
				err = errors.Join(err, qual.WriteFailure(*artifactDir, "session"))
			}

			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func(_ SpecContext) { Expect(session.Close()).To(Succeed()) }, NodeTimeout(time.Minute))

			summary, err := session.Execute(bounded)
			Expect(err).NotTo(HaveOccurred())
			Expect(summary.CleanupVerified).To(BeTrue())
			Expect(summary.DefaultSchedulerUnchanged).To(BeTrue())
			Expect(summary.ExternalSchedulerStopped).To(BeTrue())
			_, err = fmt.Fprintf(
				GinkgoWriter,
				"qualification complete: %d bound and %d rejected per profile\n",
				summary.Bound,
				summary.Rejected,
			)
			Expect(err).NotTo(HaveOccurred())
		})
	})

	os.Exit(m.Run())
}
