package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/moeryomenko/k8labs/internal/tempfile"

	"golang.org/x/sys/unix"

	analysis "github.com/moeryomenko/k8labs/internal/experiment/analysis/cpulimits"
	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

func mappingCommand(args []string, out io.Writer) error {
	f := flag.NewFlagSet("cgroup-mapping", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	blocks := f.String("blocks", "", "")
	cgroups := f.String("cgroups", "", "")
	phase := f.String("phase", "", "")
	output := f.String("output", "", "")

	synthetic := f.Bool(modeSynthetic, false, "")
	if err := f.Parse(args); err != nil {
		return err
	}

	if f.NArg() != 0 || *blocks == "" || *cgroups == "" || *output == "" {
		return errors.New("cgroup-mapping requires --blocks, --cgroups, --phase and --output")
	}

	b, err := evidencefile.Read(*blocks, 64<<20)
	if err != nil {
		return err
	}

	c, err := evidencefile.Read(*cgroups, 64<<20)
	if err != nil {
		return err
	}

	rows, err := analysis.MapCgroups(bytes.NewReader(b), bytes.NewReader(c), *phase, *synthetic)
	if err != nil {
		return err
	}

	return writeMapping(out, *output, rows)
}

func writeMapping(out io.Writer, output string, rows []analysis.CgroupMapping) error {
	raw, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		return err
	}

	raw = append(raw, '\n')
	if err := publishFresh(output, raw); err != nil {
		return err
	}

	_, err = fmt.Fprintf(out, "wrote %d cgroup mapping rows\n", len(rows))

	return err
}

func publishFresh(output string, raw []byte) (result error) {
	tmp, err := os.CreateTemp(filepath.Dir(output), ".cpu-evidence-*")
	if err != nil {
		return err
	}

	cleanup, err := tempfile.New(tmp.Name(), false)
	if err != nil {
		return errors.Join(err, tmp.Close())
	}

	defer func() { result = errors.Join(result, cleanup.Close()) }()

	if _, err = tmp.Write(raw); err != nil {
		return errors.Join(err, tmp.Close())
	}

	if err = tmp.Sync(); err != nil {
		return errors.Join(err, tmp.Close())
	}

	if err := tmp.Close(); err != nil {
		return err
	}

	if err := unix.Renameat2(unix.AT_FDCWD, tmp.Name(), unix.AT_FDCWD, output, unix.RENAME_NOREPLACE); err != nil {
		return err
	}

	cleanup.Published()

	return nil
}
