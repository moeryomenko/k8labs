// linux-sched-otel-helpers processes session and profiling records.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

func readSessions(path string) ([]map[string]any, error) {
	b, err := evidencefile.Read(path, 16<<20)
	if err != nil {
		return nil, err
	}

	rows := make([]map[string]any, 0, 1)
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()

	if err := d.Decode(&rows); err != nil {
		return nil, err
	}

	var extra any
	if d.Decode(&extra) != io.EOF {
		return nil, fmt.Errorf("trailing JSON")
	}

	if rows == nil {
		return nil, fmt.Errorf("sessions must be an array")
	}

	return rows, nil
}

func text(row map[string]any, key string) (string, error) {
	s, ok := row[key].(string)
	if !ok || s == "" || strings.ContainsAny(s, "\t\r\n") {
		return "", fmt.Errorf("invalid session %s", key)
	}

	return s, nil
}

func integer(v any) (int64, error) {
	if v == nil {
		return 0, nil
	}

	switch x := v.(type) {
	case string:
		if x == "" {
			return 0, nil
		}

		return strconv.ParseInt(x, 10, 64)
	case json.Number:
		return x.Int64()
	default:
		return 0, fmt.Errorf("invalid integer")
	}
}

func input(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, 16<<20+1))
	if err != nil {
		return nil, err
	}

	if len(b) > 16<<20 {
		return nil, fmt.Errorf("input too large")
	}

	return b, nil
}

var jsonStart = regexp.MustCompile(`(?m)^\{`)

func run(args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("subcommand required")
	}

	switch args[0] {
	case "port":
		return runPort(args[1:], out)
	case "ready-pod":
		return runReadyPod(in, out)
	case "profile-total":
		return runProfileTotal(in, out)
	case "count", "list", "over":
		return runSessions(args, out)
	case "append":
		return runAppend(args[1:])
	default:
		return fmt.Errorf("unknown subcommand")
	}
}

func runPort(args []string, out io.Writer) error {
	if len(args) != 0 {
		return fmt.Errorf("unexpected arguments")
	}

	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}

	port := l.Addr().(*net.TCPAddr).Port
	if err := l.Close(); err != nil {
		return err
	}

	_, err = fmt.Fprintln(out, port)

	return err
}

func runReadyPod(in io.Reader, out io.Writer) error {
	b, err := input(in)
	if err != nil {
		return err
	}

	var list corev1.PodList
	if err := json.Unmarshal(b, &list); err != nil {
		return err
	}

	name, ok, err := readyPodName(&list)
	if err != nil {
		return err
	}

	if !ok {
		return nil
	}

	_, err = fmt.Fprintln(out, name)

	return err
}

func readyPodName(list *corev1.PodList) (podName string, found bool, resultErr error) {
	for i := range list.Items {
		p := &list.Items[i]
		if p.DeletionTimestamp != nil {
			continue
		}

		for _, c := range p.Status.Conditions {
			if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
				if p.Name == "" || strings.ContainsAny(p.Name, "\r\n\t") {
					return "", false, fmt.Errorf("invalid pod name")
				}

				return p.Name, true, nil
			}
		}
	}

	return "", false, nil
}

func runProfileTotal(in io.Reader, out io.Writer) error {
	b, err := input(in)
	if err != nil {
		return err
	}

	loc := jsonStart.FindIndex(b)
	if loc == nil {
		return fmt.Errorf("missing profile JSON")
	}

	maxValue, err := profileMaxTotal(b[loc[0]:])
	if err != nil {
		return err
	}

	_, err = fmt.Fprintln(out, maxValue)

	return err
}

func profileMaxTotal(data []byte) (int64, error) {
	var payload struct {
		Series []struct {
			Total json.Number `json:"total"`
		} `json:"series"`
	}

	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()

	if err := d.Decode(&payload); err != nil {
		return 0, err
	}

	maxValue := int64(0)

	for _, s := range payload.Series {
		if s.Total == "" {
			continue
		}

		n, e := s.Total.Int64()
		if e != nil || n < 0 {
			return 0, fmt.Errorf("invalid sample total")
		}

		if n > maxValue {
			maxValue = n
		}
	}

	return maxValue, nil
}

func runSessions(args []string, out io.Writer) error {
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	path := f.String("file", "", "")

	limit := f.Int64("limit", 0, "")
	if err := f.Parse(args[1:]); err != nil {
		return err
	}

	if *path == "" || f.NArg() != 0 {
		return fmt.Errorf("file required")
	}

	rows, err := readSessions(*path)
	if err != nil {
		return err
	}

	switch args[0] {
	case "count":
		_, err = fmt.Fprintln(out, len(rows))
		return err
	case "over":
		return runSessionOver(rows, *limit, out)
	default:
		return writeSessionRows(rows, out)
	}
}

func runSessionOver(rows []map[string]any, limit int64, out io.Writer) error {
	if limit < 0 {
		return fmt.Errorf("invalid limit")
	}

	n := 0

	for _, r := range rows {
		x, e := integer(r["profile_bytes_after"])
		if e != nil || x < 0 {
			return fmt.Errorf("invalid profile bytes")
		}

		if x > limit {
			n++
		}
	}

	_, err := fmt.Fprintln(out, n)

	return err
}

func writeSessionRows(rows []map[string]any, out io.Writer) error {
	for _, r := range rows {
		values := []string{}

		for _, k := range []string{"workload", "scheduler", "run_id", "start_utc", "end_utc"} {
			v, e := text(r, k)
			if e != nil {
				return e
			}

			values = append(values, v)
		}

		values = append(values, values[2])
		if _, err := fmt.Fprintln(out, strings.Join(values, "\t")); err != nil {
			return err
		}
	}

	return nil
}

func runAppend(args []string) error {
	f := flag.NewFlagSet("append", flag.ContinueOnError)
	path := f.String("file", "", "")

	fields := map[string]*string{}
	for _, k := range []string{"workload", "scheduler", "node", "kernel", "image", "run-id", "start-utc", "end-utc", "target-node"} {
		fields[k] = f.String(k, "", "")
	}

	seconds := f.Int64("seconds", 0, "")
	before := f.Int64("bytes-before", 0, "")

	after := f.Int64("bytes-after", 0, "")
	if err := f.Parse(args); err != nil {
		return err
	}

	if *path == "" || f.NArg() != 0 || *seconds <= 0 || *before < 0 || *after < 0 {
		return fmt.Errorf("invalid session")
	}

	row, err := buildAppendRow(fields, *seconds, *before, *after)
	if err != nil {
		return err
	}

	return appendSession(*path, row)
}

func buildAppendRow(fields map[string]*string, seconds, before, after int64) (map[string]any, error) {
	row := map[string]any{
		"service_name":         "linux-sched-profile",
		"seconds":              seconds,
		"profile_bytes_before": before,
		"profile_bytes_after":  after,
	}

	for k, v := range fields {
		if *v == "" || strings.ContainsAny(*v, "\r\n\t") {
			return nil, fmt.Errorf("invalid %s", k)
		}

		row[strings.ReplaceAll(k, "-", "_")] = *v
	}

	start, e := time.Parse(time.RFC3339, *fields["start-utc"])
	if e != nil {
		return nil, e
	}

	end, e := time.Parse(time.RFC3339, *fields["end-utc"])
	if e != nil || end.Before(start) {
		return nil, fmt.Errorf("invalid session window")
	}

	return row, nil
}

func appendSession(path string, row map[string]any) error {
	rows := make([]map[string]any, 0, 1)

	if _, e := os.Lstat(path); e == nil {
		var err error

		rows, err = readSessions(path)
		if err != nil {
			return err
		}
	} else if !os.IsNotExist(e) {
		return e
	}

	rows = append(rows, row)

	raw, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		return err
	}

	raw = append(raw, '\n')

	return evidencefile.Publish(path, raw, "")
}

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
