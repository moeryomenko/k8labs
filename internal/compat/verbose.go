package compat

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/spf13/cobra"
)

const debugLevel = "DEBUG"

func debugTimestamp() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000000Z")
}

func debugLoggingEnabled(cmd *cobra.Command) bool {
	if cmd == nil {
		return false
	}

	quiet, _ := cmd.Flags().GetBool("quiet")
	if quiet {
		return false
	}

	verbose, _ := cmd.Flags().GetCount("verbose")

	return verbose > 0
}

func debugJSON(cmd *cobra.Command, fields any, target string) {
	event := struct {
		Timestamp string `json:"timestamp"`
		Level     string `json:"level"`
		Fields    any    `json:"fields"`
		Target    string `json:"target"`
	}{debugTimestamp(), debugLevel, fields, target}

	b, err := json.Marshal(event)
	if err != nil {
		return
	}

	_, _ = fmt.Fprintln(cmd.ErrOrStderr(), string(b))
}

func debugConfigLoaded(cmd *cobra.Command, path string, clusters int) {
	if !debugLoggingEnabled(cmd) {
		return
	}

	jsonMode, _ := cmd.Flags().GetBool(jsonFormat)
	if jsonMode {
		fields := struct {
			Message  string `json:"message"`
			Config   string `json:"config"`
			Clusters int    `json:"clusters"`
		}{"loaded k8labs configuration", path, clusters}
		debugJSON(cmd, fields, "k8labs_core::config")

		return
	}

	_, _ = fmt.Fprintf(
		cmd.ErrOrStderr(),
		"%s %s loaded k8labs configuration config=%s clusters=%d\n",
		debugTimestamp(),
		debugLevel,
		path,
		clusters,
	)
}

func debugLockLoaded(cmd *cobra.Command, path string, artifacts, ociImages int) {
	if !debugLoggingEnabled(cmd) {
		return
	}

	jsonMode, _ := cmd.Flags().GetBool(jsonFormat)
	if jsonMode {
		fields := struct {
			Message   string `json:"message"`
			Lock      string `json:"lock"`
			Artifacts int    `json:"artifacts"`
			OCIImages int    `json:"oci_images"`
		}{"loaded dependency lock", path, artifacts, ociImages}
		debugJSON(cmd, fields, "k8labs_core::lock")

		return
	}

	_, _ = fmt.Fprintf(
		cmd.ErrOrStderr(),
		"%s %s loaded dependency lock lock=%s artifacts=%d oci_images=%d\n",
		debugTimestamp(),
		debugLevel,
		path,
		artifacts,
		ociImages,
	)
}
