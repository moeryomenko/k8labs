// Command cpu-limits-phase8-render renders an offline workload cell.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/phase8/render"
)

func readFile(path string) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}

	f := os.NewFile(uintptr(fd), path)
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}

	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil, errors.New("input must be a regular file within 1 MiB")
	}

	data, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err != nil {
		return nil, err
	}

	if len(data) > 1<<20 {
		return nil, errors.New("input exceeds size limit")
	}

	return data, nil
}

func valuesFrom(r io.Reader) (map[string]string, error) {
	data, err := io.ReadAll(io.LimitReader(r, (1<<20)+1))
	if err != nil {
		return nil, err
	}

	if len(data) > 1<<20 {
		return nil, errors.New("values exceed size limit")
	}

	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.UseNumber()

	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return nil, errors.New("values must be a JSON object")
	}

	return decodeTemplateValues(decoder)
}

func decodeTemplateValues(decoder *json.Decoder) (map[string]string, error) {
	values := map[string]string{}

	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return nil, err
		}

		key, ok := keyToken.(string)
		if !ok {
			return nil, errors.New("invalid key")
		}

		if _, exists := values[key]; exists {
			return nil, fmt.Errorf("duplicate key %q", key)
		}

		var value any
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}

		switch v := value.(type) {
		case string:
			values[key] = v
		case json.Number:
			values[key] = v.String()
		default:
			return nil, fmt.Errorf("invalid value for %s", key)
		}
	}

	if _, err := decoder.Token(); err != nil {
		return nil, err
	}

	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing JSON data")
	}

	return values, nil
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	// Diagnostics are best effort; the return status still reports failure.
	flags := flag.NewFlagSet("cpu-limits-phase8-render", flag.ContinueOnError)
	flags.SetOutput(stderr)
	valuesPath := flags.String("values", "", "JSON values file or - for stdin")
	output := flags.String("output", "", "new output file; defaults to stdout")

	templatePath := flags.String(
		"template",
		"research/cpu-limits/phase8/manifests/workload-template.yaml",
		"workload template",
	)
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || *valuesPath == "" {
		_, _ = fmt.Fprintln(stderr, "--values is required")
		return 2
	}

	reader := stdin

	if *valuesPath != "-" {
		raw, err := readFile(*valuesPath)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}

		reader = strings.NewReader(string(raw))
	}

	return renderPreview(stdout, stderr, *output, *templatePath, reader)
}

func renderPreview(stdout, stderr io.Writer, output, templatePath string, reader io.Reader) int {
	values, err := valuesFrom(reader)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "invalid values:", err)
		return 2
	}

	template, err := readFile(templatePath)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}

	data, err := render.Render(template, values)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "cannot render cell:", err)
		return 1
	}

	if output == "" {
		if _, err := stdout.Write(data); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}

		return 0
	}

	f, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}

	_, writeErr := f.Write(data)
	closeErr := f.Close()

	if writeErr != nil {
		_, _ = fmt.Fprintln(stderr, writeErr)
		return 1
	}

	if closeErr != nil {
		_, _ = fmt.Fprintln(stderr, closeErr)
		return 1
	}

	return 0
}
func main() { os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }
