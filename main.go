package main

import (
	"context"
	"errors"
	"fmt"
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

type config struct {
	section     string
	accountKey  string
	edgercPath  string
	groupFilter string
	network     string
	version     VersionSpec
	outputDir   string
	outputFile  string
	jsonOutput  bool
	workers     int
	verbose     bool
	patterns    []string
}

func (c config) formatExt() string {
	if c.jsonOutput {
		return "json"
	}
	return "xml"
}

func (c config) formatLabel() string {
	if c.jsonOutput {
		return "JSON"
	}
	return "XML"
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
	fs.StringVarP(&cfg.groupFilter, "group", "g", "", "Filter groups by exact group ID or group name (e.g. grp_12345)")
	fs.StringVarP(&rawNetwork, "network", "n", "production", "Target network: production or staging (used with -v active)")
	fs.StringVarP(&rawVersion, "version", "v", "active", "Target version: active, latest, or version number (e.g. 10)")
	fs.StringVarP(&cfg.outputFile, "output", "o", "", "Output file path for a single property (mutually exclusive with -d)")
	fs.StringVarP(&cfg.outputDir, "output-dir", "d", ".", "Output directory for downloaded files")
	fs.BoolVarP(&cfg.jsonOutput, "json", "j", false, "Download Property Manager Rule Tree as JSON instead of XML metadata")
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

// runPool fans out work across up to workers goroutines and returns a channel of results.
func runPool[T, R any](ctx context.Context, workers int, items []T, fn func(context.Context, T) R) <-chan R {
	jobs := make(chan T, len(items))
	results := make(chan R, len(items))

	workerCount := min(workers, len(items))
	var wg sync.WaitGroup
	for range workerCount {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for item := range jobs {
				results <- fn(ctx, item)
			}
		}()
	}

	for _, item := range items {
		jobs <- item
	}
	close(jobs)

	go func() {
		wg.Wait()
		close(results)
	}()

	return results
}

type downloadResult struct {
	target  PropertyTarget
	outFile string
	size    int
	err     error
}

type searchJobResult struct {
	name  string
	items []PropertyItem
	err   error
}

type groupScanResult struct {
	pair  GroupContractPair
	items []PropertyItem
	err   error
}

func addTarget(targetsByID map[string]PropertyTarget, item PropertyItem, ver int) {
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

func discoverByExactSearch(
	ctx context.Context,
	client *PapiClient,
	cfg config,
	showProgress bool,
	targetsByID map[string]PropertyTarget,
) error {
	stdLog.Info("Searching %d property name(s) via find-by-value...", len(cfg.patterns))

	var bar *progressbar.ProgressBar
	if showProgress {
		bar = newSpinnerBar("Searching properties...")
		stdLog.SetActiveBar(bar)
	}
	defer func() {
		if bar != nil {
			_ = bar.Finish()
			stdLog.SetActiveBar(nil)
		}
	}()

	searchCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	results := runPool(searchCtx, cfg.workers, cfg.patterns, func(c context.Context, name string) searchJobResult {
		items, err := client.SearchPropertyByName(c, name)
		return searchJobResult{name: name, items: items, err: err}
	})

	var rateLimitErr error
	done := 0
	for res := range results {
		done++
		if bar != nil {
			bar.Describe(fmt.Sprintf("Searching properties (%d/%d)...", done, len(cfg.patterns)))
			_ = bar.Add(1)
		}
		if res.err != nil {
			if errors.Is(res.err, ErrRateLimited) {
				if rateLimitErr == nil {
					rateLimitErr = res.err
					cancel()
				}
				continue
			}
			if errors.Is(res.err, context.Canceled) && rateLimitErr != nil {
				continue
			}
			stdLog.Warn("Failed to search property %q: %v", res.name, res.err)
			continue
		}
		if len(res.items) == 0 {
			stdLog.Warn("Property %q was not found", res.name)
			continue
		}

		for _, item := range res.items {
			ver, hasVer := ResolveVersion(item, cfg.version, cfg.network)
			if !hasVer {
				stdLog.Warn("Property %q has no %s version on %s", item.PropertyName, cfg.version.String(), cfg.network)
				continue
			}
			addTarget(targetsByID, item, ver)
		}
	}

	if rateLimitErr != nil {
		return rateLimitErr
	}
	return ctx.Err()
}

func discoverByGroupScan(
	ctx context.Context,
	client *PapiClient,
	cfg config,
	showProgress bool,
	targetsByID map[string]PropertyTarget,
) (int, error) {
	var scanBar *progressbar.ProgressBar
	if showProgress {
		scanBar = newSpinnerBar("Fetching groups and contracts...")
		stdLog.SetActiveBar(scanBar)
	}
	defer func() {
		if scanBar != nil {
			_ = scanBar.Finish()
			stdLog.SetActiveBar(nil)
		}
	}()

	stdLog.Info("Fetching groups and contracts...")
	allPairs, err := client.FetchGroupContractPairs(ctx)
	if err != nil {
		return 0, fmt.Errorf("failed to retrieve group list: %w", err)
	}
	if len(allPairs) == 0 {
		stdLog.Info("No valid groups or contracts found for the target account.")
		return 0, nil
	}

	pairs := allPairs
	if cfg.groupFilter != "" {
		filtered := make([]GroupContractPair, 0)
		for _, pair := range allPairs {
			if MatchesGroup(pair, cfg.groupFilter) {
				filtered = append(filtered, pair)
			}
		}
		pairs = filtered
		if len(pairs) == 0 {
			stdLog.Warn("Group filter %q did not match any group (out of %d)", cfg.groupFilter, len(allPairs))
			return 0, nil
		}
		stdLog.Info("Matched %d group/contract pairs (out of %d):", len(pairs), len(allPairs))
	} else {
		stdLog.Info("Found %d group/contract pairs:", len(pairs))
	}

	for _, pair := range pairs {
		if pair.GroupName != "" {
			stdLog.Info("  group=%s (%s), contract=%s", pair.GroupID, pair.GroupName, pair.ContractID)
		} else {
			stdLog.Info("  group=%s, contract=%s", pair.GroupID, pair.ContractID)
		}
	}

	stdLog.Info("Scanning properties across %d group(s) (workers=%d)...", len(pairs), cfg.workers)

	scanCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	results := runPool(scanCtx, cfg.workers, pairs, func(c context.Context, pair GroupContractPair) groupScanResult {
		items, err := client.FetchProperties(c, pair.GroupID, pair.ContractID)
		return groupScanResult{pair: pair, items: items, err: err}
	})

	matchedPatterns := make(map[string]bool, len(cfg.patterns))
	scannedCount := 0
	doneGroups := 0
	var rateLimitErr error

	for res := range results {
		doneGroups++
		if scanBar != nil {
			scanBar.Describe(fmt.Sprintf("Scanning properties (%d/%d groups)...", doneGroups, len(pairs)))
			_ = scanBar.Add(1)
		}
		if res.err != nil {
			if errors.Is(res.err, ErrRateLimited) {
				if rateLimitErr == nil {
					rateLimitErr = res.err
					cancel()
				}
				continue
			}
			if errors.Is(res.err, context.Canceled) && rateLimitErr != nil {
				continue
			}
			stdLog.Warn("Failed to fetch properties for group=%s, contract=%s: %v",
				res.pair.GroupID, res.pair.ContractID, res.err)
			continue
		}

		for _, item := range res.items {
			scannedCount++
			hits, ok := MatchPatterns(item.PropertyName, cfg.patterns)
			if !ok {
				continue
			}
			for _, p := range hits {
				matchedPatterns[p] = true
			}
			if ver, hasVer := ResolveVersion(item, cfg.version, cfg.network); hasVer {
				addTarget(targetsByID, item, ver)
			}
		}
	}

	if rateLimitErr != nil {
		return scannedCount, rateLimitErr
	}
	if err := ctx.Err(); err != nil {
		return scannedCount, err
	}

	for _, p := range cfg.patterns {
		if !matchedPatterns[p] {
			stdLog.Warn("Pattern %q did not match any property", p)
		}
	}

	return scannedCount, nil
}

func fetchPayload(ctx context.Context, client *PapiClient, cfg config, target PropertyTarget) ([]byte, error) {
	if cfg.jsonOutput {
		return client.FetchPropertyRulesJSON(ctx, target)
	}
	return client.FetchPropertyXML(ctx, target)
}

func downloadToStdout(
	ctx context.Context,
	client *PapiClient,
	cfg config,
	targets []PropertyTarget,
	showProgress bool,
	startTime time.Time,
) error {
	total := len(targets)
	stdLog.Info("Downloading %s to stdout (workers=%d)...", cfg.formatLabel(), cfg.workers)
	var dlBar *progressbar.ProgressBar
	if showProgress {
		dlBar = newDownloadBar(total, cfg.formatLabel(), true)
		stdLog.SetActiveBar(dlBar)
	}

	dlCtx, cancelDL := context.WithCancel(ctx)
	defer cancelDL()

	var stdoutMu sync.Mutex
	results := runPool(dlCtx, cfg.workers, targets, func(c context.Context, target PropertyTarget) downloadResult {
		payload, err := fetchPayload(c, client, cfg, target)
		if err != nil {
			return downloadResult{target: target, err: err}
		}

		stdoutMu.Lock()
		_, writeErr := os.Stdout.Write(payload)
		if writeErr == nil && len(payload) > 0 && payload[len(payload)-1] != '\n' {
			_, writeErr = os.Stdout.Write([]byte{'\n'})
		}
		stdoutMu.Unlock()

		if writeErr != nil {
			return downloadResult{target: target, err: fmt.Errorf("failed to write %s to stdout: %w", cfg.formatLabel(), writeErr)}
		}
		return downloadResult{target: target, outFile: "stdout", size: len(payload)}
	})

	success, failed, idx := 0, 0, 0
	var rateLimitErr error
	for res := range results {
		idx++
		if res.err != nil {
			if errors.Is(res.err, ErrRateLimited) {
				if rateLimitErr == nil {
					rateLimitErr = res.err
					cancelDL()
				}
				continue
			}
			if errors.Is(res.err, context.Canceled) && rateLimitErr != nil {
				continue
			}
			stdLog.Warn("  %d/%d FAIL %s (%s, v%d): %v",
				idx, total, res.target.PropertyName, res.target.PropertyID, res.target.Version, res.err)
			failed++
		} else {
			stdLog.Info("  %d/%d OK   %s (%s, v%d) -> stdout (%s)",
				idx, total, res.target.PropertyName, res.target.PropertyID, res.target.Version, formatBytes(res.size))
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

	if rateLimitErr != nil {
		return rateLimitErr
	}

	elapsed := time.Since(startTime).Round(100 * time.Millisecond)
	stdLog.Info("Completed in %s: %d succeeded, %d failed (output: stdout)", elapsed, success, failed)
	return nil
}

func downloadSingleFile(
	ctx context.Context,
	client *PapiClient,
	cfg config,
	targets []PropertyTarget,
	showProgress bool,
	outputDisplay string,
	startTime time.Time,
) error {
	if len(targets) > 1 {
		names := make([]string, 0, len(targets))
		for _, t := range targets {
			names = append(names, t.PropertyName)
		}
		return fmt.Errorf("output %q requires exactly 1 matched property, but %d matched (%s); use -d <dir> or -o - for multiple properties",
			cfg.outputFile, len(targets), strings.Join(names, ", "))
	}

	target := targets[0]
	stdLog.Info("Downloading %s...", cfg.formatLabel())
	var dlBar *progressbar.ProgressBar
	if showProgress {
		dlBar = newDownloadBar(1, cfg.formatLabel(), false)
		dlBar.Describe(fmt.Sprintf("Downloading %s (v%d)", target.PropertyName, target.Version))
		stdLog.SetActiveBar(dlBar)
	}

	payload, err := fetchPayload(ctx, client, cfg, target)
	if err != nil {
		if dlBar != nil {
			_ = dlBar.Clear()
			stdLog.SetActiveBar(nil)
		}
		return fmt.Errorf("failed to download %s (%s, v%d): %w",
			target.PropertyName, target.PropertyID, target.Version, err)
	}

	outPath := expandHome(cfg.outputFile)
	if parent := filepath.Dir(outPath); parent != "" && parent != "." {
		if err := os.MkdirAll(parent, 0o755); err != nil {
			return fmt.Errorf("failed to create parent directory for %q: %w", outPath, err)
		}
	}
	if err := os.WriteFile(outPath, payload, 0o644); err != nil {
		return fmt.Errorf("failed to write %s to %q: %w", cfg.formatLabel(), outPath, err)
	}
	if dlBar != nil {
		_ = dlBar.Add(1)
		_ = dlBar.Finish()
		stdLog.SetActiveBar(nil)
	}
	stdLog.Info("  1/1 OK   %s (%s, v%d) -> %s (%s)",
		target.PropertyName, target.PropertyID, target.Version, outPath, formatBytes(len(payload)))

	elapsed := time.Since(startTime).Round(100 * time.Millisecond)
	stdLog.Info("Completed in %s: 1 succeeded, 0 failed (output: %s)", elapsed, outputDisplay)
	return nil
}

func downloadToDir(
	ctx context.Context,
	client *PapiClient,
	cfg config,
	targets []PropertyTarget,
	showProgress bool,
	startTime time.Time,
) error {
	outDir := expandHome(cfg.outputDir)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("failed to create output directory %q: %w", outDir, err)
	}

	total := len(targets)
	stdLog.Info("Downloading %s (workers=%d)...", cfg.formatLabel(), cfg.workers)
	var dlBar *progressbar.ProgressBar
	if showProgress {
		dlBar = newDownloadBar(total, cfg.formatLabel(), false)
		stdLog.SetActiveBar(dlBar)
	}

	dlCtx, cancelDL := context.WithCancel(ctx)
	defer cancelDL()

	ext := cfg.formatExt()
	results := runPool(dlCtx, cfg.workers, targets, func(c context.Context, target PropertyTarget) downloadResult {
		outFile := filepath.Join(outDir, SafeFilename(target.PropertyName, target.Version, ext))
		payload, err := fetchPayload(c, client, cfg, target)
		if err != nil {
			return downloadResult{target: target, err: err}
		}
		if err := os.WriteFile(outFile, payload, 0o644); err != nil {
			return downloadResult{target: target, err: err}
		}
		return downloadResult{target: target, outFile: outFile, size: len(payload)}
	})

	success, failed, idx := 0, 0, 0
	var rateLimitErr error
	for res := range results {
		idx++
		if res.err != nil {
			if errors.Is(res.err, ErrRateLimited) {
				if rateLimitErr == nil {
					rateLimitErr = res.err
					cancelDL()
				}
				continue
			}
			if errors.Is(res.err, context.Canceled) && rateLimitErr != nil {
				continue
			}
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

	if rateLimitErr != nil {
		return rateLimitErr
	}

	elapsed := time.Since(startTime).Round(100 * time.Millisecond)
	stdLog.Info("Completed in %s: %d succeeded, %d failed (output: %s)", elapsed, success, failed, cfg.outputDir)
	return nil
}

func run(ctx context.Context, cfg config) error {
	startTime := time.Now()
	stdLog.SetVerbose(cfg.verbose)
	showProgress := !cfg.verbose && cfg.outputFile != "-" && isStderrTTY()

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
	if cfg.groupFilter != "" {
		stdLog.Info("  Group Filter : %s", cfg.groupFilter)
	}
	stdLog.Info("  Network      : %s", cfg.network)
	stdLog.Info("  Version      : %s", cfg.version.String())
	stdLog.Info("  Format       : %s", cfg.formatExt())
	stdLog.Info("  Property     : %s", filterDisplay)
	stdLog.Info("  Output       : %s", outputDisplay)
	stdLog.Info("  Workers      : %d", cfg.workers)

	targetsByID := make(map[string]PropertyTarget)
	scannedCount := 0

	if AllExactPatterns(cfg.patterns) && cfg.groupFilter == "" {
		if err := discoverByExactSearch(ctx, client, cfg, showProgress, targetsByID); err != nil {
			return err
		}
		scannedCount = len(cfg.patterns)
	} else {
		scannedCount, err = discoverByGroupScan(ctx, client, cfg, showProgress, targetsByID)
		if err != nil {
			return err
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

	stdLog.Info("Matched %d properties (out of %d scanned)", len(targets), scannedCount)

	if cfg.outputFile == "-" {
		return downloadToStdout(ctx, client, cfg, targets, showProgress, startTime)
	}
	if cfg.outputFile != "" {
		return downloadSingleFile(ctx, client, cfg, targets, showProgress, outputDisplay, startTime)
	}
	return downloadToDir(ctx, client, cfg, targets, showProgress, startTime)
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
