// linux-sched-runtime-gate checks offline runtime observations; it does not
// authenticate their provenance or qualify a scheduler for live execution.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

var checks = []string{"build", "verifier", "attach", "progress", "detach"}
var bootRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type identity struct {
	Scheduler     string `json:"scheduler"`
	BinarySHA256  string `json:"binary_sha256"`
	KernelRelease string `json:"kernel_release"`
	BTFSHA256     string `json:"btf_sha256"`
	BootID        string `json:"boot_id"`
}
type observation struct {
	Status         string `json:"status"`
	EvidenceSHA256 string `json:"evidence_sha256"`
}
type record struct {
	Format   string                 `json:"format"`
	Identity identity               `json:"identity"`
	Checks   map[string]observation `json:"checks"`
}
type result struct {
	Checks               map[string]string `json:"checks"`
	ObservationsComplete bool              `json:"observations_complete"`
	Eligible             bool              `json:"eligible"`
	Scope                string            `json:"scope"`
}

func digest(s string) bool {
	if len(s) != 64 || strings.ToLower(s) != s {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}
func validIdentity(i identity) bool {
	switch i.Scheduler {
	case "scx_mavd", "scx_mlfq", "scx_nitosis":
	default:
		return false
	}
	return digest(i.BinarySHA256) && digest(i.BTFSHA256) && bootRE.MatchString(i.BootID) && i.KernelRelease != "" && !strings.ContainsAny(i.KernelRelease, " \t\r\n/")
}

func rejectDuplicateKeys(data []byte) error {
	d := json.NewDecoder(bytes.NewReader(data))
	var value func() error
	value = func() error {
		tok, err := d.Token()
		if err != nil {
			return err
		}
		delim, ok := tok.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			seen := map[string]bool{}
			for d.More() {
				key, err := d.Token()
				if err != nil {
					return err
				}
				s, ok := key.(string)
				if !ok || seen[s] {
					return fmt.Errorf("duplicate or invalid JSON key")
				}
				seen[s] = true
				if err = value(); err != nil {
					return err
				}
			}
			_, err = d.Token()
			return err
		case '[':
			for d.More() {
				if err = value(); err != nil {
					return err
				}
			}
			_, err = d.Token()
			return err
		default:
			return fmt.Errorf("unexpected JSON delimiter")
		}
	}
	return value()
}
func evaluate(data []byte, want identity) (result, error) {
	r := result{Checks: map[string]string{}, Scope: "offline-unverified", Eligible: false}
	for _, name := range checks {
		r.Checks[name] = statusUnverified
	}
	if !validIdentity(want) {
		return r, fmt.Errorf("invalid expected identity")
	}
	if len(data) == 0 {
		return r, nil
	}
	if err := rejectDuplicateKeys(data); err != nil {
		return r, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var rec record
	if err := dec.Decode(&rec); err != nil {
		return r, err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return r, fmt.Errorf("trailing record data")
	}
	if rec.Format != "k8labs.scheduler-runtime-observation/v1" || rec.Identity != want {
		return r, fmt.Errorf("observation identity mismatch")
	}
	for key, entry := range rec.Checks {
		if _, ok := r.Checks[key]; !ok {
			return r, fmt.Errorf("unknown check %s", key)
		}
		if (entry.Status != passLabel && entry.Status != "fail") || !digest(entry.EvidenceSHA256) {
			return r, fmt.Errorf("invalid check %s", key)
		}
		r.Checks[key] = entry.Status
	}
	r.ObservationsComplete = true
	for _, name := range checks {
		if r.Checks[name] != passLabel {
			r.ObservationsComplete = false
		}
	}
	return r, nil
}

func verifyFiles(data []byte, dir string, r *result) error {
	if len(data) == 0 {
		return nil
	}
	var rec record
	if err := json.Unmarshal(data, &rec); err != nil {
		return err
	}
	for name, obs := range rec.Checks {
		if dir == "" {
			r.Checks[name] = statusUnverified
			continue
		}
		data, err := evidencefile.Read(filepath.Join(dir, name), 4<<20)
		if os.IsNotExist(err) {
			r.Checks[name] = statusUnverified
			continue
		}
		if err != nil {
			return err
		}
		digest := sha256.Sum256(data)
		if len(data) == 0 || fmt.Sprintf("%x", digest) != obs.EvidenceSHA256 {
			return fmt.Errorf("evidence mismatch for %s", name)
		}
	}
	r.ObservationsComplete = true
	for _, name := range checks {
		if r.Checks[name] != passLabel {
			r.ObservationsComplete = false
		}
	}
	return nil
}
func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("linux-sched-runtime-gate", flag.ContinueOnError)
	path := f.String("observations", "", "versioned observations JSON")
	evidenceDir := f.String("evidence-dir", "", "directory containing one file per check")
	var want identity
	f.StringVar(&want.Scheduler, "scheduler", "", "expected scheduler name")
	f.StringVar(&want.BinarySHA256, "binary-sha256", "", "expected scheduler binary SHA-256")
	f.StringVar(&want.KernelRelease, "kernel-release", "", "expected kernel release")
	f.StringVar(&want.BTFSHA256, "btf-sha256", "", "expected kernel BTF SHA-256")
	f.StringVar(&want.BootID, "boot-id", "", "expected boot ID")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected arguments")
	}
	var data []byte
	if *path != "" {
		var err error
		data, err = evidencefile.Read(*path, 1<<20)
		if err != nil {
			return err
		}
	}
	result, err := evaluate(data, want)
	if err != nil {
		return err
	}
	if err = verifyFiles(data, *evidenceDir, &result); err != nil {
		return err
	}
	if err = json.NewEncoder(out).Encode(result); err != nil {
		return err
	}
	if !result.ObservationsComplete {
		return fmt.Errorf("runtime observations incomplete or failed")
	}
	return nil
}
func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
