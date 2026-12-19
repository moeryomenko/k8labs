// Command cpu-limits exposes deterministic offline CPU-limits tools.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/experiment/plan/cpulimits"
	"github.com/moeryomenko/k8labs/internal/experiment/syntheticgen"
)

func validCellIdentity(c cpulimits.Cell, seen map[string]bool) bool {
	return c.ID != "" && !seen[c.ID] && c.Workload != "" && c.Policy != "" && c.Condition != ""
}

func invalidCellResources(c cpulimits.Cell) bool {
	return c.Request != nil && *c.Request < 0 || c.Limit != nil && *c.Limit < 0 ||
		c.Request != nil && c.Limit != nil && *c.Request > *c.Limit
}

func validateCells(cells []cpulimits.Cell) error {
	seen := map[string]bool{}
	for _, c := range cells {
		if !validCellIdentity(c, seen) {
			return errors.New("invalid cell identity")
		}

		seen[c.ID] = true
		if invalidCellResources(c) {
			return errors.New("invalid CPU resources")
		}
	}

	if len(cells) != 36 {
		return errors.New("expected 36 cells")
	}

	return nil
}

func design(args []string, out io.Writer) error {
	f := flag.NewFlagSet(designLabel, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	plan := f.Bool("plan", false, "")
	validate := f.Bool("validate", false, "")
	blocks := f.Int("blocks", 1, "")
	seed := f.Int64("seed", 20261024, "")

	jsonMode := f.Bool("json", false, "")
	if err := f.Parse(args); err != nil {
		return err
	}

	if f.NArg() != 0 || *plan == *validate {
		return errors.New("choose exactly one of --plan or --validate")
	}

	cells := cpulimits.Cells()
	if err := validateCells(cells); err != nil {
		return err
	}

	return writeDesign(out, *validate, *blocks, *seed, *jsonMode, cells)
}

func writeDesign(out io.Writer, validate bool, blocks int, seed int64, jsonMode bool, cells []cpulimits.Cell) error {
	if validate {
		if jsonMode {
			return json.NewEncoder(out).Encode(map[string]any{"valid": true, "errors": []string{}, "cell_count": len(cells)})
		}

		_, err := fmt.Fprintln(out, "VALID: 36 cells")

		return err
	}

	schedule, err := syntheticgen.LegacyCPUSchedule(blocks, seed)
	if err != nil {
		return err
	}

	if jsonMode {
		b := make([]any, 0, len(schedule))
		for i, c := range schedule {
			b = append(b, map[string]any{"block": i + 1, "cells": c})
		}

		return json.NewEncoder(out).Encode(map[string]any{"seed": seed, "blocks": b})
	}

	value := func(v *int) string {
		if v == nil {
			return "none"
		}

		return strconv.Itoa(*v)
	}

	for i, block := range schedule {
		for _, c := range block {
			if _, err = fmt.Fprintf(out, "block-%02d %s request=%sm limit=%sm\n", i+1, c.ID, value(c.Request), value(c.Limit)); err != nil {
				return err
			}
		}
	}

	return nil
}

type syntheticContrast struct {
	Workload string   `json:"workload"`
	Family   string   `json:"family"`
	Decision string   `json:"decision"`
	Estimate *float64 `json:"estimate"`
}

type syntheticSummary struct {
	Synthetic bool                `json:"synthetic"`
	Cells     []json.RawMessage   `json:"cells"`
	Contrasts []syntheticContrast `json:"contrasts"`
}

type contrastLayout struct {
	positions map[string]int
	workloads []string
	families  []string
}

func invalidContrastRatio(estimate *float64) bool {
	if estimate == nil {
		return false
	}

	return math.IsNaN(*estimate) || math.IsInf(*estimate, 0) || *estimate <= 0
}

func layoutContrasts(value syntheticSummary) (contrastLayout, error) {
	workloads, families := map[string]bool{}, map[string]bool{}
	positions := map[string]int{}

	for i, c := range value.Contrasts {
		if c.Workload == "" || c.Family == "" {
			return contrastLayout{}, errors.New("missing contrast identity")
		}

		key := c.Workload + "\x00" + c.Family
		if _, ok := positions[key]; ok {
			return contrastLayout{}, errors.New("duplicate contrast")
		}

		if invalidContrastRatio(c.Estimate) {
			return contrastLayout{}, errors.New("invalid contrast ratio")
		}

		positions[key] = i
		workloads[c.Workload] = true
		families[c.Family] = true
	}

	ws, fs := make([]string, 0, len(workloads)), make([]string, 0, len(families))
	for w := range workloads {
		ws = append(ws, w)
	}

	for f := range families {
		fs = append(fs, f)
	}

	sort.Strings(ws)
	sort.Strings(fs)

	if len(ws)*len(fs) != len(value.Contrasts) {
		return contrastLayout{}, errors.New("incomplete contrast matrix")
	}

	return contrastLayout{positions: positions, workloads: ws, families: fs}, nil
}

func contrastStyle(estimate *float64) (fill, label string) {
	fill, label = "#dddddd", "unavailable"
	if estimate == nil {
		return fill, label
	}

	ratio := *estimate

	intensity := int(math.Round(math.Min(math.Abs(ratio-1)/0.5, 1) * 145))
	if ratio < 1 {
		fill = fmt.Sprintf("#f5%02x%02x", 245-intensity, 245-intensity)
	} else {
		fill = fmt.Sprintf("#%02x%02xf5", 245-intensity, 245-intensity)
	}

	label = fmt.Sprintf("%.3f", ratio)

	return fill, label
}

func writeContrastCell(b *strings.Builder, workload, family string, c syntheticContrast, x, y, cellW, cellH int) {
	fill, label := contrastStyle(c.Estimate)
	title := html.EscapeString(workload + " / " + family + " / " + c.Decision + " / ratio " + label)
	fmt.Fprintf(
		b,
		`<g><title>%s</title><rect class="contrast-cell" x="%d" y="%d" width="%d" height="%d" fill="%s" stroke="#888"/><text x="%d" y="%d" text-anchor="middle" font-size="13">%s</text></g>`,
		title,
		x,
		y,
		cellW,
		cellH,
		fill,
		x+cellW/2,
		y+32,
		html.EscapeString(label),
	)
}

func renderContrastSVG(value syntheticSummary, layout contrastLayout) ([]byte, error) {
	const left, top, cellW, cellH = 240, 90, 175, 55

	width := left + len(layout.families)*cellW + 20
	height := top + len(layout.workloads)*cellH + 65

	var b strings.Builder
	fmt.Fprintf(
		&b,
		`<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 0 %d %d">`,
		width,
		height,
		width,
		height,
	)
	b.WriteString(
		`<rect width="100%" height="100%" fill="white"/><text x="20" y="25">SYNTHETIC DATA ONLY: CPU-limits contrast ratios</text>`,
	)

	for col, family := range layout.families {
		fmt.Fprintf(
			&b,
			`<text x="%d" y="65" text-anchor="middle" font-size="11">%s</text>`,
			left+col*cellW+cellW/2,
			html.EscapeString(family),
		)
	}

	for row, workload := range layout.workloads {
		y := top + row*cellH
		fmt.Fprintf(
			&b,
			`<text x="%d" y="%d" text-anchor="end" font-size="12">%s</text>`,
			left-10,
			y+32,
			html.EscapeString(workload),
		)

		for col, family := range layout.families {
			index, ok := layout.positions[workload+"\x00"+family]
			if !ok {
				return nil, errors.New("missing contrast")
			}

			writeContrastCell(&b, workload, family, value.Contrasts[index], left+col*cellW, y, cellW, cellH)
		}
	}

	fmt.Fprintf(
		&b,
		`<text x="20" y="%d" font-size="12">Ratios: red below 1; white near 1; blue above 1. Grey means unavailable.</text>`,
		height-20,
	)
	b.WriteString(`</svg>`)

	return []byte(b.String()), nil
}

func previewSVG(raw []byte) ([]byte, syntheticSummary, error) {
	var value syntheticSummary
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, value, err
	}

	if !value.Synthetic || len(value.Cells) != 108 || len(value.Contrasts) == 0 {
		return nil, value, errors.New("invalid synthetic summary")
	}

	layout, err := layoutContrasts(value)
	if err != nil {
		return nil, value, err
	}

	svg, err := renderContrastSVG(value, layout)
	if err != nil {
		return nil, value, err
	}

	return svg, value, nil
}

type narrativeScenario struct {
	Underpowered bool `json:"underpowered"`
}

type narrativeSizing struct {
	Synthetic bool                `json:"synthetic"`
	Scenarios []narrativeScenario `json:"scenarios"`
}

func parseNarrativeSizing(sizing []byte) (narrativeSizing, error) {
	var pilot narrativeSizing
	if err := json.Unmarshal(sizing, &pilot); err != nil {
		return narrativeSizing{}, err
	}

	if !pilot.Synthetic || len(pilot.Scenarios) == 0 {
		return narrativeSizing{}, errors.New("invalid synthetic sizing")
	}

	return pilot, nil
}

func summarizeContrasts(contrasts []syntheticContrast) (decisions, ratio string) {
	counts := map[string]int{}
	minValue, maxValue := math.Inf(1), math.Inf(-1)

	for _, c := range contrasts {
		counts[c.Decision]++
		if c.Estimate != nil {
			minValue = math.Min(minValue, *c.Estimate)
			maxValue = math.Max(maxValue, *c.Estimate)
		}
	}

	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}

	sort.Strings(keys)

	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s: %d", k, counts[k]))
	}

	ratio = "unavailable"
	if !math.IsInf(minValue, 0) {
		ratio = fmt.Sprintf("%.3f to %.3f", minValue, maxValue)
	}

	return strings.Join(parts, ", "), ratio
}

func countUnderpowered(scenarios []narrativeScenario) int {
	underpowered := 0

	for _, s := range scenarios {
		if s.Underpowered {
			underpowered++
		}
	}

	return underpowered
}

func summaryNarrative(summary syntheticSummary, sizing []byte) (string, error) {
	pilot, err := parseNarrativeSizing(sizing)
	if err != nil {
		return "", err
	}

	decisions, ratio := summarizeContrasts(summary.Contrasts)
	underpowered := countUnderpowered(pilot.Scenarios)

	return fmt.Sprintf(
		"SYNTHETIC DATA ONLY: this offline integration check is not a real measurement.\n\nThe generated confirmatory sample contains %d synthetic cells and %d contrasts. Decisions: %s. Observed contrast ratios range from %s. The synthetic pilot sizing marks %d of %d scenarios underpowered.\n\nSee summary.json for individual results and figures/performance-heatmap.svg for the contrast matrix. These results do not authorize a live or confirmatory run.\n",
		len(summary.Cells),
		len(summary.Contrasts),
		decisions,
		ratio,
		underpowered,
		len(pilot.Scenarios),
	), nil
}

func dryRun(ctx context.Context, outDir string) error {
	if outDir == "" {
		return errors.New("--output-dir is required")
	}

	dest, err := filepath.Abs(outDir)
	if err != nil {
		return err
	}

	if _, err = os.Lstat(dest); err == nil {
		return errors.New("output already exists")
	} else if !os.IsNotExist(err) {
		return err
	}

	artifacts, err := syntheticgen.CPUArtifacts()
	if err != nil {
		return err
	}

	figure, summary, err := previewSVG(artifacts["analysis/summary.json"])
	if err != nil {
		return err
	}

	narrative, err := summaryNarrative(summary, artifacts["sample-size.json"])
	if err != nil {
		return err
	}

	artifacts["analysis/summary.md"] = []byte("# CPU-limits synthetic dry-run summary\n\n" + narrative)
	artifacts["analysis/report.md"] = []byte("# CPU-limits synthetic dry-run report\n\n" + narrative)
	artifacts["analysis/figures/performance-heatmap.svg"] = figure

	return publishDryRunArtifacts(ctx, dest, artifacts)
}

func publishDryRunArtifacts(ctx context.Context, dest string, artifacts map[string][]byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	stage, err := os.MkdirTemp(filepath.Dir(dest), ".cpu-limits-dry-run-")
	if err != nil {
		return err
	}

	defer func() { _ = os.RemoveAll(stage) }()

	for name, data := range artifacts {
		if err := ctx.Err(); err != nil {
			return err
		}

		p := filepath.Join(stage, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}

		if err := os.WriteFile(p, data, 0o600); err != nil {
			return err
		}
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if err = unix.Renameat2(unix.AT_FDCWD, stage, unix.AT_FDCWD, dest, unix.RENAME_NOREPLACE); err != nil {
		return fmt.Errorf("publish fresh output: %w", err)
	}

	return nil
}

func dryRunCommand(ctx context.Context, args []string, out io.Writer) error {
	f := flag.NewFlagSet("dry-run", flag.ContinueOnError)
	f.SetOutput(io.Discard)

	dir := f.String("output-dir", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}

	if f.NArg() != 0 {
		return errors.New("unexpected arguments")
	}

	if err := dryRun(ctx, *dir); err != nil {
		return err
	}

	_, err := fmt.Fprintln(out, "wrote synthetic data, summary, and figures: 108 confirmatory cells")

	return err
}

func dispatchCPUOperation(ctx context.Context, args []string, out io.Writer) error {
	if args[0] == "dry-run" {
		return dryRunCommand(ctx, args[1:], out)
	}

	handlers := map[string]func([]string, io.Writer) error{
		designLabel:      design,
		freezeLabel:      freezeCommand,
		"render":         renderCommand,
		"gate":           gateCommand,
		scheduleLabel:    scheduleCommand,
		"plots":          plotsCommand,
		"pilot-sizing":   pilotSizing,
		"pilot-analysis": pilotAnalysis,
		"pilot-report":   pilotReport,
		"report":         reportCommand,
		"analyze":        analyzeCommand,
		"cgroup-mapping": mappingCommand,
	}

	handler, ok := handlers[args[0]]
	if !ok {
		return errors.New("unknown CPU-limits operation")
	}

	return handler(args[1:], out)
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("choose design or dry-run")
	}

	return dispatchCPUOperation(ctx, args, out)
}

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "cpu-limits:", err)
		os.Exit(1)
	}
}
