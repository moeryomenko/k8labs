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
	top, err := dirs(root, ".")
	if err != nil {
		return p, err
	}
	sort.Slice(top, func(i, j int) bool { return top[i].Name() < top[j].Name() })
	for _, e := range top {
		if !e.IsDir() || e.Name() == analysisLabel {
			continue
		}
		path := e.Name()
		b, err := blocks(root, path)
		if err != nil {
			return p, err
		}
		if len(b) > 0 {
			p.scenarios = append(p.scenarios, path)
			continue
		}
		children, err := dirs(root, path)
		if err != nil {
			return p, err
		}
		sort.Slice(children, func(i, j int) bool { return children[i].Name() < children[j].Name() })
		for _, c := range children {
			if !c.IsDir() || c.Name() == analysisLabel {
				continue
			}
			child := filepath.Join(path, c.Name())
			b, err := blocks(root, child)
			if err != nil {
				return p, err
			}
			if len(b) > 0 {
				p.scenarios = append(p.scenarios, child)
			}
		}
	}
	for _, scenario := range p.scenarios {
		all, err := blocks(root, scenario)
		if err != nil {
			return p, err
		}
		cut := max(0, len(all)-keep)
		for i, block := range all {
			err = fs.WalkDir(root.FS(), block, func(path string, d fs.DirEntry, err error) error {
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
				info, err := root.Lstat(path)
				if err != nil {
					return err
				}
				if !info.Mode().IsRegular() {
					return fmt.Errorf("file changed during scan")
				}
				name := d.Name()
				bulk := strings.HasPrefix(name, "perf.data") || name == "sched-trace.csv.gz" ||
					strings.HasPrefix(name, "sched-trace.txt")
				if i < cut && bulk {
					p.files = append(p.files, candidate{path, info})
					p.removable += info.Size()
				} else {
					p.kept += info.Size()
				}
				return nil
			})
			if err != nil {
				return p, err
			}
		}
	}
	return p, nil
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
