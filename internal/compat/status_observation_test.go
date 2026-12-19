package compat

import (
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
)

const (
	statusTestManagementUID      = "management-uid"
	statusTestWorkloadUID        = "workload-uid"
	statusTestManagementContext  = "kind-k8labs-mgmt"
	statusTestWorkloadContext    = "workload"
	statusTestNamespace          = "default"
	statusTestProviderNamespace  = "hypervisor-system"
	statusTestClusterName        = labName
	statusTestInjectedFailure    = "injected failure"
	statusTestVersionPath        = "/version"
	statusTestKubeSystemPath     = "/api/v1/namespaces/kube-system"
	statusTestNodePrefix         = "/api/v1/nodes/"
	statusTestCRDPrefix          = "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/"
	statusTestDeploymentPath     = "/apis/apps/v1/namespaces/" + statusTestProviderNamespace + "/deployments/controller-manager"
	statusTestClusterPrefix      = "/apis/cluster.x-k8s.io/v1beta2/namespaces/" + statusTestNamespace + "/clusters/"
	statusTestMachinesPath       = "/apis/cluster.x-k8s.io/v1beta2/namespaces/" + statusTestNamespace + "/machines"
	statusTestControlPlaneLabel  = "node-role.kubernetes.io/control-plane"
	statusTestMachineCPLabel     = "cluster.x-k8s.io/control-plane"
	statusTestConditionFalse     = "False"
	statusTestContentType        = "application/json"
	statusTestJSONContentTypeKey = "Content-Type"
	statusTestJSONAPIVersion     = `apiVersion`
	statusTestJSONKind           = fieldKind
	statusTestJSONMetadata       = metadataLabel
	statusTestJSONName           = nameKey
	statusTestJSONStatus         = commandStatus
	statusTestJSONConditions     = `conditions`
	statusTestJSONType           = `type`
	statusTestJSONNamespace      = `namespace`
	statusTestJSONResourceVer    = `resourceVersion`
	statusTestJSONUID            = uidKey
	statusTestJSONSpec           = specKey
	statusTestJSONLabels         = labelsKey
	statusTestJSONHost           = `host`
	statusTestJSONPort           = `port`
	statusTestClusterAPIVersion  = `cluster.x-k8s.io/v1beta2`
)

type statusAPIRequest struct {
	method string
	path   string
	query  string
}

type statusAPIServer struct {
	t                   *testing.T
	server              *httptest.Server
	mu                  sync.Mutex
	requests            []statusAPIRequest
	kubeSystemUID       string
	kubeSystemCode      int
	versionCode         int
	crdCodes            map[string]int
	crdEstablished      map[string]bool
	deploymentCode      int
	deploymentAvailable bool
	clusterCode         int
	cluster             map[string]any
	machinesCode        int
	machines            []map[string]any
	nodes               map[string]map[string]any
	nodeCodes           map[string]int
}

func newStatusAPIServer(t *testing.T, kubeSystemUID string) *statusAPIServer {
	t.Helper()

	server := &statusAPIServer{
		t:                   t,
		kubeSystemUID:       kubeSystemUID,
		crdCodes:            map[string]int{},
		crdEstablished:      map[string]bool{},
		deploymentAvailable: true,
		nodes:               map[string]map[string]any{},
		nodeCodes:           map[string]int{},
	}
	server.server = httptest.NewTLSServer(http.HandlerFunc(server.handle))
	t.Cleanup(server.server.Close)
	t.Cleanup(func() {
		for _, request := range server.recorded() {
			if request.method != http.MethodGet {
				t.Errorf("status observation sent %s %s; only GET is allowed", request.method, request.path)
			}
		}
	})

	return server
}

func (s *statusAPIServer) record(r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.requests = append(s.requests, statusAPIRequest{r.Method, r.URL.Path, r.URL.RawQuery})
}

func (s *statusAPIServer) recorded() []statusAPIRequest {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]statusAPIRequest(nil), s.requests...)
}

func (s *statusAPIServer) requestCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.requests)
}

func (s *statusAPIServer) handle(w http.ResponseWriter, r *http.Request) {
	s.record(r)

	if r.Method != http.MethodGet {
		s.writeStatusError(w, http.StatusMethodNotAllowed)
		return
	}

	switch {
	case r.URL.Path == statusTestVersionPath:
		s.handleVersion(w)
	case strings.HasPrefix(r.URL.Path, statusTestCRDPrefix):
		s.handleCRD(w, filepath.Base(r.URL.Path))
	case r.URL.Path == statusTestDeploymentPath:
		s.handleDeployment(w)
	case strings.HasPrefix(r.URL.Path, statusTestClusterPrefix):
		s.handleCluster(w)
	case r.URL.Path == statusTestMachinesPath:
		s.handleMachines(w)
	case strings.HasPrefix(r.URL.Path, statusTestNodePrefix):
		s.handleNode(w, strings.TrimPrefix(r.URL.Path, statusTestNodePrefix))
	case r.URL.Path == statusTestKubeSystemPath:
		s.handleKubeSystem(w)
	default:
		s.writeStatusError(w, http.StatusNotFound)
	}
}

func (s *statusAPIServer) handleVersion(w http.ResponseWriter) {
	if s.versionCode != 0 {
		s.writeStatusError(w, s.versionCode)

		return
	}

	s.writeJSON(w, http.StatusOK, map[string]any{
		"major":      "1",
		"minor":      "37",
		"gitVersion": "v1.37.0",
	})
}

func (s *statusAPIServer) handleCRD(w http.ResponseWriter, name string) {
	if code := s.crdCodes[name]; code != 0 {
		s.writeStatusError(w, code)

		return
	}

	established := true
	if value, ok := s.crdEstablished[name]; ok {
		established = value
	}

	status := conditionTrue
	if !established {
		status = statusTestConditionFalse
	}

	s.writeJSON(w, http.StatusOK, map[string]any{
		statusTestJSONAPIVersion: "apiextensions.k8s.io/v1",
		statusTestJSONKind:       "CustomResourceDefinition",
		statusTestJSONMetadata:   map[string]any{statusTestJSONName: name},
		statusTestJSONStatus: map[string]any{
			statusTestJSONConditions: []any{
				map[string]any{statusTestJSONType: "Established", statusTestJSONStatus: status},
			},
		},
	})
}

func (s *statusAPIServer) handleDeployment(w http.ResponseWriter) {
	if s.deploymentCode != 0 {
		s.writeStatusError(w, s.deploymentCode)

		return
	}

	status := statusTestConditionFalse
	if s.deploymentAvailable {
		status = conditionTrue
	}

	s.writeJSON(w, http.StatusOK, map[string]any{
		statusTestJSONAPIVersion: "apps/v1",
		statusTestJSONKind:       "Deployment",
		statusTestJSONMetadata: map[string]any{
			statusTestJSONName:      "controller-manager",
			statusTestJSONNamespace: statusTestProviderNamespace,
		},
		statusTestJSONStatus: map[string]any{
			statusTestJSONConditions: []any{
				map[string]any{statusTestJSONType: "Available", statusTestJSONStatus: status},
			},
		},
	})
}

func (s *statusAPIServer) handleCluster(w http.ResponseWriter) {
	if s.clusterCode != 0 {
		s.writeStatusError(w, s.clusterCode)

		return
	}

	if s.cluster == nil {
		s.writeStatusError(w, http.StatusNotFound)

		return
	}

	s.writeJSON(w, http.StatusOK, s.cluster)
}

func (s *statusAPIServer) handleMachines(w http.ResponseWriter) {
	if s.machinesCode != 0 {
		s.writeStatusError(w, s.machinesCode)

		return
	}

	items := s.machines
	if items == nil {
		items = []map[string]any{}
	}

	s.writeJSON(w, http.StatusOK, map[string]any{
		statusTestJSONAPIVersion: statusTestClusterAPIVersion,
		statusTestJSONKind:       "MachineList",
		statusTestJSONMetadata:   map[string]any{statusTestJSONResourceVer: "1"},
		"items":                  items,
	})
}

func (s *statusAPIServer) handleNode(w http.ResponseWriter, name string) {
	if code := s.nodeCodes[name]; code != 0 {
		s.writeStatusError(w, code)

		return
	}

	node, ok := s.nodes[name]
	if !ok {
		s.writeStatusError(w, http.StatusNotFound)

		return
	}

	s.writeJSON(w, http.StatusOK, node)
}

func (s *statusAPIServer) handleKubeSystem(w http.ResponseWriter) {
	if s.kubeSystemCode != 0 {
		s.writeStatusError(w, s.kubeSystemCode)

		return
	}

	metadata := map[string]any{statusTestJSONName: "kube-system"}
	if s.kubeSystemUID != "" {
		metadata[statusTestJSONUID] = s.kubeSystemUID
	}

	s.writeJSON(w, http.StatusOK, map[string]any{
		statusTestJSONAPIVersion: "v1",
		statusTestJSONKind:       "Namespace",
		statusTestJSONMetadata:   metadata,
	})
}

func (s *statusAPIServer) writeStatusError(w http.ResponseWriter, code int) {
	reason := "InternalError"

	switch code {
	case http.StatusNotFound:
		reason = "NotFound"
	case http.StatusForbidden:
		reason = "Forbidden"
	case http.StatusMethodNotAllowed:
		reason = "MethodNotAllowed"
	}

	s.writeJSON(w, code, map[string]any{
		statusTestJSONAPIVersion: "v1",
		statusTestJSONKind:       "Status",
		statusTestJSONStatus:     "Failure",
		"message":                statusTestInjectedFailure,
		"reason":                 reason,
		"code":                   code,
	})
}

func (s *statusAPIServer) writeJSON(w http.ResponseWriter, code int, value any) {
	if code == 0 {
		code = http.StatusOK
	}

	w.Header().Set(statusTestJSONContentTypeKey, statusTestContentType)
	w.WriteHeader(code)

	if err := json.NewEncoder(w).Encode(value); err != nil {
		s.t.Errorf("encode fake API response: %v", err)
	}
}

func writeStatusKubeconfig(t *testing.T, dir, name, contextName string, server *httptest.Server) string {
	t.Helper()

	return writeStatusKubeconfigDER(t, dir, name, contextName, server.URL, server.Certificate().Raw)
}

func writeStatusKubeconfigDER(
	t *testing.T,
	dir, name, contextName, serverURL string,
	certDER []byte,
) string {
	t.Helper()

	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})
	encoded := base64.StdEncoding.EncodeToString(ca)
	body := fmt.Sprintf(
		"apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster:\n    server: %s\n    certificate-authority-data: %s\ncontexts:\n- name: %s\n  context: {cluster: c, user: u}\ncurrent-context: %s\nusers:\n- name: u\n  user: {}\n",
		serverURL,
		encoded,
		contextName,
		contextName,
	)

	return writeCompatConfig(t, dir, name, body)
}

func statusServerEndpoint(t *testing.T, server *httptest.Server) (hostResult string, portResult int64) {
	t.Helper()

	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}

	port, err := strconv.ParseInt(parsed.Port(), 10, 64)
	if err != nil {
		t.Fatal(err)
	}

	return parsed.Hostname(), port
}

func statusClusterObjectFor(
	t *testing.T,
	name string,
	target *httptest.Server,
	mutate func(map[string]any),
) map[string]any {
	t.Helper()

	host, port := statusServerEndpoint(t, target)

	object := map[string]any{
		statusTestJSONAPIVersion: statusTestClusterAPIVersion,
		statusTestJSONKind:       "Cluster",
		statusTestJSONMetadata: map[string]any{
			statusTestJSONName:        name,
			statusTestJSONNamespace:   statusTestNamespace,
			statusTestJSONUID:         "cluster-uid",
			statusTestJSONResourceVer: "1",
		},
		statusTestJSONSpec: map[string]any{
			"controlPlaneEndpoint": map[string]any{statusTestJSONHost: host, statusTestJSONPort: port},
		},
	}
	if mutate != nil {
		mutate(object)
	}

	return object
}

func statusMachineObject(cluster, name string, controlPlane bool, nodeName string) map[string]any {
	labels := map[string]any{}
	if controlPlane {
		labels[statusTestMachineCPLabel] = ""
	}

	return map[string]any{
		statusTestJSONAPIVersion: statusTestClusterAPIVersion,
		statusTestJSONKind:       "Machine",
		statusTestJSONMetadata: map[string]any{
			statusTestJSONName:        name,
			statusTestJSONNamespace:   statusTestNamespace,
			statusTestJSONUID:         "machine-uid-" + name,
			statusTestJSONResourceVer: "1",
			statusTestJSONLabels:      labels,
		},
		statusTestJSONSpec: map[string]any{
			"clusterName": cluster,
			"providerID":  "hypervisor://" + cluster + "/" + name,
		},
		statusTestJSONStatus: map[string]any{
			"nodeRef": map[string]any{statusTestJSONName: nodeName, statusTestJSONUID: "node-uid-" + nodeName},
		},
	}
}

func statusNodeObject(
	cluster, name string,
	controlPlane bool,
	ready corev1.ConditionStatus,
) map[string]any {
	labels := map[string]any{}
	if controlPlane {
		labels[statusTestControlPlaneLabel] = ""
	}

	return map[string]any{
		statusTestJSONAPIVersion: "v1",
		statusTestJSONKind:       "Node",
		statusTestJSONMetadata: map[string]any{
			statusTestJSONName:        name,
			statusTestJSONUID:         "node-uid-" + name,
			statusTestJSONResourceVer: "1",
			statusTestJSONLabels:      labels,
		},
		statusTestJSONSpec: map[string]any{
			"providerID": "hypervisor://" + cluster + "/" + name,
		},
		statusTestJSONStatus: map[string]any{
			statusTestJSONConditions: []any{
				map[string]any{
					statusTestJSONType:   "Ready",
					statusTestJSONStatus: string(ready),
					"lastHeartbeatTime":  time.Now().UTC().Format(time.RFC3339),
				},
			},
		},
	}
}

func statusThreeMachines(
	cluster string,
	states ...corev1.ConditionStatus,
) (machineResult []map[string]any, nodeResult map[string]map[string]any) {
	if len(states) == 0 {
		states = []corev1.ConditionStatus{
			corev1.ConditionTrue,
			corev1.ConditionTrue,
			corev1.ConditionTrue,
		}
	}

	names := []string{"cp-0", "worker-0", "worker-1"}
	control := []bool{true, false, false}
	machines := make([]map[string]any, 0, len(names))
	nodes := make(map[string]map[string]any, len(names))

	for index, name := range names {
		machines = append(machines, statusMachineObject(cluster, name, control[index], name))
		nodes[name] = statusNodeObject(cluster, name, control[index], states[index])
	}

	return machines, nodes
}

type statusLiveFixture struct {
	dir                string
	store              string
	kind               string
	cfg                string
	mgmt               *statusAPIServer
	work               *statusAPIServer
	mgmtKubeconfig     string
	workloadKubeconfig string
}

func newStatusLiveFixture(t *testing.T) *statusLiveFixture {
	t.Helper()

	dir := t.TempDir()
	t.Setenv("HOME", dir)

	kind := writeFakeKind(t, dir, "printf '%s\\n' k8labs-mgmt\n")
	store := filepath.Join(dir, statusTestStoreEnv)
	cfg := statusConfig(t, dir, kind, store)
	mgmt := newStatusAPIServer(t, statusTestManagementUID)
	work := newStatusAPIServer(t, statusTestWorkloadUID)
	mgmtKubeconfig := writeStatusKubeconfig(t, dir, "management.yaml", statusTestManagementContext, mgmt.server)
	workloadKubeconfig := writeStatusKubeconfig(t, dir, "workload.yaml", statusTestWorkloadContext, work.server)

	return &statusLiveFixture{
		dir:                dir,
		store:              store,
		kind:               kind,
		cfg:                cfg,
		mgmt:               mgmt,
		work:               work,
		mgmtKubeconfig:     mgmtKubeconfig,
		workloadKubeconfig: workloadKubeconfig,
	}
}

func (f *statusLiveFixture) baseArgs() []string {
	return []string{
		quietFlag,
		configFlag,
		f.cfg,
		commandCluster,
		commandStatus,
		"--management-kubeconfig",
		f.mgmtKubeconfig,
		"--workload-kubeconfig",
		f.workloadKubeconfig,
	}
}

func (f *statusLiveFixture) run(t *testing.T, extra ...string) (stdoutResult, stderrResult string, errResult error) {
	t.Helper()

	return executeCompatCLI(append(f.baseArgs(), extra...)...)
}

func (f *statusLiveFixture) observe(t *testing.T, extra ...string) statusTestReport {
	t.Helper()

	args := append([]string{outputFlagName, jsonFormat}, extra...)

	stdout, stderr, err := f.run(t, args...)
	if err != nil || stderr != "" {
		t.Fatalf("stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}

	return parseStatusReport(t, stdout)
}

func (f *statusLiveFixture) assertStoreAbsent(t *testing.T) {
	t.Helper()

	if _, err := os.Lstat(f.store); !os.IsNotExist(err) {
		t.Fatalf("status created snapshot store: %v", err)
	}
}

func TestStatusKindUpObservationStates(t *testing.T) {
	t.Run("api unreachable", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("HOME", dir)

		closed := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		serverURL := closed.URL
		certDER := append([]byte(nil), closed.Certificate().Raw...)
		closed.Close()

		kind := writeFakeKind(t, dir, "printf '%s\\n' k8labs-mgmt\n")
		store := filepath.Join(dir, statusTestStoreEnv)
		cfg := statusConfig(t, dir, kind, store)
		kubeconfig := writeStatusKubeconfigDER(
			t,
			dir,
			"management.yaml",
			statusTestManagementContext,
			serverURL,
			certDER,
		)

		stdout, stderr, err := executeCompatCLI(
			quietFlag,
			configFlag,
			cfg,
			commandCluster,
			commandStatus,
			"--management-kubeconfig",
			kubeconfig,
			outputFlagName,
			jsonFormat,
		)
		if err != nil || stderr != "" {
			t.Fatalf("stdout=%q stderr=%q err=%v", stdout, stderr, err)
		}

		report := parseStatusReport(t, stdout)
		if report.State != statusStateKindUp || !report.Facts.Kind || report.Facts.API ||
			report.Facts.CAPI || report.Facts.Workload || report.Facts.ReadyKnown {
			t.Fatalf("report=%+v", report)
		}

		if _, statErr := os.Lstat(store); !os.IsNotExist(statErr) {
			t.Fatalf("status created snapshot store: %v", statErr)
		}
	})

	t.Run("crd not found", func(t *testing.T) {
		f := newStatusLiveFixture(t)
		f.mgmt.crdCodes["clusters.cluster.x-k8s.io"] = http.StatusNotFound

		report := f.observe(t)
		if report.State != statusStateKindUp || !report.Facts.Kind || !report.Facts.API ||
			report.Facts.CAPI || report.Facts.Workload || f.work.requestCount() != 0 {
			t.Fatalf("report=%+v work requests=%d", report, f.work.requestCount())
		}

		f.assertStoreAbsent(t)
	})

	t.Run("crd not established", func(t *testing.T) {
		f := newStatusLiveFixture(t)
		f.mgmt.crdEstablished["clusters.cluster.x-k8s.io"] = false

		report := f.observe(t)
		if report.State != statusStateKindUp || !report.Facts.Kind || !report.Facts.API ||
			report.Facts.CAPI || report.Facts.Workload {
			t.Fatalf("report=%+v", report)
		}
	})

	t.Run("deployment not found", func(t *testing.T) {
		f := newStatusLiveFixture(t)
		f.mgmt.deploymentCode = http.StatusNotFound

		report := f.observe(t)
		if report.State != statusStateKindUp || !report.Facts.API || report.Facts.CAPI || report.Facts.Workload {
			t.Fatalf("report=%+v", report)
		}
	})

	t.Run("deployment not available", func(t *testing.T) {
		f := newStatusLiveFixture(t)
		f.mgmt.deploymentAvailable = false

		report := f.observe(t)
		if report.State != statusStateKindUp || !report.Facts.API || report.Facts.CAPI || report.Facts.Workload {
			t.Fatalf("report=%+v", report)
		}
	})

	t.Run("workload absent", func(t *testing.T) {
		f := newStatusLiveFixture(t)

		report := f.observe(t)
		if report.State != statusStateKindUp || !report.Facts.Kind || !report.Facts.API ||
			!report.Facts.CAPI || report.Facts.Workload || f.work.requestCount() != 0 {
			t.Fatalf("report=%+v work requests=%d", report, f.work.requestCount())
		}

		f.assertStoreAbsent(t)
	})
}

func TestStatusManagementObservationErrors(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*statusLiveFixture)
	}{
		{
			"crd forbidden",
			func(f *statusLiveFixture) { f.mgmt.crdCodes["clusters.cluster.x-k8s.io"] = http.StatusForbidden },
		},
		{
			"crd server error",
			func(f *statusLiveFixture) {
				f.mgmt.crdCodes["clusters.cluster.x-k8s.io"] = http.StatusInternalServerError
			},
		},
		{
			"deployment forbidden",
			func(f *statusLiveFixture) { f.mgmt.deploymentCode = http.StatusForbidden },
		},
		{
			"deployment server error",
			func(f *statusLiveFixture) { f.mgmt.deploymentCode = http.StatusInternalServerError },
		},
		{
			"cluster forbidden",
			func(f *statusLiveFixture) { f.mgmt.clusterCode = http.StatusForbidden },
		},
		{
			"cluster server error",
			func(f *statusLiveFixture) { f.mgmt.clusterCode = http.StatusInternalServerError },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStatusLiveFixture(t)
			tc.setup(f)

			stdout, stderr, err := f.run(t, outputFlagName, jsonFormat)
			if err == nil || !strings.Contains(err.Error(), statusTestInjectedFailure) ||
				stdout != "" || stderr != "" {
				t.Fatalf("stdout=%q stderr=%q err=%v", stdout, stderr, err)
			}

			f.assertStoreAbsent(t)
		})
	}
}

func TestStatusWorkloadUnverifiedStates(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *statusLiveFixture)
		check func(*testing.T, *statusLiveFixture)
	}{
		{
			"mismatched endpoint",
			func(t *testing.T, f *statusLiveFixture) {
				f.mgmt.cluster = statusClusterObjectFor(t, labName, f.work.server, func(object map[string]any) {
					endpoint := object[statusTestJSONSpec].(map[string]any)["controlPlaneEndpoint"].(map[string]any)
					endpoint[statusTestJSONPort] = endpoint[statusTestJSONPort].(int64) + 1
				})
			},
			func(t *testing.T, f *statusLiveFixture) {
				for _, request := range f.mgmt.recorded() {
					if strings.HasSuffix(request.path, "/machines") {
						t.Fatal("machine listing ran before endpoint matched")
					}
				}
			},
		},
		{
			"missing cluster uid",
			func(t *testing.T, f *statusLiveFixture) {
				f.mgmt.cluster = statusClusterObjectFor(t, labName, f.work.server, func(object map[string]any) {
					delete(object[statusTestJSONMetadata].(map[string]any), statusTestJSONUID)
				})
			},
			nil,
		},
		{
			"missing resource version",
			func(t *testing.T, f *statusLiveFixture) {
				f.mgmt.cluster = statusClusterObjectFor(t, labName, f.work.server, func(object map[string]any) {
					delete(object[statusTestJSONMetadata].(map[string]any), statusTestJSONResourceVer)
				})
			},
			nil,
		},
		{
			"deleting cluster",
			func(t *testing.T, f *statusLiveFixture) {
				f.mgmt.cluster = statusClusterObjectFor(t, labName, f.work.server, func(object map[string]any) {
					object[statusTestJSONMetadata].(map[string]any)["deletionTimestamp"] = time.Now().UTC().Format(time.RFC3339)
				})
			},
			nil,
		},
		{
			"machines not found",
			func(t *testing.T, f *statusLiveFixture) {
				f.mgmt.cluster = statusClusterObjectFor(t, labName, f.work.server, nil)
				f.mgmt.machinesCode = http.StatusNotFound
			},
			nil,
		},
		{
			"no machines",
			func(t *testing.T, f *statusLiveFixture) {
				f.mgmt.cluster = statusClusterObjectFor(t, labName, f.work.server, nil)
			},
			func(t *testing.T, f *statusLiveFixture) {
				for _, request := range f.work.recorded() {
					if strings.HasPrefix(request.path, statusTestNodePrefix) {
						t.Fatal("nodes observed without machines")
					}
				}
			},
		},
		{
			"machine count mismatch",
			func(t *testing.T, f *statusLiveFixture) {
				f.mgmt.cluster = statusClusterObjectFor(t, labName, f.work.server, nil)
				machines, nodes := statusThreeMachines(labName)
				f.mgmt.machines = machines[:2]
				f.work.nodes = nodes
			},
			func(t *testing.T, f *statusLiveFixture) {
				for _, request := range f.work.recorded() {
					if strings.HasPrefix(request.path, statusTestNodePrefix) {
						t.Fatal("nodes observed despite machine count mismatch")
					}
				}
			},
		},
		{
			"node not found",
			func(t *testing.T, f *statusLiveFixture) {
				f.mgmt.cluster = statusClusterObjectFor(t, labName, f.work.server, nil)
				machines, nodes := statusThreeMachines(labName)
				f.mgmt.machines = machines

				delete(nodes, "worker-0")
				f.work.nodes = nodes
			},
			nil,
		},
		{
			"unknown node readiness",
			func(t *testing.T, f *statusLiveFixture) {
				f.mgmt.cluster = statusClusterObjectFor(t, labName, f.work.server, nil)
				machines, nodes := statusThreeMachines(labName)
				f.mgmt.machines = machines
				nodes["worker-0"][statusTestJSONStatus].(map[string]any)[statusTestJSONConditions] = []any{}
				f.work.nodes = nodes
			},
			nil,
		},
		{
			"missing control plane machine",
			func(t *testing.T, f *statusLiveFixture) {
				f.mgmt.cluster = statusClusterObjectFor(t, labName, f.work.server, nil)
				machines, nodes := statusThreeMachines(labName)
				delete(machines[0][statusTestJSONMetadata].(map[string]any)[statusTestJSONLabels].(map[string]any), statusTestMachineCPLabel)
				f.mgmt.machines = machines
				f.work.nodes = nodes
			},
			nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStatusLiveFixture(t)
			tc.setup(t, f)

			report := f.observe(t)

			wantFacts := statusTestFacts{
				Kind:     true,
				API:      true,
				CAPI:     true,
				Workload: true,
				Expected: 3,
			}
			if report.State != statusStateWorkloadUnverified || report.Facts != wantFacts {
				t.Fatalf("report=%+v facts=%+v", report, report.Facts)
			}

			if tc.check != nil {
				tc.check(t, f)
			}

			f.assertStoreAbsent(t)
		})
	}
}

func TestStatusWorkloadObservationErrors(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *statusLiveFixture)
		want  string
	}{
		{
			"machines forbidden",
			func(t *testing.T, f *statusLiveFixture) {
				f.mgmt.cluster = statusClusterObjectFor(t, labName, f.work.server, nil)
				f.mgmt.machinesCode = http.StatusForbidden
			},
			"list workload machines",
		},
		{
			"machines server error",
			func(t *testing.T, f *statusLiveFixture) {
				f.mgmt.cluster = statusClusterObjectFor(t, labName, f.work.server, nil)
				f.mgmt.machinesCode = http.StatusInternalServerError
			},
			"list workload machines",
		},
		{
			"node forbidden",
			func(t *testing.T, f *statusLiveFixture) {
				f.mgmt.cluster = statusClusterObjectFor(t, labName, f.work.server, nil)
				machines, nodes := statusThreeMachines(labName)
				f.mgmt.machines = machines
				f.work.nodes = nodes
				f.work.nodeCodes["cp-0"] = http.StatusForbidden
			},
			"read workload node cp-0",
		},
		{
			"node server error",
			func(t *testing.T, f *statusLiveFixture) {
				f.mgmt.cluster = statusClusterObjectFor(t, labName, f.work.server, nil)
				machines, nodes := statusThreeMachines(labName)
				f.mgmt.machines = machines
				f.work.nodes = nodes
				f.work.nodeCodes["cp-0"] = http.StatusInternalServerError
			},
			"read workload node cp-0",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStatusLiveFixture(t)
			tc.setup(t, f)

			stdout, stderr, err := f.run(t, outputFlagName, jsonFormat)
			if err == nil || !strings.Contains(err.Error(), tc.want) ||
				!strings.Contains(err.Error(), statusTestInjectedFailure) ||
				stdout != "" || stderr != "" {
				t.Fatalf("stdout=%q stderr=%q err=%v", stdout, stderr, err)
			}
		})
	}
}

func TestStatusWorkloadUpAndCompleteStates(t *testing.T) {
	for _, tc := range []struct {
		name      string
		states    []corev1.ConditionStatus
		wantState string
		wantReady int
	}{
		{
			"complete",
			[]corev1.ConditionStatus{corev1.ConditionTrue, corev1.ConditionTrue, corev1.ConditionTrue},
			statusComplete,
			3,
		},
		{
			"partial",
			[]corev1.ConditionStatus{corev1.ConditionTrue, corev1.ConditionFalse, corev1.ConditionTrue},
			statusStateWorkloadUp,
			2,
		},
		{
			"none ready",
			[]corev1.ConditionStatus{corev1.ConditionFalse, corev1.ConditionFalse, corev1.ConditionFalse},
			statusStateWorkloadUp,
			0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStatusLiveFixture(t)
			f.mgmt.cluster = statusClusterObjectFor(t, labName, f.work.server, nil)
			machines, nodes := statusThreeMachines(labName, tc.states...)
			f.mgmt.machines = machines
			f.work.nodes = nodes

			report := f.observe(t)

			wantFacts := statusTestFacts{
				Kind:       true,
				API:        true,
				CAPI:       true,
				Workload:   true,
				Ready:      tc.wantReady,
				Expected:   3,
				ReadyKnown: true,
			}
			if report.State != tc.wantState || report.Facts != wantFacts {
				t.Fatalf("report=%+v facts=%+v", report, report.Facts)
			}

			text, stderr, err := f.run(t)

			wantLine := fmt.Sprintf("  workload nodes: %d/3 Ready\n", tc.wantReady)
			if err != nil || stderr != "" || !strings.Contains(text, wantLine) ||
				!strings.Contains(text, "  snapshots: none\n") {
				t.Fatalf("stdout=%q stderr=%q err=%v", text, stderr, err)
			}

			f.assertStoreAbsent(t)
		})
	}
}

// Legacy --nodes printed raw `kubectl get nodes` output from the configured
// workload kubeconfig. The Go route keeps typed observation and reports only a
// verified readiness summary, omitting nodes when readiness is unknown.
func TestStatusNodesFlagLocksSafeSummary(t *testing.T) {
	t.Run("complete includes summary", func(t *testing.T) {
		f := newStatusLiveFixture(t)
		f.mgmt.cluster = statusClusterObjectFor(t, labName, f.work.server, nil)
		machines, nodes := statusThreeMachines(labName)
		f.mgmt.machines = machines
		f.work.nodes = nodes

		report := f.observe(t, "--nodes")
		if report.State != statusComplete || report.Nodes == nil || *report.Nodes != "3/3 Ready" {
			t.Fatalf("report=%+v", report)
		}

		text, stderr, err := f.run(t, "--nodes")
		if err != nil || stderr != "" ||
			!strings.HasSuffix(text, "  snapshots: none\n3/3 Ready\n") {
			t.Fatalf("stdout=%q stderr=%q err=%v", text, stderr, err)
		}
	})

	t.Run("workload unverified omits nodes", func(t *testing.T) {
		f := newStatusLiveFixture(t)
		f.mgmt.cluster = statusClusterObjectFor(t, labName, f.work.server, func(object map[string]any) {
			endpoint := object[statusTestJSONSpec].(map[string]any)["controlPlaneEndpoint"].(map[string]any)
			endpoint[statusTestJSONHost] = "other.invalid"
		})

		report := f.observe(t, "--nodes")
		if report.State != statusStateWorkloadUnverified || report.Nodes != nil {
			t.Fatalf("report=%+v", report)
		}

		raw := decodeStatusJSON(t, statusJSONFor(t, f, "--nodes"))
		if _, exists := raw["nodes"]; exists {
			t.Fatalf("nodes present for unverified workload: %+v", raw)
		}

		text, stderr, err := f.run(t, "--nodes")
		if err != nil || stderr != "" ||
			!strings.Contains(text, "  workload nodes: readiness unknown\n") ||
			!strings.HasSuffix(text, "  snapshots: none\n") {
			t.Fatalf("stdout=%q stderr=%q err=%v", text, stderr, err)
		}
	})

	t.Run("kind-up omits nodes", func(t *testing.T) {
		f := newStatusLiveFixture(t)

		report := f.observe(t, "--nodes")
		if report.State != statusStateKindUp || report.Nodes != nil {
			t.Fatalf("report=%+v", report)
		}

		text, stderr, err := f.run(t, "--nodes")
		if err != nil || stderr != "" || !strings.HasSuffix(text, "  snapshots: none\n") {
			t.Fatalf("stdout=%q stderr=%q err=%v", text, stderr, err)
		}
	})
}

func statusJSONFor(t *testing.T, f *statusLiveFixture, extra ...string) string {
	t.Helper()

	args := append([]string{outputFlagName, jsonFormat}, extra...)

	stdout, stderr, err := f.run(t, args...)
	if err != nil || stderr != "" {
		t.Fatalf("stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}

	return stdout
}

func TestClassifyClusterStateParityMatrix(t *testing.T) {
	for _, tc := range []struct {
		name  string
		facts statusFacts
		want  string
	}{
		{statusStateAbsent, statusFacts{}, statusStateAbsent},
		{"kind up api unreachable", statusFacts{Kind: true}, statusStateKindUp},
		{"kind up capi not ready", statusFacts{Kind: true, API: true}, statusStateKindUp},
		{"kind up workload absent", statusFacts{Kind: true, API: true, CAPI: true}, statusStateKindUp},
		{
			"workload unverified",
			statusFacts{Kind: true, API: true, CAPI: true, Workload: true, Expected: 3},
			statusStateWorkloadUnverified,
		},
		{
			"workload up zero expected",
			statusFacts{Kind: true, API: true, CAPI: true, Workload: true, ReadyKnown: true},
			statusStateWorkloadUp,
		},
		{
			"workload up partial",
			statusFacts{Kind: true, API: true, CAPI: true, Workload: true, Ready: 2, Expected: 3, ReadyKnown: true},
			statusStateWorkloadUp,
		},
		{
			"complete",
			statusFacts{Kind: true, API: true, CAPI: true, Workload: true, Ready: 3, Expected: 3, ReadyKnown: true},
			statusComplete,
		},
		{
			"capi false dominates stale workload",
			statusFacts{Kind: true, API: true, Workload: true, ReadyKnown: true, Expected: 1, Ready: 1},
			statusStateKindUp,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyClusterState(tc.facts); got != tc.want {
				t.Fatalf("classifyClusterState(%+v) = %q, want %q", tc.facts, got, tc.want)
			}
		})
	}
}

func TestStatusExplicitKubeconfigGuards(t *testing.T) {
	t.Run("absent kind requires no kubeconfig flags", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("HOME", dir)
		kind := writeFakeKind(t, dir, statusTestKindAbsentBody)
		store := filepath.Join(dir, statusTestStoreEnv)
		cfg := statusConfig(t, dir, kind, store)

		stdout, stderr, err := executeCompatCLI(
			quietFlag,
			configFlag,
			cfg,
			commandCluster,
			commandStatus,
			outputFlagName,
			jsonFormat,
		)
		if err != nil || stderr != "" || parseStatusReport(t, stdout).State != statusStateAbsent {
			t.Fatalf("stdout=%q stderr=%q err=%v", stdout, stderr, err)
		}
	})

	t.Run("missing management flag", func(t *testing.T) {
		f := newStatusLiveFixture(t)

		stdout, stderr, err := executeCompatCLI(
			quietFlag,
			configFlag,
			f.cfg,
			commandCluster,
			commandStatus,
			"--workload-kubeconfig",
			f.workloadKubeconfig,
		)
		if err == nil || err.Error() != "explicit --management-kubeconfig required for management inspection" ||
			stdout != "" || stderr != "" || f.mgmt.requestCount() != 0 || f.work.requestCount() != 0 {
			t.Fatalf("stdout=%q stderr=%q err=%v", stdout, stderr, err)
		}
	})

	for _, tc := range []struct {
		name string
		path func(*testing.T, *statusLiveFixture) string
		want string
	}{
		{
			"missing management file",
			func(t *testing.T, f *statusLiveFixture) string {
				return filepath.Join(f.dir, "missing-management.yaml")
			},
			"failed to read kubeconfig ",
		},
		{
			"management symlink",
			func(t *testing.T, f *statusLiveFixture) string {
				link := filepath.Join(f.dir, "management-link.yaml")
				if err := os.Symlink(f.mgmtKubeconfig, link); err != nil {
					t.Fatal(err)
				}

				return link
			},
			"kubeconfig must not be a symlink",
		},
		{
			"management directory",
			func(t *testing.T, f *statusLiveFixture) string {
				path := filepath.Join(f.dir, "management-dir")
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}

				return path
			},
			"kubeconfig must be a regular file",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStatusLiveFixture(t)
			path := tc.path(t, f)

			stdout, stderr, err := executeCompatCLI(
				quietFlag,
				configFlag,
				f.cfg,
				commandCluster,
				commandStatus,
				"--management-kubeconfig",
				path,
				"--workload-kubeconfig",
				f.workloadKubeconfig,
			)
			if err == nil || !strings.Contains(err.Error(), tc.want) ||
				stdout != "" || stderr != "" || f.mgmt.requestCount() != 0 || f.work.requestCount() != 0 {
				t.Fatalf("stdout=%q stderr=%q err=%v", stdout, stderr, err)
			}
		})
	}

	t.Run("management exec auth rejected without running", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("HOME", dir)
		marker := filepath.Join(dir, "exec-ran")
		kind := writeFakeKind(t, dir, "printf '%s\\n' k8labs-mgmt\n")
		store := filepath.Join(dir, statusTestStoreEnv)
		cfg := statusConfig(t, dir, kind, store)
		path := writeCompatConfig(
			t,
			dir,
			"exec.yaml",
			"apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster:\n    server: https://example.invalid\n    certificate-authority-data: YQ==\ncontexts:\n- name: "+statusTestManagementContext+"\n  context: {cluster: c, user: u}\ncurrent-context: "+statusTestManagementContext+"\nusers:\n- name: u\n  user:\n    exec: {apiVersion: client.authentication.k8s.io/v1, command: touch, args: [\""+marker+"\"]}\n",
		)

		stdout, _, err := executeCompatCLI(
			quietFlag,
			configFlag,
			cfg,
			commandCluster,
			commandStatus,
			"--management-kubeconfig",
			path,
		)
		if err == nil || err.Error() != statusRESTUnsupportedCredentials || stdout != "" {
			t.Fatalf("stdout=%q err=%v", stdout, err)
		}

		if _, statErr := os.Lstat(marker); !os.IsNotExist(statErr) {
			t.Fatalf("exec credential ran: %v", statErr)
		}
	})

	t.Run("management auth provider rejected", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("HOME", dir)
		kind := writeFakeKind(t, dir, "printf '%s\\n' k8labs-mgmt\n")
		store := filepath.Join(dir, statusTestStoreEnv)
		cfg := statusConfig(t, dir, kind, store)
		path := writeCompatConfig(
			t,
			dir,
			"auth-provider.yaml",
			"apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster:\n    server: https://example.invalid\n    certificate-authority-data: YQ==\ncontexts:\n- name: "+statusTestManagementContext+"\n  context: {cluster: c, user: u}\ncurrent-context: "+statusTestManagementContext+"\nusers:\n- name: u\n  user:\n    auth-provider: {name: oidc}\n",
		)

		stdout, _, err := executeCompatCLI(
			quietFlag,
			configFlag,
			cfg,
			commandCluster,
			commandStatus,
			"--management-kubeconfig",
			path,
		)
		if err == nil || err.Error() != statusRESTUnsupportedCredentials || stdout != "" {
			t.Fatalf("stdout=%q err=%v", stdout, err)
		}
	})

	t.Run("missing workload flag", func(t *testing.T) {
		f := newStatusLiveFixture(t)
		f.mgmt.cluster = statusClusterObjectFor(t, labName, f.work.server, nil)

		stdout, stderr, err := executeCompatCLI(
			quietFlag,
			configFlag,
			f.cfg,
			commandCluster,
			commandStatus,
			"--management-kubeconfig",
			f.mgmtKubeconfig,
		)
		if err == nil || err.Error() != "explicit --workload-kubeconfig required for node inspection" ||
			stdout != "" || stderr != "" || f.work.requestCount() != 0 {
			t.Fatalf("stdout=%q stderr=%q err=%v", stdout, stderr, err)
		}
	})

	t.Run("missing workload file", func(t *testing.T) {
		f := newStatusLiveFixture(t)
		f.mgmt.cluster = statusClusterObjectFor(t, labName, f.work.server, nil)

		missing := filepath.Join(f.dir, "missing-workload.yaml")

		stdout, stderr, err := executeCompatCLI(
			quietFlag,
			configFlag,
			f.cfg,
			commandCluster,
			commandStatus,
			"--management-kubeconfig",
			f.mgmtKubeconfig,
			"--workload-kubeconfig",
			missing,
		)
		if err == nil || !strings.Contains(err.Error(), "failed to read kubeconfig "+missing) ||
			stdout != "" || stderr != "" || f.work.requestCount() != 0 {
			t.Fatalf("stdout=%q stderr=%q err=%v", stdout, stderr, err)
		}
	})

	t.Run("workload symlink rejected", func(t *testing.T) {
		f := newStatusLiveFixture(t)
		f.mgmt.cluster = statusClusterObjectFor(t, labName, f.work.server, nil)

		link := filepath.Join(f.dir, "workload-link.yaml")
		if err := os.Symlink(f.workloadKubeconfig, link); err != nil {
			t.Fatal(err)
		}

		stdout, stderr, err := executeCompatCLI(
			quietFlag,
			configFlag,
			f.cfg,
			commandCluster,
			commandStatus,
			"--management-kubeconfig",
			f.mgmtKubeconfig,
			"--workload-kubeconfig",
			link,
		)
		if err == nil || !strings.Contains(err.Error(), "kubeconfig must not be a symlink") ||
			stdout != "" || stderr != "" || f.work.requestCount() != 0 {
			t.Fatalf("stdout=%q stderr=%q err=%v", stdout, stderr, err)
		}
	})

	t.Run("same identity rejected", func(t *testing.T) {
		f := newStatusLiveFixture(t)
		f.mgmt.cluster = statusClusterObjectFor(t, labName, f.work.server, nil)

		stdout, stderr, err := executeCompatCLI(
			quietFlag,
			configFlag,
			f.cfg,
			commandCluster,
			commandStatus,
			"--management-kubeconfig",
			f.mgmtKubeconfig,
			"--workload-kubeconfig",
			f.mgmtKubeconfig,
		)
		if err == nil || err.Error() != "management and workload identity must be distinct and verified" ||
			stdout != "" || stderr != "" {
			t.Fatalf("stdout=%q stderr=%q err=%v", stdout, stderr, err)
		}
	})

	t.Run("missing management identity rejected", func(t *testing.T) {
		f := newStatusLiveFixture(t)
		f.mgmt.kubeSystemUID = ""
		f.mgmt.cluster = statusClusterObjectFor(t, labName, f.work.server, nil)

		stdout, _, err := f.run(t)
		if err == nil || err.Error() != "management and workload identity must be distinct and verified" || stdout != "" {
			t.Fatalf("stdout=%q err=%v", stdout, err)
		}
	})

	for _, tc := range []struct {
		name  string
		setup func(*statusLiveFixture)
		want  string
	}{
		{
			"management identity forbidden",
			func(f *statusLiveFixture) { f.mgmt.kubeSystemCode = http.StatusForbidden },
			"management identity unavailable",
		},
		{
			"workload identity forbidden",
			func(f *statusLiveFixture) { f.work.kubeSystemCode = http.StatusForbidden },
			"workload identity unavailable",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStatusLiveFixture(t)
			f.mgmt.cluster = statusClusterObjectFor(t, labName, f.work.server, nil)
			tc.setup(f)

			stdout, _, err := f.run(t)
			if err == nil || !strings.Contains(err.Error(), tc.want) ||
				!strings.Contains(err.Error(), statusTestInjectedFailure) || stdout != "" {
				t.Fatalf("stdout=%q err=%v", stdout, err)
			}
		})
	}

	t.Run("relative and tilde kubeconfig flags", func(t *testing.T) {
		f := newStatusLiveFixture(t)
		t.Chdir(f.dir)

		for _, flag := range []string{"management.yaml", "~/management.yaml"} {
			stdout, stderr, err := executeCompatCLI(
				quietFlag,
				configFlag,
				f.cfg,
				commandCluster,
				commandStatus,
				"--management-kubeconfig",
				flag,
				outputFlagName,
				jsonFormat,
			)
			if err != nil || stderr != "" || parseStatusReport(t, stdout).State != statusStateKindUp {
				t.Fatalf("flag=%q stdout=%q stderr=%q err=%v", flag, stdout, stderr, err)
			}
		}
	})

	t.Run("tilde flag requires HOME", func(t *testing.T) {
		dir := t.TempDir()
		kind := writeFakeKind(t, dir, "printf '%s\\n' k8labs-mgmt\n")
		store := filepath.Join(dir, statusTestStoreEnv)
		cfg := statusConfigWithEdits(t, dir, kind, store, func(text string) string {
			replacements := [][2]string{
				{"~/.cache/k8labs", filepath.Join(dir, "cache")},
				{"~/.config/k8labs/host-agent", filepath.Join(dir, "agent")},
				{"~/.local/state/k8labs/locks", filepath.Join(dir, "locks")},
			}
			for _, replacement := range replacements {
				text = strings.Replace(text, replacement[0], replacement[1], 1)
			}

			return text
		})
		t.Setenv("HOME", "")

		stdout, _, err := executeCompatCLI(
			quietFlag,
			configFlag,
			cfg,
			commandCluster,
			commandStatus,
			"--management-kubeconfig",
			"~/management.yaml",
		)

		want := `validation error: cannot expand "~/management.yaml": HOME is not set`
		if err == nil || err.Error() != want || stdout != "" {
			t.Fatalf("stdout=%q err=%v want=%q", stdout, err, want)
		}
	})
}

func TestStatusClusterSelectionAndCapiName(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	kind := writeFakeKind(t, dir, "printf '%s\\n' k8labs-mgmt\n")
	store := filepath.Join(dir, statusTestStoreEnv)
	cfg := statusConfigWithEdits(t, dir, kind, store, func(text string) string {
		start := strings.Index(text, "  k8labs:\n")
		if start < 0 {
			t.Fatal("base config missing k8labs cluster")

			return text
		}

		block := text[start:]

		return text + strings.Replace(block, "  k8labs:\n", "  other:\n    capi_name: demo-capi\n", 1)
	})

	writeCompatPublishedSnapshot(t, store, labName, snapshotIDOne, 123)

	otherID := "2026-10-16T00-00-00Z"
	writeCompatPublishedSnapshot(t, store, "other", otherID, 124)

	mgmt := newStatusAPIServer(t, statusTestManagementUID)
	work := newStatusAPIServer(t, statusTestWorkloadUID)
	mgmt.cluster = statusClusterObjectFor(t, "demo-capi", work.server, nil)
	machines, nodes := statusThreeMachines("demo-capi")
	mgmt.machines = machines
	work.nodes = nodes
	mgmtKubeconfig := writeStatusKubeconfig(t, dir, "management.yaml", statusTestManagementContext, mgmt.server)
	workloadKubeconfig := writeStatusKubeconfig(t, dir, "workload.yaml", statusTestWorkloadContext, work.server)

	stdout, stderr, err := executeCompatCLI(
		quietFlag,
		configFlag,
		cfg,
		clusterFlag,
		"other",
		commandCluster,
		commandStatus,
		"--management-kubeconfig",
		mgmtKubeconfig,
		"--workload-kubeconfig",
		workloadKubeconfig,
		outputFlagName,
		jsonFormat,
	)
	if err != nil || stderr != "" {
		t.Fatalf("stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}

	report := parseStatusReport(t, stdout)
	if report.Cluster != "other" || report.State != statusComplete ||
		len(report.Snapshots) != 1 || report.Snapshots[0] != otherID {
		t.Fatalf("report=%+v", report)
	}

	sawCluster := false
	sawMachines := false

	for _, request := range mgmt.recorded() {
		if request.path == statusTestClusterPrefix+"demo-capi" {
			sawCluster = true
		}

		if request.path == statusTestMachinesPath {
			if !strings.Contains(request.query, "demo-capi") {
				t.Fatalf("machine selector missing capi name: %q", request.query)
			}

			sawMachines = true
		}
	}

	if !sawCluster || !sawMachines {
		t.Fatalf("requests=%+v", mgmt.recorded())
	}
}
