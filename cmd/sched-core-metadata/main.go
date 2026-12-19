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

	return decodePort(d)
}

func decodePort(d *json.Decoder) (string, error) {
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
		if e := d.Decode(&ports); e != nil {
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

func metadata(kind string, args []string) (metadataName string, metadataValues map[string]any, resultErr error) {
	expected := map[string]int{modesLabel: 13, "delta": 14, stealLabel: 13}
	if len(args) != expected[kind] || expected[kind] == 0 {
		return "", nil, errors.New("invalid metadata arguments")
	}

	path := args[0]

	var (
		keys []string
		nums map[string]bool
	)

	switch kind {
	case modesLabel:
		keys = []string{
			runIDField,
			"worker",
			nodeLabel,
			"ip",
			"kernel",
			"profile",
			repetitionsLabel,
			durationSecondsField,
			warmupSecondsField,
			fieldCooldownS,
			scenariosLabel,
			modesLabel,
		}
		nums = map[string]bool{
			repetitionsLabel:     true,
			durationSecondsField: false,
			warmupSecondsField:   false,
			fieldCooldownS:       false,
		}
	case "delta":
		keys = []string{
			runIDField,
			"arm",
			"block",
			nodeLabel,
			"ip",
			"kernel",
			"profile",
			repetitionsLabel,
			durationSecondsField,
			warmupSecondsField,
			fieldCooldownS,
			scenariosLabel,
			"parent_weight",
		}
		nums = map[string]bool{
			repetitionsLabel:     true,
			"parent_weight":      true,
			durationSecondsField: false,
			warmupSecondsField:   false,
			fieldCooldownS:       false,
		}
	case stealLabel:
		keys = []string{
			runIDField,
			"blocks",
			repetitionsLabel,
			durationSecondsField,
			warmupSecondsField,
			nodeLabel,
			"cpus",
			"hogs",
			intervalMSField,
			fieldHighThreshold,
			lowThresholdField,
			"data_root",
		}
		nums = map[string]bool{
			"blocks":             true,
			repetitionsLabel:     true,
			durationSecondsField: false,
			warmupSecondsField:   false,
			"hogs":               true,
			intervalMSField:      true,
			fieldHighThreshold:   true,
			lowThresholdField:    true,
		}
	}

	return collectMetadata(kind, args, path, keys, nums)
}

func collectMetadata(
	kind string,
	args []string,
	path string,
	keys []string,
	nums map[string]bool,
) (metadataPath string, metadataValues map[string]any, resultErr error) {
	if len(keys) != len(args)-1 {
		return "", nil, errors.New("invalid metadata argument count")
	}

	m := map[string]any{}

	values := args[1:]
	for len(keys) > 0 && len(values) > 0 {
		k, v := keys[0], values[0]
		keys, values = keys[1:], values[1:]

		if integer, ok := nums[k]; ok {
			n, e := number(v, integer)
			if e != nil {
				return "", nil, fmt.Errorf("%s: %w", k, e)
			}

			m[k] = n
		} else if k == scenariosLabel || k == modesLabel {
			m[k] = strings.Split(v, ",")
		} else {
			m[k] = v
		}
	}

	if kind == stealLabel {
		m["profile"] = stealLabel
		m[scenariosLabel] = stealLabel
		m["contrast"] = "custom-gov vs custom-nogov"
		m["governor"] = map[string]any{
			intervalMSField:    m[intervalMSField],
			fieldHighThreshold: m[fieldHighThreshold],
			lowThresholdField:  m[lowThresholdField],
		}
		delete(m, intervalMSField)
		delete(m, fieldHighThreshold)
		delete(m, lowThresholdField)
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
		// #nosec G703 -- The caller selects the exact state JSON file to read.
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
	// #nosec G703 -- The caller selects the exact output metadata file.
	return os.WriteFile(path, append(raw, 10), 0o600)
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
