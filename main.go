package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/schollz/progressbar/v3"
	"github.com/spf13/pflag"
)

type logger struct {
	mu        sync.Mutex
	out       io.Writer
	errOut    io.Writer
	verbose   bool
	activeBar *progressbar.ProgressBar
}

var stdLog = &logger{
	out:    os.Stderr,
	errOut: os.Stderr,
}

func (l *logger) SetVerbose(v bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.verbose = v
}

func (l *logger) SetActiveBar(bar *progressbar.ProgressBar) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.activeBar = bar
}

func (l *logger) logf(w io.Writer, level, format string, args ...any) {
	ts := time.Now().Format("2006-01-02 15:04:05")
	tag := fmt.Sprintf("[%s]", level)
	msg := fmt.Sprintf(format, args...)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.activeBar != nil {
		_ = l.activeBar.Clear()
	}
	fmt.Fprintf(w, "%s %-7s %s\n", ts, tag, msg)
}

func (l *logger) Info(format string, args ...any) {
	l.mu.Lock()
	verbose := l.verbose
	l.mu.Unlock()
	if !verbose {
		return
	}
	l.logf(l.out, "INFO", format, args...)
}

func (l *logger) Warn(format string, args ...any)  { l.logf(l.errOut, "WARN", format, args...) }
func (l *logger) Error(format string, args ...any) { l.logf(l.errOut, "ERROR", format, args...) }

func isStderrTTY() bool {
	fi, err := os.Stderr.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

func newSpinnerBar(description string) *progressbar.ProgressBar {
	return progressbar.NewOptions(-1,
		progressbar.OptionSetWriter(os.Stderr),
		progressbar.OptionSetDescription(description),
		progressbar.OptionSpinnerType(14),
		progressbar.OptionThrottle(65*time.Millisecond),
		progressbar.OptionClearOnFinish(),
	)
}

func newDownloadBar(total int, clearOnFinish bool) *progressbar.ProgressBar {
	opts := []progressbar.Option{
		progressbar.OptionSetWriter(os.Stderr),
		progressbar.OptionSetDescription("Downloading XML"),
		progressbar.OptionShowCount(),
		progressbar.OptionSetPredictTime(true),
		progressbar.OptionThrottle(65 * time.Millisecond),
		progressbar.OptionSetWidth(30),
	}
	if clearOnFinish {
		opts = append(opts, progressbar.OptionClearOnFinish())
	} else {
		opts = append(opts, progressbar.OptionOnCompletion(func() {
			fmt.Fprintln(os.Stderr)
		}))
	}
	return progressbar.NewOptions(total, opts...)
}

func formatBytes(n int) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

type config struct {
	section    string
	accountKey string
	edgercPath string
	network    string
	version    VersionSpec
	outputDir  string
	outputFile string
	workers    int
	verbose    bool
	patterns   []string
}

func expandHome(p string) string {
	if p == "" || !strings.HasPrefix(p, "~/") {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return p
	}
	return filepath.Join(home, p[2:])
}

func parseCLI(args []string) (config, bool, error) {
	var cfg config
	var rawNetwork string
	var rawVersion string
	var showHelp bool

	fs := pflag.NewFlagSet("property-md", pflag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.SortFlags = false

	fs.StringVarP(&cfg.section, "section", "s", "default", "Section name in .edgerc")
	fs.StringVarP(&cfg.accountKey, "key", "k", "", "Account Switch Key (optional; e.g. A-BC-1234567:1-2ABC)")
	fs.StringVarP(&cfg.edgercPath, "edgerc", "e", "~/.edgerc", "Path to .edgerc file")
	fs.StringVarP(&rawNetwork, "network", "n", "production", "Target network: production or staging (used with -v active)")
	fs.StringVarP(&rawVersion, "version", "v", "active", "Target version: active, latest, or version number (e.g. 10)")
	fs.StringVarP(&cfg.outputFile, "output", "o", "", "Output file path for a single property (mutually exclusive with -d)")
	fs.StringVarP(&cfg.outputDir, "output-dir", "d", ".", "Output directory for XML files")
	fs.IntVarP(&cfg.workers, "workers", "w", 4, "Number of concurrent download workers")
	fs.BoolVar(&cfg.verbose, "verbose", false, "Enable verbose logging to stderr")
	fs.BoolVarP(&showHelp, "help", "h", false, "Show this help message and exit")

	fs.Usage = func() {
		out := os.Stderr
		if showHelp {
			out = os.Stdout
		}
		fmt.Fprintf(out, "Usage: %s [OPTIONS] [PROPERTY...]\n\n", filepath.Base(os.Args[0]))
		fmt.Fprintln(out, "Download Akamai property XML metadata via EdgeGrid PAPI.")
		fmt.Fprintln(out, "If no property names are specified, all properties are targeted.")
		fmt.Fprintln(out, "\nExamples:")
		fmt.Fprintln(out, "  property-md -s default app.example.com")
		fmt.Fprintln(out, "  property-md -s default -o /path/to/custom.xml app.example.com")
		fmt.Fprintln(out, "  property-md -s default -d /path/to/dir -v latest \"*.example.com\"")
		fmt.Fprintln(out, "\nOptions:")
		fs.SetOutput(out)
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		return cfg, false, err
	}
	if showHelp {
		fs.Usage()
		return cfg, true, nil
	}

	if fs.Changed("output") && fs.Changed("output-dir") {
		return cfg, false, fmt.Errorf("cannot specify both --output (-o) and --output-dir (-d)")
	}
	if fs.Changed("output") && cfg.outputFile == "" {
		return cfg, false, fmt.Errorf("--output (-o) must not be empty")
	}

	network, err := ParseNetwork(rawNetwork)
	if err != nil {
		return cfg, false, err
	}
	cfg.network = network

	verSpec, err := ParseVersionSpec(rawVersion)
	if err != nil {
		return cfg, false, err
	}
	cfg.version = verSpec

	if cfg.workers < 1 {
		return cfg, false, fmt.Errorf("invalid workers %d: must be >= 1", cfg.workers)
	}

	cfg.edgercPath = expandHome(cfg.edgercPath)
	cfg.patterns = fs.Args()
	if err := ValidatePatterns(cfg.patterns); err != nil {
		return cfg, false, err
	}

	return cfg, false, nil
}

type downloadResult struct {
	target  PropertyTarget
	outFile string
	size    int
	err     error
}

func run(ctx context.Context, cfg config) error {
	startTime := time.Now()
	stdLog.SetVerbose(cfg.verbose)
	showProgress := !cfg.verbose && isStderrTTY()

	client, err := NewPapiClient(cfg.edgercPath, cfg.section, cfg.accountKey)
	if err != nil {
		return err
	}

	accountKeyDisplay := cfg.accountKey
	if accountKeyDisplay == "" {
		accountKeyDisplay = "(not set)"
	}
	filterDisplay := "* (all properties)"
	if len(cfg.patterns) > 0 {
		filterDisplay = strings.Join(cfg.patterns, ", ")
	}
	outputDisplay := cfg.outputDir
	if cfg.outputFile == "-" {
		outputDisplay = "stdout"
	} else if cfg.outputFile != "" {
		outputDisplay = cfg.outputFile
	}

	stdLog.Info("Starting property-md")
	stdLog.Info("  Access Token : %s", client.AccessToken())
	stdLog.Info("  Account Key  : %s", accountKeyDisplay)
	stdLog.Info("  Network      : %s", cfg.network)
	stdLog.Info("  Version      : %s", cfg.version.String())
	stdLog.Info("  Property     : %s", filterDisplay)
	stdLog.Info("  Output       : %s", outputDisplay)
	stdLog.Info("  Workers      : %d", cfg.workers)

	var scanBar *progressbar.ProgressBar
	if showProgress {
		scanBar = newSpinnerBar("Fetching groups and contracts...")
		stdLog.SetActiveBar(scanBar)
	}
	finishScanBar := func() {
		if scanBar != nil {
			_ = scanBar.Finish()
			stdLog.SetActiveBar(nil)
			scanBar = nil
		}
	}
	defer finishScanBar()

	// 1. Fetch all groups and associated contract IDs
	stdLog.Info("Fetching groups and contracts...")
	pairs, err := client.FetchGroupContractPairs(ctx)
	if err != nil {
		return fmt.Errorf("failed to retrieve group list: %w", err)
	}
	if len(pairs) == 0 {
		finishScanBar()
		stdLog.Info("No valid groups or contracts found for the target account.")
		return nil
	}
	stdLog.Info("Found %d group/contract pairs:", len(pairs))
	for _, pair := range pairs {
		if pair.GroupName != "" {
			stdLog.Info("  group=%s (%s), contract=%s", pair.GroupID, pair.GroupName, pair.ContractID)
		} else {
			stdLog.Info("  group=%s, contract=%s", pair.GroupID, pair.ContractID)
		}
	}

	// 2. Scan properties, apply glob filters, and resolve target versions
	stdLog.Info("Scanning properties...")
	targetsByID := make(map[string]PropertyTarget)
	matchedPatterns := make(map[string]bool, len(cfg.patterns))
	scannedCount := 0

	for i, pair := range pairs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if scanBar != nil {
			scanBar.Describe(fmt.Sprintf("Scanning properties (%d/%d groups)...", i+1, len(pairs)))
			_ = scanBar.Add(1)
		}

		items, err := client.FetchProperties(ctx, pair.GroupID, pair.ContractID)
		if err != nil {
			stdLog.Warn("Failed to fetch properties for group=%s, contract=%s: %v",
				pair.GroupID, pair.ContractID, err)
			continue
		}

		for _, item := range items {
			scannedCount++
			hits, ok := MatchPatterns(item.PropertyName, cfg.patterns)
			if !ok {
				continue
			}
			for _, p := range hits {
				matchedPatterns[p] = true
			}

			ver, hasVer := ResolveVersion(item, cfg.version, cfg.network)
			if !hasVer {
				continue
			}

			if _, exists := targetsByID[item.PropertyID]; !exists {
				targetsByID[item.PropertyID] = PropertyTarget{
					PropertyID:   item.PropertyID,
					PropertyName: item.PropertyName,
					Version:      ver,
					ContractID:   item.ContractID,
					GroupID:      item.GroupID,
				}
			}
		}
	}

	finishScanBar()

	for _, p := range cfg.patterns {
		if !matchedPatterns[p] {
			stdLog.Warn("Pattern %q did not match any property", p)
		}
	}

	if len(targetsByID) == 0 {
		stdLog.Info("No matching properties found (scanned=%d, network=%s, version=%s)",
			scannedCount, cfg.network, cfg.version.String())
		return nil
	}

	targets := make([]PropertyTarget, 0, len(targetsByID))
	for _, t := range targetsByID {
		targets = append(targets, t)
	}
	sort.Slice(targets, func(i, j int) bool {
		return targets[i].PropertyID < targets[j].PropertyID
	})

	total := len(targets)
	stdLog.Info("Matched %d properties (out of %d scanned)", total, scannedCount)

	// 3. Download XML metadata
	if cfg.outputFile != "" {
		if total > 1 {
			names := make([]string, 0, total)
			for _, t := range targets {
				names = append(names, t.PropertyName)
			}
			return fmt.Errorf("output %q requires exactly 1 matched property, but %d matched (%s); use -d <dir> for multiple properties",
				cfg.outputFile, total, strings.Join(names, ", "))
		}

		target := targets[0]
		stdLog.Info("Downloading XML metadata...")
		var dlBar *progressbar.ProgressBar
		if showProgress {
			dlBar = newDownloadBar(1, cfg.outputFile == "-")
			dlBar.Describe(fmt.Sprintf("Downloading %s (v%d)", target.PropertyName, target.Version))
			stdLog.SetActiveBar(dlBar)
		}

		xmlBody, err := client.FetchPropertyXML(ctx, target)
		if err != nil {
			if dlBar != nil {
				_ = dlBar.Clear()
				stdLog.SetActiveBar(nil)
			}
			return fmt.Errorf("failed to download %s (%s, v%d): %w",
				target.PropertyName, target.PropertyID, target.Version, err)
		}

		if cfg.outputFile == "-" {
			if dlBar != nil {
				_ = dlBar.Add(1)
				_ = dlBar.Finish()
				stdLog.SetActiveBar(nil)
			}
			if _, err := os.Stdout.Write(xmlBody); err != nil {
				return fmt.Errorf("failed to write XML to stdout: %w", err)
			}
			stdLog.Info("  1/1 OK   %s (%s, v%d) -> stdout (%s)",
				target.PropertyName, target.PropertyID, target.Version, formatBytes(len(xmlBody)))
		} else {
			outPath := expandHome(cfg.outputFile)
			if parent := filepath.Dir(outPath); parent != "" && parent != "." {
				if err := os.MkdirAll(parent, 0o755); err != nil {
					return fmt.Errorf("failed to create parent directory for %q: %w", outPath, err)
				}
			}
			if err := os.WriteFile(outPath, xmlBody, 0o644); err != nil {
				return fmt.Errorf("failed to write XML to %q: %w", outPath, err)
			}
			if dlBar != nil {
				_ = dlBar.Add(1)
				_ = dlBar.Finish()
				stdLog.SetActiveBar(nil)
			}
			stdLog.Info("  1/1 OK   %s (%s, v%d) -> %s (%s)",
				target.PropertyName, target.PropertyID, target.Version, outPath, formatBytes(len(xmlBody)))
		}

		elapsed := time.Since(startTime).Round(100 * time.Millisecond)
		stdLog.Info("Completed in %s: 1 succeeded, 0 failed (output: %s)", elapsed, outputDisplay)
		return nil
	}

	outDir := expandHome(cfg.outputDir)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("failed to create output directory %q: %w", outDir, err)
	}

	stdLog.Info("Downloading XML metadata (workers=%d)...", cfg.workers)
	var dlBar *progressbar.ProgressBar
	if showProgress {
		dlBar = newDownloadBar(total, false)
		stdLog.SetActiveBar(dlBar)
	}

	jobs := make(chan PropertyTarget, total)
	results := make(chan downloadResult, total)

	var wg sync.WaitGroup
	workerCount := cfg.workers
	if workerCount > total {
		workerCount = total
	}

	for range workerCount {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for target := range jobs {
				outFile := filepath.Join(outDir, SafeFilename(target.PropertyName, target.Version))
				xmlBody, err := client.FetchPropertyXML(ctx, target)
				if err != nil {
					results <- downloadResult{target: target, err: err}
					continue
				}
				if err := os.WriteFile(outFile, xmlBody, 0o644); err != nil {
					results <- downloadResult{target: target, err: err}
					continue
				}
				results <- downloadResult{target: target, outFile: outFile, size: len(xmlBody)}
			}
		}()
	}

	for _, t := range targets {
		jobs <- t
	}
	close(jobs)

	go func() {
		wg.Wait()
		close(results)
	}()

	success := 0
	failed := 0
	idx := 0
	for res := range results {
		idx++
		if res.err != nil {
			stdLog.Warn("  %d/%d FAIL %s (%s, v%d): %v",
				idx, total, res.target.PropertyName, res.target.PropertyID, res.target.Version, res.err)
			failed++
		} else {
			stdLog.Info("  %d/%d OK   %s (%s, v%d) -> %s (%s)",
				idx, total, res.target.PropertyName, res.target.PropertyID, res.target.Version, res.outFile, formatBytes(res.size))
			success++
		}
		if dlBar != nil {
			_ = dlBar.Add(1)
		}
	}

	if dlBar != nil {
		_ = dlBar.Finish()
		stdLog.SetActiveBar(nil)
	}

	elapsed := time.Since(startTime).Round(100 * time.Millisecond)
	stdLog.Info("Completed in %s: %d succeeded, %d failed (output: %s)", elapsed, success, failed, cfg.outputDir)
	return nil
}

func main() {
	cfg, showedHelp, err := parseCLI(os.Args[1:])
	if err != nil {
		stdLog.Error("%v", err)
		os.Exit(1)
	}
	if showedHelp {
		os.Exit(0)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, cfg); err != nil {
		stdLog.Error("%v", err)
		os.Exit(1)
	}
}
