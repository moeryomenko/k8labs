package cli

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/moeryomenko/k8labs/internal/experiment/analysis/modes"
)

func registerModes(experiment *cobra.Command) {
	var matrixPath, metaPath, format string
	var synthetic, smoke bool
	cmd := &cobra.Command{Use: "modes-analyze", Args: args(0), RunE: func(c *cobra.Command, _ []string) error {
		if matrixPath == "" || metaPath == "" || synthetic == smoke {
			return UsageError{fmt.Errorf("--matrix, --meta and exactly one of --synthetic or --isolated-smoke are required")}
		}
		matrix, err := os.ReadFile(matrixPath)
		if err != nil {
			return err
		}
		meta, err := os.ReadFile(metaPath)
		if err != nil {
			return err
		}
		var result modes.Result
		if smoke {
			result, err = modes.AnalyzeSmoke(matrix, meta)
		} else {
			var rows []modes.Row
			var parsed modes.Meta
			rows, parsed, err = modes.Parse(matrix, meta)
			if err == nil {
				result, err = modes.Analyze(rows, parsed)
			}
		}
		if err != nil {
			return err
		}
		if smoke && format != jsonFormat {
			return UsageError{fmt.Errorf("isolated smoke requires JSON provenance output")}
		}
		switch format {
		case jsonFormat:
			return json.NewEncoder(c.OutOrStdout()).Encode(result)
		case csvFormat, "metrics-csv":
			header := []string{
				"scenario",
				"mode",
				"group",
				"kind",
				"parent",
				"weight",
				"threads",
				"cpu_max",
				"share_mean_pct",
				"share_sd_pct",
				"share_n",
				"expected_pct",
				"delta_pp",
				"relative_to_smp",
				"relative_to_smp_sd",
				"per_task_mean_pct",
				"per_task_sd_pct",
				"per_task_expected_pct",
				"iterations_per_s",
				"iterations_per_s_sd",
				"iterations_per_thread_s",
				"iterations_per_thread_s_sd",
			}
			var records []any
			if format == "metrics-csv" {
				header = []string{
					"scenario",
					"mode",
					"group",
					"kind",
					"parent",
					"weight",
					"threads",
					"cpu_max",
					"metric",
					"mean",
					"sd",
					"n",
					"unit",
					"expected",
					"delta",
					"note",
				}
				for i := range result.Metrics {
					records = append(records, &result.Metrics[i])
				}
			} else {
				for i := range result.Shares {
					records = append(records, &result.Shares[i])
				}
			}
			return writeModeCSV(c, header, records)
		default:
			return UsageError{fmt.Errorf("format must be json, csv or metrics-csv")}
		}
	}}
	cmd.Flags().StringVar(&matrixPath, "matrix", "", "saved matrix JSONL")
	cmd.Flags().StringVar(&metaPath, "meta", "", "saved matrix metadata JSON")
	cmd.Flags().StringVar(&format, "format", jsonFormat, "json, csv or metrics-csv")
	cmd.Flags().BoolVar(&synthetic, modeSynthetic, false, "declare synthetic input")
	cmd.Flags().BoolVar(&smoke, "isolated-smoke", false, "analyze self-reported disposable guest smoke")
	experiment.AddCommand(cmd)
}

func writeModeCSV(c *cobra.Command, header []string, records []any) error {
	writer := csv.NewWriter(c.OutOrStdout())
	if err := writer.Write(header); err != nil {
		return err
	}
	for _, record := range records {
		b, e := json.Marshal(record)
		if e != nil {
			return e
		}
		var object map[string]any
		if e := json.Unmarshal(b, &object); e != nil {
			return e
		}
		values := make([]string, len(header))
		for i, key := range header {
			if object[key] != nil {
				values[i] = fmt.Sprint(object[key])
			}
		}
		if e := writer.Write(values); e != nil {
			return e
		}
	}
	writer.Flush()
	return writer.Error()
}
