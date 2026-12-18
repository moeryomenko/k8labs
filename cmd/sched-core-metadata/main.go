// sched-core-metadata handles JSON metadata for the scheduler studies.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
)

// Ordered entries preserve the historical selection when more than one node is published.
func port(r io.Reader) (string, error) {
	var top struct {
		Publish struct {
			Entries json.RawMessage `json:"entries"`
		} `json:"publish_table"`
	}
	if err := json.NewDecoder(r).Decode(&top); err != nil {
		return "", err
	}
	if len(top.Publish.Entries) == 0 {
		return "", nil
	}
	d := json.NewDecoder(bytes.NewReader(top.Publish.Entries))
	tok, e := d.Token()
	if e != nil {
		return "", e
	}
	if tok != json.Delim('{') {
		return "", errors.New("invalid publish table")
	}
	for d.More() {
		key, e := d.Token()
		if e != nil {
			return "", e
		}
		var ports map[string]any
		if e = d.Decode(&ports); e != nil {
			return "", e
		}
		name, ok := key.(string)
		if !ok {
			return "", errors.New("invalid entry")
		}
		if p, ok := ports["22"]; ok && !strings.Contains(name, "-md-") {
			return fmt.Sprint(p), nil
		}
	}
	return "", nil
}
func number(s string, integer bool) (any, error) {
	if integer {
		return strconv.Atoi(s)
	}
	v, e := strconv.ParseFloat(s, 64)
	if e != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return nil, errors.New("invalid finite number")
	}
	return v, nil
}
func metadata(kind string, args []string) (string, map[string]any, error) {
	expected := map[string]int{"modes": 13, "delta": 14, "steal": 13}
	if len(args) != expected[kind] || expected[kind] == 0 {
		return "", nil, errors.New("invalid metadata arguments")
	}
	path := args[0]
	var keys []string
	var nums map[string]bool
	switch kind {
	case "modes":
		keys = []string{"run_id", "worker", "node", "ip", "kernel", "profile", "reps", "duration_s", "warmup_s", "cooldown_s", "scenarios", "modes"}
		nums = map[string]bool{"reps": true, "duration_s": false, "warmup_s": false, "cooldown_s": false}
	case "delta":
		keys = []string{"run_id", "arm", "block", "node", "ip", "kernel", "profile", "reps", "duration_s", "warmup_s", "cooldown_s", "scenarios", "parent_weight"}
		nums = map[string]bool{"reps": true, "parent_weight": true, "duration_s": false, "warmup_s": false, "cooldown_s": false}
	case "steal":
		keys = []string{"run_id", "blocks", "reps", "duration_s", "warmup_s", "node", "cpus", "hogs", "interval_ms", "high_threshold", "low_threshold", "data_root"}
		nums = map[string]bool{"blocks": true, "reps": true, "duration_s": false, "warmup_s": false, "hogs": true, "interval_ms": true, "high_threshold": true, "low_threshold": true}
	}
	if len(keys) != len(args)-1 {
		return "", nil, errors.New("invalid metadata argument count")
	}
	m := map[string]any{}
	for i, k := range keys {
		v := args[i+1]
		if integer, ok := nums[k]; ok {
			n, e := number(v, integer)
			if e != nil {
				return "", nil, fmt.Errorf("%s: %w", k, e)
			}
			m[k] = n
		} else if k == "scenarios" || k == "modes" {
			m[k] = strings.Split(v, ",")
		} else {
			m[k] = v
		}
	}
	if kind == "steal" {
		m["profile"] = "steal"
		m["scenarios"] = "steal"
		m["contrast"] = "custom-gov vs custom-nogov"
		m["governor"] = map[string]any{"interval_ms": m["interval_ms"], "high_threshold": m["high_threshold"], "low_threshold": m["low_threshold"]}
		delete(m, "interval_ms")
		delete(m, "high_threshold")
		delete(m, "low_threshold")
	}
	return path, m, nil
}
func run(args []string) error {
	if len(args) == 0 {
		return errors.New("missing operation")
	}
	if args[0] == "port" {
		if len(args) != 2 {
			return errors.New("port requires state JSON")
		}
		f, e := os.Open(args[1])
		if e != nil {
			return e
		}
		defer func() { _ = f.Close() }()
		v, e := port(f)
		if e == nil && v != "" {
			fmt.Println(v)
		}
		return e
	}
	path, m, e := metadata(args[0], args[1:])
	if e != nil {
		return e
	}
	raw, e := json.MarshalIndent(m, "", "  ")
	if e != nil {
		return e
	}
	return os.WriteFile(path, append(raw, 10), 0644)
}
func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
