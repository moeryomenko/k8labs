// linux-sched-prune reports or removes old bulk trace files under a data root.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type candidate struct {
	path string
	info fs.FileInfo
}
type plan struct {
	files           []candidate
	removable, kept int64
	scenarios       []string
}

func dirs(root *os.Root, path string) (entries []fs.DirEntry, result error) {
	f, err := root.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { result = errors.Join(result, f.Close()) }()

	return f.ReadDir(-1)
}

func blocks(root *os.Root, path string) ([]string, error) {
	entries, err := dirs(root, path)
	if err != nil {
		return nil, err
	}

	out := []string{}

	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), "block-") {
			out = append(out, filepath.Join(path, e.Name()))
		}
	}

	sort.Slice(out, func(i, j int) bool {
		a, b := filepath.Base(out[i]), filepath.Base(out[j])

		x, e := strconv.ParseInt(strings.TrimPrefix(a, "block-"), 10, 64)
		if e != nil {
			x = 1_000_000_000
		}

		y, e := strconv.ParseInt(strings.TrimPrefix(b, "block-"), 10, 64)
		if e != nil {
			y = 1_000_000_000
		}

		if x == y {
			return a < b
		}

		return x < y
	})

	return out, nil
}

func planPrune(root *os.Root, keep int) (plan, error) {
	var p plan
	if keep < 0 {
		return p, fmt.Errorf("keep-blocks must be nonnegative")
	}

	if err := discoverScenarios(root, &p); err != nil {
		return p, err
	}

	for _, scenario := range p.scenarios {
		if err := scanPruneScenario(root, &p, scenario, keep); err != nil {
			return p, err
		}
	}

	return p, nil
}

func sortEntryNames(entries []fs.DirEntry) {
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
}

func discoverScenarios(root *os.Root, p *plan) error {
	top, err := dirs(root, ".")
	if err != nil {
		return err
	}

	sortEntryNames(top)

	for _, e := range top {
		if !e.IsDir() || e.Name() == analysisLabel {
			continue
		}

		next, err := appendScenariosIn(root, e.Name(), p.scenarios)
		p.scenarios = next

		if err != nil {
			return err
		}
	}

	return nil
}

func appendScenariosIn(root *os.Root, path string, scenarios []string) ([]string, error) {
	b, err := blocks(root, path)
	if err != nil {
		return scenarios, err
	}

	if len(b) > 0 {
		return append(scenarios, path), nil
	}

	children, err := dirs(root, path)
	if err != nil {
		return scenarios, err
	}

	sortEntryNames(children)

	for _, c := range children {
		if !c.IsDir() || c.Name() == analysisLabel {
			continue
		}

		child := filepath.Join(path, c.Name())

		b, err := blocks(root, child)
		if err != nil {
			return scenarios, err
		}

		if len(b) > 0 {
			scenarios = append(scenarios, child)
		}
	}

	return scenarios, nil
}

func scanPruneScenario(root *os.Root, p *plan, scenario string, keep int) error {
	all, err := blocks(root, scenario)
	if err != nil {
		return err
	}

	cut := max(0, len(all)-keep)
	for i, block := range all {
		if err := scanPruneBlock(root, p, block, i < cut); err != nil {
			return err
		}
	}

	return nil
}

func scanPruneBlock(root *os.Root, p *plan, block string, remove bool) error {
	return fs.WalkDir(root.FS(), block, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() {
			if path != block && d.Name() == analysisLabel {
				return fs.SkipDir
			}

			return nil
		}

		if !d.Type().IsRegular() {
			return nil
		}

		return accountPruneFile(root, p, path, d.Name(), remove)
	})
}

func accountPruneFile(root *os.Root, p *plan, path, name string, remove bool) error {
	info, err := root.Lstat(path)
	if err != nil {
		return err
	}

	if !info.Mode().IsRegular() {
		return fmt.Errorf("file changed during scan")
	}

	if remove && isBulkFile(name) {
		p.files = append(p.files, candidate{path, info})
		p.removable += info.Size()
	} else {
		p.kept += info.Size()
	}

	return nil
}

func isBulkFile(name string) bool {
	return strings.HasPrefix(name, "perf.data") || name == "sched-trace.csv.gz" ||
		strings.HasPrefix(name, "sched-trace.txt")
}

// removeCandidate pins the parent directory and refuses files whose identity
// changed after planning. Callers must avoid concurrent writers to this tree.
func removeCandidate(root *os.Root, c candidate) (result error) {
	parent, err := root.OpenRoot(filepath.Dir(c.path))
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, parent.Close()) }()

	info, err := parent.Lstat(filepath.Base(c.path))
	if err != nil {
		return err
	}

	if !info.Mode().IsRegular() || !os.SameFile(info, c.info) || info.Size() != c.info.Size() ||
		!info.ModTime().Equal(c.info.ModTime()) {
		return fmt.Errorf("planned file changed: %s", c.path)
	}

	return parent.Remove(filepath.Base(c.path))
}

func human(n int64) string {
	v := float64(n)
	for _, unit := range []string{"B", "KiB", "MiB", "GiB", "TiB"} {
		if v < 1024 || unit == "TiB" {
			return fmt.Sprintf("%.1f %s", v, unit)
		}

		v /= 1024
	}

	return ""
}

func run(args []string, out io.Writer) (result error) {
	f := flag.NewFlagSet("linux-sched-prune", flag.ContinueOnError)
	path := f.String("data-root", "", "")
	keep := f.Int("keep-blocks", 5, "")

	apply := f.Bool("apply", false, "")
	if err := f.Parse(args); err != nil {
		return err
	}

	if *path == "" || f.NArg() != 0 {
		return fmt.Errorf("data-root required")
	}

	info, err := os.Lstat(*path)
	if err != nil {
		return err
	}

	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("data root must be a real directory")
	}

	root, err := os.OpenRoot(*path)
	if err != nil {
		return err
	}

	defer func() { result = errors.Join(result, root.Close()) }()

	opened, err := root.Stat(".")
	if err != nil {
		return err
	}

	if !os.SameFile(info, opened) {
		return fmt.Errorf("data root changed while opening")
	}

	return reportAndPrune(out, *path, *keep, *apply, root)
}

func reportAndPrune(out io.Writer, path string, keep int, apply bool, root *os.Root) error {
	p, err := planPrune(root, keep)
	if err != nil {
		return err
	}

	if _, err = fmt.Fprintf(out, "data root: %s\n  scenarios walked %d\n  total            %s\n  retained in blocks %s\n  prunable (bulk)  %s in %d file(s)\n", path, len(p.scenarios), human(p.kept+p.removable), human(p.kept), human(p.removable), len(p.files)); err != nil {
		return err
	}

	if !apply {
		_, err = fmt.Fprintln(out, "report only; pass --apply to remove the prunable files")
		return err
	}

	removed := 0

	for _, c := range p.files {
		if err := removeCandidate(root, c); err != nil {
			return err
		}

		removed++
	}

	_, err = fmt.Fprintf(out, "removed %d file(s), freeing about %s\n", removed, human(p.removable))

	return err
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
