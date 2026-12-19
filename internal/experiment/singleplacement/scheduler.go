package singleplacement

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"sigs.k8s.io/yaml"
)

const (
	SchedulerDigest = "b9c0b12b99d0eeddf85f0a2318868dca88b0de5fa50826a96b5a53e9e6a00132"
	LeastScheduler  = "k8labs-qualification-least"
	MostScheduler   = "k8labs-qualification-most"
)

type scheduler struct {
	binary, kubeconfig, directory, endpoint, configPath, certPath, keyPath string
	cmd                                                                    *exec.Cmd
	client                                                                 *http.Client
	done                                                                   chan struct{}
	waitErr                                                                error
	log                                                                    *os.File
	mu                                                                     sync.Mutex
}

func loopbackCertificate(dir string) (resultCert, resultKey string, resultRoots *x509.CertPool, resultErr error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", nil, err
	}

	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return "", "", nil, err
	}

	now := time.Now()
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "k8labs-qualification"},
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              now.Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA:                  true,
		BasicConstraintsValid: true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return "", "", nil, err
	}

	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", "", nil, err
	}

	certPath, keyPath := filepath.Join(dir, "scheduler-tls.crt"), filepath.Join(dir, "scheduler-tls.key")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		return "", "", nil, err
	}

	if err = os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		_ = os.Remove(certPath)
		return "", "", nil, err
	}

	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return "", "", nil, err
	}

	roots := x509.NewCertPool()
	roots.AddCert(cert)

	return certPath, keyPath, roots, nil
}

type cappedWriter struct {
	target    io.Writer
	remaining int64
}

func (w *cappedWriter) Write(b []byte) (int, error) {
	original := len(b)
	if int64(len(b)) > w.remaining {
		b = b[:w.remaining]
	}

	if len(b) > 0 {
		n, err := w.target.Write(b)

		w.remaining -= int64(n)
		if err != nil {
			return n, err
		}
	}

	return original, nil
}

func schedulerConfiguration(kubeconfig string) map[string]any {
	return map[string]any{
		"apiVersion":       "kubescheduler.config.k8s.io/v1",
		"kind":             "KubeSchedulerConfiguration",
		"clientConnection": map[string]any{"kubeconfig": kubeconfig},
		"leaderElection":   map[string]any{"leaderElect": false},
		"profiles": []any{
			map[string]any{
				"schedulerName": LeastScheduler,
				"plugins": map[string]any{
					"score": map[string]any{"enabled": []any{map[string]any{nameKey: policyNodeResourcesFit, valueWeight: 1}}},
				},
			},
			map[string]any{
				"schedulerName": MostScheduler,
				"pluginConfig": []any{
					map[string]any{
						nameKey: policyNodeResourcesFit,
						"args": map[string]any{
							"scoringStrategy": map[string]any{
								"type": "MostAllocated",
								"resources": []any{
									map[string]any{nameKey: "cpu", valueWeight: 1},
									map[string]any{nameKey: "memory", valueWeight: 1},
								},
							},
						},
					},
				},
				"plugins": map[string]any{
					"score": map[string]any{"enabled": []any{map[string]any{nameKey: policyNodeResourcesFit, valueWeight: 1}}},
				},
			},
		},
	}
}

func (s *scheduler) Start(ctx context.Context) error {
	success := false
	defer s.closeUnlessStarted(&success)

	if err := verifySchedulerBinary(s); err != nil {
		return err
	}

	addr, port, err := configureScheduler(s)
	if err != nil {
		return err
	}

	roots, err := s.prepareSchedulerFiles()
	if err != nil {
		return err
	}

	if err := s.launchScheduler(addr, port, roots); err != nil {
		return err
	}

	if err := s.waitReady(ctx); err != nil {
		return err
	}

	success = true

	return nil
}

func (s *scheduler) closeUnlessStarted(success *bool) {
	if !*success {
		_ = s.Close()
	}
}

func validateSchedulerPaths(s *scheduler) error {
	if !filepath.IsAbs(s.binary) || !filepath.IsAbs(s.kubeconfig) || !filepath.IsAbs(s.directory) {
		return errors.New("scheduler paths must be absolute")
	}

	return nil
}

func verifySchedulerBinary(s *scheduler) error {
	if err := validateSchedulerPaths(s); err != nil {
		return err
	}

	info, err := os.Lstat(s.binary)
	if err != nil {
		return err
	}

	if !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return errors.New("scheduler must be a regular executable")
	}

	f, err := os.Open(s.binary)
	if err != nil {
		return err
	}

	hash := sha256.New()
	_, err = io.Copy(hash, io.LimitReader(f, 1<<30))
	closeErr := f.Close()

	if err != nil {
		return err
	}

	if closeErr != nil {
		return closeErr
	}

	if hex.EncodeToString(hash.Sum(nil)) != SchedulerDigest {
		return errors.New("scheduler digest mismatch")
	}

	return nil
}

func configureScheduler(s *scheduler) (addr, port string, err error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", "", err
	}

	addr = listener.Addr().String()
	if err := listener.Close(); err != nil {
		return "", "", err
	}

	data, err := yaml.Marshal(schedulerConfiguration(s.kubeconfig))
	if err != nil {
		return "", "", err
	}

	f, err := os.CreateTemp(s.directory, ".scheduler-*.yaml")
	if err != nil {
		return "", "", err
	}

	s.configPath = f.Name()
	if err := writeAndCloseTempConfig(f, data); err != nil {
		return "", "", err
	}

	port = addr[len("127.0.0.1:"):]

	return addr, port, nil
}

func writeAndCloseTempConfig(f *os.File, data []byte) error {
	err := f.Chmod(0o600)
	if err == nil {
		_, err = f.Write(data)
	}

	if e := f.Close(); err == nil {
		err = e
	}

	return err
}

func (s *scheduler) prepareSchedulerFiles() (*x509.CertPool, error) {
	certPath, keyPath, roots, err := loopbackCertificate(s.directory)
	s.certPath, s.keyPath = certPath, keyPath

	if err != nil {
		return nil, err
	}

	logFile, err := os.OpenFile(
		filepath.Join(s.directory, "scheduler-stderr.log"),
		os.O_CREATE|os.O_EXCL|os.O_WRONLY,
		0o600,
	)
	if err != nil {
		return nil, err
	}

	s.log = logFile

	return roots, nil
}

func (s *scheduler) launchScheduler(addr, port string, roots *x509.CertPool) error {
	cmd := exec.Command(
		s.binary,
		"--config="+s.configPath,
		"--bind-address=127.0.0.1",
		"--secure-port="+port,
		"--tls-cert-file="+s.certPath,
		"--tls-private-key-file="+s.keyPath,
		"--authorization-always-allow-paths=/configz,/healthz,/readyz,/livez",
	) // #nosec G204 -- The caller selects the scheduler binary; generated arguments are not shell interpreted.
	cmd.Stdout = io.Discard

	cmd.Stderr = &cappedWriter{target: s.log, remaining: 1 << 20}
	if err := cmd.Start(); err != nil {
		return err
	}

	s.mu.Lock()
	s.cmd = cmd
	s.done = make(chan struct{})
	s.mu.Unlock()

	go func() {
		e := cmd.Wait()

		s.mu.Lock()
		s.waitErr = e
		s.mu.Unlock()
		close(s.done)
	}()

	s.endpoint = "https://" + addr
	s.client = &http.Client{
		Timeout:       time.Second,
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("scheduler redirect refused") },
	}

	return nil
}

func (s *scheduler) waitReady(ctx context.Context) error {
	for {
		if e := s.Verify(ctx); e == nil {
			return nil
		}

		select {
		case <-s.done:
			return errors.New("scheduler exited before ready")
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

type schedulerConfigResponse struct {
	Component struct {
		Profiles []schedulerProfileConfig `json:"profiles"`
	} `json:"componentconfig"`
}

type schedulerProfileConfig struct {
	Name    string `json:"schedulerName"`
	Plugins struct {
		Score struct {
			Enabled []schedulerPluginConfig `json:"enabled"`
		} `json:"score"`
	} `json:"plugins"`
	PluginConfig []schedulerPluginScoring `json:"pluginConfig"`
}

type schedulerPluginConfig struct {
	Name   string `json:"name"`
	Weight int    `json:"weight"`
}

type schedulerPluginScoring struct {
	Name string `json:"name"`
	Args struct {
		Scoring struct {
			Type      string                    `json:"type"`
			Resources []schedulerResourceConfig `json:"resources"`
		} `json:"scoringStrategy"`
	} `json:"args"`
}

type schedulerResourceConfig struct {
	Name   string `json:"name"`
	Weight int    `json:"weight"`
}

func (s *scheduler) Verify(ctx context.Context) error {
	if s.client == nil {
		return errors.New("scheduler not started")
	}

	select {
	case <-s.done:
		return errors.New("scheduler stopped")
	default:
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.endpoint+"/configz", http.NoBody)
	if err != nil {
		return err
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("configz HTTP %d", resp.StatusCode)
	}

	var body schedulerConfigResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return err
	}

	return verifySchedulerProfiles(body.Component.Profiles)
}

func verifySchedulerProfiles(profiles []schedulerProfileConfig) error {
	got := map[string]string{}
	for _, profile := range profiles {
		if err := verifySchedulerProfile(profile, got); err != nil {
			return err
		}
	}

	if len(got) != 2 || got[LeastScheduler] != "LeastAllocated" || got[MostScheduler] != "MostAllocated" {
		return fmt.Errorf("effective scheduler profile mismatch")
	}

	return nil
}

func verifySchedulerProfile(profile schedulerProfileConfig, got map[string]string) error {
	if len(profile.Plugins.Score.Enabled) != 1 ||
		profile.Plugins.Score.Enabled[0].Name != policyNodeResourcesFit ||
		profile.Plugins.Score.Enabled[0].Weight != 1 {
		return errors.New("scheduler score plugin weight differs")
	}

	for _, config := range profile.PluginConfig {
		if config.Name != policyNodeResourcesFit {
			continue
		}

		if _, exists := got[profile.Name]; exists {
			return errors.New("duplicate scheduler config")
		}

		if err := verifySchedulerScoringResources(config.Args.Scoring.Resources); err != nil {
			return err
		}

		got[profile.Name] = config.Args.Scoring.Type
	}

	return nil
}

func verifySchedulerScoringResources(resources []schedulerResourceConfig) error {
	weights := map[string]int{}
	for _, resource := range resources {
		if _, duplicate := weights[resource.Name]; duplicate {
			return errors.New("duplicate scheduler resource")
		}

		weights[resource.Name] = resource.Weight
	}

	if len(weights) != 2 || weights["cpu"] != 1 || weights["memory"] != 1 {
		return errors.New("scheduler scoring weights differ")
	}

	return nil
}

func (s *scheduler) Close() error {
	err := stopSchedulerAndRemoveConfig(s)
	for _, path := range []string{s.certPath, s.keyPath} {
		if path != "" {
			if e := os.Remove(path); e != nil && !errors.Is(e, os.ErrNotExist) {
				err = errors.Join(err, e)
			}
		}
	}

	if s.log != nil {
		if e := s.log.Close(); e != nil {
			err = errors.Join(err, e)
		}

		s.log = nil
	}

	if s.client != nil {
		s.client.CloseIdleConnections()
	}

	return err
}

func stopSchedulerAndRemoveConfig(s *scheduler) error {
	s.mu.Lock()
	cmd, done := s.cmd, s.done
	s.cmd = nil
	s.mu.Unlock()

	var err error

	if cmd != nil {
		if e := cmd.Process.Kill(); e != nil && !errors.Is(e, os.ErrProcessDone) {
			err = e
		}

		select {
		case <-done:
		case <-time.After(5 * time.Second):
			err = errors.Join(err, errors.New("scheduler did not exit"))
		}
	}

	if s.configPath != "" {
		if e := os.Remove(s.configPath); e != nil && !errors.Is(e, os.ErrNotExist) {
			err = errors.Join(err, e)
		}
	}

	return err
}
