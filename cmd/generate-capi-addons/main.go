package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/moeryomenko/k8labs/internal/addons"
)

func main() {
	root := flag.String("repo-root", ".", "repository root")
	dir := flag.String("output-dir", "build/capi-addons", "output directory")
	limit := flag.Int("cilium-limit", addons.DefaultLimit, "maximum encoded payload")
	cluster := flag.String("cluster-name", "k8labs", "cluster name")
	check := flag.Bool("check", false, "verify existing output without writes")
	update := flag.Bool("update-tracked-crs", true, "update existing repository CRS definitions")

	flag.Parse()

	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}

	files, err := addons.Generate(*root, *limit, *cluster)
	if err == nil {
		if *check {
			err = addons.Check(*dir, files)
		} else {
			err = addons.Write(*dir, files)
			if err == nil && *update {
				tracked := filepath.Join(*root, "capi", "addons")
				err = publishTrackedAddons(files, tracked)
			}
		}
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, "ERROR:", err)
		os.Exit(1)
	}

	if !*check {
		names := make([]string, 0, len(files))
		for name := range files {
			names = append(names, name)
		}

		sort.Strings(names)

		for _, name := range names {
			fmt.Println(filepath.Join(*dir, name))
		}
	}
}

func publishTrackedAddons(files map[string][]byte, tracked string) error {
	var err error

	updates := map[string][]byte{}

	for _, name := range []string{"rbac-crs.yaml", "coredns-crs.yaml", "cilium-crs.yaml"} {
		info, e := os.Lstat(filepath.Join(tracked, name))
		if e == nil {
			if !info.Mode().IsRegular() {
				err = fmt.Errorf("invalid tracked CRS: %s", name)
				break
			}

			updates[name] = files[name]
		} else if !os.IsNotExist(e) {
			err = e
			break
		}
	}

	if err == nil && len(updates) > 0 {
		err = addons.Write(tracked, updates)
	}

	return err
}
