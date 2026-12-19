package compat

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/spf13/cobra"

	"github.com/moeryomenko/k8labs/internal/config"
)

type imageFile struct {
	Path      string `json:"path"`
	Present   bool   `json:"present"`
	SizeBytes *int64 `json:"size_bytes"`
}

func imageInputs(cmd *cobra.Command) (configuration config.Config, workingDir string, resultErr error) {
	cwd, err := os.Getwd()
	if err != nil {
		return config.Config{}, "", err
	}

	explicit, _ := cmd.Flags().GetString("config")

	c, _, err := config.Discover(explicit, cwd)
	if err != nil {
		return c, "", err
	}

	if _, err := selectedCluster(cmd, c); err != nil {
		return c, "", err
	}

	return c, cwd, nil
}

func inspectImage(path string) (imageFile, error) {
	result := imageFile{Path: path}

	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return result, nil
	}

	if err != nil {
		return result, err
	}

	if !info.Mode().IsRegular() {
		return result, fmt.Errorf("image path is not a regular file: %s", path)
	}

	size := info.Size()
	result.Present = true
	result.SizeBytes = &size

	return result, nil
}

func imageJSON(cmd *cobra.Command) bool {
	output, _ := cmd.Flags().GetString("output")
	global, _ := cmd.Flags().GetBool(jsonFormat)

	return global || output == jsonFormat
}

func imageList(cmd *cobra.Command, args []string) error {
	started := time.Now()
	defer timing(cmd, "image list", started)

	c, cwd, err := imageInputs(cmd)
	if err != nil {
		return err
	}

	base, err := resolveLegacyPath(c.Global.BaseImage, cwd)
	if err != nil {
		return err
	}

	dir := filepath.Dir(base)

	entries, err := os.ReadDir(dir)
	if err != nil {
		return imageReadError(dir, err)
	}

	return listImageEntries(cmd, dir, entries)
}

func imageReadError(dir string, err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("failed to read %s\n  caused by: No such file or directory (os error 2)", dir)
	}

	if errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("failed to read %s\n  caused by: Permission denied (os error 13)", dir)
	}

	return fmt.Errorf("failed to read %s\n  caused by: %w", dir, err)
}

func listImageEntries(cmd *cobra.Command, dir string, entries []os.DirEntry) error {
	var err error

	names := []string{}

	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".qcow2" {
			names = append(names, e.Name())
		}
	}

	sort.Strings(names)

	images := make([]imageFile, 0, len(names))
	for _, name := range names {
		v, e := inspectImage(filepath.Join(dir, name))
		if e != nil {
			return e
		}

		if !v.Present {
			return fmt.Errorf("image disappeared during inspection: %s", v.Path)
		}

		images = append(images, v)
	}

	if imageJSON(cmd) {
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")

		return enc.Encode(struct {
			Directory string      `json:"directory"`
			Images    []imageFile `json:"images"`
		}{dir, images})
	}

	if len(images) == 0 {
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "no images under %s\n", dir)
		return err
	}

	for _, v := range images {
		if _, err = fmt.Fprintf(cmd.OutOrStdout(), "%s (%d bytes)\n", v.Path, *v.SizeBytes); err != nil {
			return err
		}
	}

	return nil
}

func imageStatus(cmd *cobra.Command, args []string) error {
	started := time.Now()
	defer timing(cmd, "image status", started)

	c, cwd, err := imageInputs(cmd)
	if err != nil {
		return err
	}

	basePath, err := resolveLegacyPath(c.Global.BaseImage, cwd)
	if err != nil {
		return err
	}

	firmwarePath, err := resolveLegacyPath(c.Global.Firmware, cwd)
	if err != nil {
		return err
	}

	base, err := inspectImage(basePath)
	if err != nil {
		return err
	}

	firmware, err := inspectImage(firmwarePath)
	if err != nil {
		return err
	}

	if imageJSON(cmd) {
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")

		return enc.Encode(struct {
			BaseImage imageFile `json:"base_image"`
			Firmware  imageFile `json:"firmware"`
			BakeImage string    `json:"bake_image"`
		}{base, firmware, c.Global.Build.BakeImage})
	}

	present := func(v imageFile) string {
		if v.Present {
			return "present"
		}

		return "missing"
	}
	_, err = fmt.Fprintf(
		cmd.OutOrStdout(),
		"base image: %s (%s)\nfirmware:   %s (%s)\nbake image: %s\n",
		base.Path,
		present(base),
		firmware.Path,
		present(firmware),
		c.Global.Build.BakeImage,
	)

	return err
}
