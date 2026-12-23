package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/schollz/progressbar/v3"
	"github.com/spf13/pflag"
)

type config struct {
	section        string
	accountKey     string
	edgercPath     string
	groupFilter    string
	propertySearch bool
	version        VersionSpec
	outputDir      string
	outputFile     string
	jsonOutput     bool
	listOnly       bool
	workers        int
	timeout        time.Duration
	verbose        bool
	patterns       []string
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

func (c config) versionDisplay() string {
	switch c.version.Mode {
	case VersionProduction:
		return "production"
	case VersionStaging:
		return "staging"
	case VersionLatest:
		return "latest"
	case VersionExplicit:
		return fmt.Sprintf("v%d", c.version.Explicit)
	default:
		return c.version.String()
	}
}

func (c config) formatDisplay() string {
	if c.listOnly {
		if c.jsonOutput {
			return "list (json)"
		}
		return "list"
	}
	return c.formatExt()
}

func (c config) searchModeDisplay() string {
	if c.propertySearch {
		return "property (all, including inactive)"
	}
	return "hostname (active only)"
}

func plural(n int, singular, pluralForm string) string {
	if n == 1 {
		return singular
	}
	return pluralForm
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
	var rawVersion string
	var showHelp bool

	fs := pflag.NewFlagSet("property-md", pflag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.SortFlags = false

	fs.StringVarP(&cfg.section, "section", "s", "default", "Section name in .edgerc")
	fs.StringVarP(&cfg.accountKey, "key", "k", "", "Account Switch Key (optional; e.g. A-BC-1234567:1-2ABC)")
	fs.StringVarP(&cfg.edgercPath, "edgerc", "e", "~/.edgerc", "Path to .edgerc file")
	fs.StringVarP(&cfg.groupFilter, "group", "g", "", "Filter by group ID (grp_...) or exact group name")
	fs.BoolVarP(&cfg.propertySearch, "property", "p", false, "Search by property name instead of active hostname (includes inactive properties)")
	fs.StringVarP(&rawVersion, "version", "V", "production", "Target version: production, staging, latest, or version number (e.g. 10)")
	fs.StringVarP(&cfg.outputFile, "output", "o", "", "Output file path for a single property, or '-' for stdout (mutually exclusive with -d)")
	fs.StringVarP(&cfg.outputDir, "output-dir", "d", ".", "Output directory for downloaded files")
	fs.BoolVarP(&cfg.jsonOutput, "json", "j", false, "Download Property Manager Rule Tree as JSON instead of XML metadata")
	fs.BoolVarP(&cfg.listOnly, "list", "l", false, "List matched property names and versions without downloading")
	fs.IntVarP(&cfg.workers, "workers", "w", 4, "Number of concurrent download workers")
	fs.DurationVar(&cfg.timeout, "timeout", defaultHTTPTimeout, "HTTP request timeout (e.g. 60s, 2m)")
	fs.BoolVarP(&cfg.verbose, "verbose", "v", false, "Enable verbose logging to stderr")
	fs.BoolVarP(&showHelp, "help", "h", false, "Show this help message and exit")

	fs.Usage = func() {
		out := os.Stderr
		if showHelp {
			out = os.Stdout
		}
		fmt.Fprintf(out, "Usage: %s [OPTIONS] [HOSTNAME_OR_PROPERTY...]\n\n", filepath.Base(os.Args[0]))
		fmt.Fprintln(out, "Download Akamai property XML metadata (or Rule Tree JSON) via EdgeGrid PAPI.")
		fmt.Fprintln(out, "By default, searches active hostnames (supports '*' wildcards; inactive properties are not matched).")
		fmt.Fprintln(out, "Use -p/--property to search by property name instead (includes inactive properties; supports '*' wildcards).")
		fmt.Fprintln(out, "If no arguments are specified, all active hostnames (or all properties with -p) are targeted.")
		fmt.Fprintln(out, "\nExamples:")
		fmt.Fprintln(out, "  property-md -s default app.example.com")
		fmt.Fprintln(out, "  property-md -s default -o - app.example.com | xmllint --format -")
		fmt.Fprintln(out, "  property-md -s default -d ./out -V latest \"*.example.com\"")
		fmt.Fprintln(out, "  property-md -s default -p -l \"my-prop-*\"")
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

	if !cfg.listOnly && fs.Changed("output") && fs.Changed("output-dir") {
		return cfg, false, fmt.Errorf("cannot specify both --output (-o) and --output-dir (-d)")
	}
	if !cfg.listOnly && fs.Changed("output") && cfg.outputFile == "" {
		return cfg, false, fmt.Errorf("--output (-o) must not be empty")
	}

	verSpec, err := ParseVersionSpec(rawVersion)
	if err != nil {
		return cfg, false, err
	}
	cfg.version = verSpec

	if cfg.workers < 1 {
		return cfg, false, fmt.Errorf("invalid workers %d: must be >= 1", cfg.workers)
	}
	if cfg.timeout <= 0 {
		return cfg, false, fmt.Errorf("invalid timeout %s: must be > 0", cfg.timeout)
	}

	cfg.edgercPath = expandHome(cfg.edgercPath)
	cfg.patterns = fs.Args()

	return cfg, false, nil
}

// runPool fans out work across up to workers goroutines and returns a channel of results.
func runPool[T, R any](ctx context.Context, workers int, items []T, fn func(context.Context, T) R) <-chan R {
	results := make(chan R, len(items))
	if len(items) == 0 {
		close(results)
		return results
	}

	jobs := make(chan T, len(items))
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

// rateLimitGuard records the first ErrRateLimited, cancels sibling workers,
// and filters out secondary context.Canceled errors caused by that cancellation.
type rateLimitGuard struct {
	cancel context.CancelFunc
	err    error
}

func (g *rateLimitGuard) handle(err error) bool {
	if errors.Is(err, ErrRateLimited) {
		if g.err == nil {
			g.err = err
			g.cancel()
		}
		return true
	}
	return errors.Is(err, context.Canceled) && g.err != nil
}

type downloadResult struct {
	target  PropertyTarget
	outFile string
	size    int
	err     error
}

type hostnameQueryJob struct {
	pattern string
	scope   GroupScope
}

type hostnameQueryResult struct {
	pattern string
	items   []PropertyItem
	err     error
}

type groupPropsResult struct {
	scope GroupScope
	items []PropertyItem
	err   error
}

func sortTargets(targets []PropertyTarget) {
	slices.SortFunc(targets, func(a, b PropertyTarget) int {
		if c := cmp.Compare(a.PropertyName, b.PropertyName); c != 0 {
			return c
		}
		return cmp.Compare(a.PropertyID, b.PropertyID)
	})
}

func resolveTargetsFromItems(items map[string]PropertyItem, cfg config) []PropertyTarget {
	targets := make([]PropertyTarget, 0, len(items))
	for _, item := range items {
		if cfg.listOnly {
			targets = append(targets, targetFromItem(item, 0))
			continue
		}
		ver, ok := ResolveVersion(item, cfg.version)
		if !ok {
			stdLog.Warn("Property %q has no %s version (available: %s)",
				item.PropertyName, cfg.version.String(), FormatAvailableVersions(item))
			continue
		}
		targets = append(targets, targetFromItem(item, ver))
	}
	sortTargets(targets)
	return targets
}

func resolveOptionalGroup(
	ctx context.Context,
	client *PapiClient,
	groupFilter string,
	requireContracts bool,
	bar *progressbar.ProgressBar,
) ([]GroupScope, map[string]bool, error) {
	if groupFilter == "" {
		return []GroupScope{{}}, nil, nil
	}
	if bar != nil {
		bar.Describe("Resolving group...")
	}
	stdLog.Info("Resolving group %q...", groupFilter)
	resolved, err := client.ResolveGroupScopes(ctx, groupFilter, requireContracts)
	if err != nil {
		return nil, nil, err
	}
	allowedGroups := make(map[string]bool, len(resolved))
	labels := make([]string, 0, len(resolved))
	for _, sc := range resolved {
		allowedGroups[sc.GroupID] = true
		if sc.ContractID != "" {
			labels = append(labels, sc.GroupID+"/"+sc.ContractID)
		} else {
			labels = append(labels, sc.GroupID)
		}
	}
	stdLog.Info("Resolved group %q -> %s", groupFilter, strings.Join(labels, ", "))
	return resolved, allowedGroups, nil
}

func discoverProperties(
	ctx context.Context,
	client *PapiClient,
	cfg config,
	showProgress bool,
) ([]PropertyTarget, error) {
	var bar *progressbar.ProgressBar
	if showProgress {
		desc := "Searching hostnames..."
		if cfg.propertySearch {
			desc = "Searching properties..."
		}
		bar = newSpinnerBar(desc)
		stdLog.SetActiveBar(bar)
	}
	defer func() {
		if bar != nil {
			_ = bar.Finish()
			stdLog.SetActiveBar(nil)
		}
	}()

	if cfg.propertySearch {
		return discoverByPropertyName(ctx, client, cfg, bar)
	}
	return discoverByHostname(ctx, client, cfg, bar)
}

func discoverByHostname(
	ctx context.Context,
	client *PapiClient,
	cfg config,
	bar *progressbar.ProgressBar,
) ([]PropertyTarget, error) {
	scopes, _, err := resolveOptionalGroup(ctx, client, cfg.groupFilter, false, bar)
	if err != nil {
		return nil, err
	}

	// Filter by network at /papi/v1/hostnames when targeting active production/staging versions.
	// In list mode, query both networks so staging-only and production-only properties are both included.
	networkFilter := ""
	if !cfg.listOnly {
		switch cfg.version.Mode {
		case VersionProduction:
			networkFilter = "production"
		case VersionStaging:
			networkFilter = "staging"
		}
	}

	patterns := cfg.patterns
	if len(patterns) == 0 {
		patterns = []string{""}
	}
	queryJobs := make([]hostnameQueryJob, 0, len(patterns)*len(scopes))
	for _, pat := range patterns {
		for _, sc := range scopes {
			queryJobs = append(queryJobs, hostnameQueryJob{pattern: pat, scope: sc})
		}
	}

	discovered := make(map[string]PropertyItem)
	matchedPattern := make(map[string]bool, len(cfg.patterns))
	{
		w := min(cfg.workers, len(queryJobs))
		stdLog.Info("Querying %d %s via /papi/v1/hostnames (workers=%d)...",
			len(queryJobs), plural(len(queryJobs), "request", "requests"), w)

		qCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		rl := rateLimitGuard{cancel: cancel}

		results := runPool(qCtx, cfg.workers, queryJobs, func(c context.Context, job hostnameQueryJob) hostnameQueryResult {
			items, err := client.ListAccountHostnames(c, job.pattern, networkFilter, job.scope)
			return hostnameQueryResult{pattern: job.pattern, items: items, err: err}
		})

		done := 0
		for res := range results {
			done++
			if bar != nil {
				bar.Describe(fmt.Sprintf("Searching hostnames (%d/%d)...", done, len(queryJobs)))
				_ = bar.Add(1)
			}
			if res.err != nil {
				if rl.handle(res.err) {
					continue
				}
				stdLog.Warn("Failed to search %q: %v", res.pattern, res.err)
				continue
			}
			if len(res.items) > 0 {
				matchedPattern[res.pattern] = true
			}
			for _, item := range res.items {
				if _, exists := discovered[item.PropertyID]; !exists {
					discovered[item.PropertyID] = item
				}
			}
		}

		if rl.err != nil {
			return nil, rl.err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}

	for _, pat := range cfg.patterns {
		if !matchedPattern[pat] {
			stdLog.Warn("No match found for %q (searched active hostnames; use -p/--property to search by property name, including inactive properties)", pat)
		}
	}

	if len(discovered) == 0 {
		return nil, nil
	}

	// Resolve versions: explicit -V <N> (download mode) does not need version lookup;
	// remaining items are resolved in batches per unique (groupId, contractId).
	targetsByID := make(map[string]PropertyTarget, len(discovered))
	needByID := make(map[string]PropertyItem)
	scopeSet := make(map[GroupScope]bool)

	for _, item := range discovered {
		if !cfg.listOnly && cfg.version.Mode == VersionExplicit {
			targetsByID[item.PropertyID] = targetFromItem(item, cfg.version.Explicit)
			continue
		}
		needByID[item.PropertyID] = item
		scopeSet[GroupScope{GroupID: item.GroupID, ContractID: item.ContractID}] = true
	}

	if len(scopeSet) > 0 {
		uniqueScopes := make([]GroupScope, 0, len(scopeSet))
		for sc := range scopeSet {
			uniqueScopes = append(uniqueScopes, sc)
		}
		slices.SortFunc(uniqueScopes, func(a, b GroupScope) int {
			if c := cmp.Compare(a.GroupID, b.GroupID); c != 0 {
				return c
			}
			return cmp.Compare(a.ContractID, b.ContractID)
		})

		w := min(cfg.workers, len(uniqueScopes))
		stdLog.Info("Resolving versions for %d matched %s across %d %s (workers=%d)...",
			len(needByID), plural(len(needByID), "property", "properties"),
			len(uniqueScopes), plural(len(uniqueScopes), "group", "groups"), w)

		dCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		rl := rateLimitGuard{cancel: cancel}

		results := runPool(dCtx, cfg.workers, uniqueScopes, func(c context.Context, sc GroupScope) groupPropsResult {
			items, err := client.FetchGroupProperties(c, sc)
			return groupPropsResult{scope: sc, items: items, err: err}
		})

		done := 0
		for res := range results {
			done++
			if bar != nil {
				bar.Describe(fmt.Sprintf("Resolving versions (%d/%d groups)...", done, len(uniqueScopes)))
				_ = bar.Add(1)
			}
			if res.err != nil {
				if rl.handle(res.err) {
					continue
				}
				stdLog.Warn("Failed to fetch properties for %s/%s: %v", res.scope.GroupID, res.scope.ContractID, res.err)
				continue
			}

			for _, item := range res.items {
				if _, wanted := needByID[item.PropertyID]; !wanted {
					continue
				}
				if cfg.listOnly {
					targetsByID[item.PropertyID] = targetFromItem(item, 0)
					continue
				}
				ver, ok := ResolveVersion(item, cfg.version)
				if !ok {
					stdLog.Warn("Property %q has no %s version (available: %s)",
						item.PropertyName, cfg.version.String(), FormatAvailableVersions(item))
					continue
				}
				targetsByID[item.PropertyID] = targetFromItem(item, ver)
			}
		}

		if rl.err != nil {
			return nil, rl.err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}

	targets := make([]PropertyTarget, 0, len(targetsByID))
	for _, t := range targetsByID {
		targets = append(targets, t)
	}
	sortTargets(targets)
	return targets, nil
}

func discoverByPropertyName(
	ctx context.Context,
	client *PapiClient,
	cfg config,
	bar *progressbar.ProgressBar,
) ([]PropertyTarget, error) {
	needsGroupScan := len(cfg.patterns) == 0 || slices.ContainsFunc(cfg.patterns, HasWildcard)

	// Fast path: exact property name(s) only -> POST /papi/v1/search/find-by-value.
	if !needsGroupScan {
		_, allowedGroups, err := resolveOptionalGroup(ctx, client, cfg.groupFilter, false, bar)
		if err != nil {
			return nil, err
		}

		w := min(cfg.workers, len(cfg.patterns))
		stdLog.Info("Searching %d %s via /papi/v1/search/find-by-value (workers=%d)...",
			len(cfg.patterns), plural(len(cfg.patterns), "property", "properties"), w)

		qCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		rl := rateLimitGuard{cancel: cancel}

		results := runPool(qCtx, cfg.workers, cfg.patterns, func(c context.Context, name string) hostnameQueryResult {
			items, err := client.SearchPropertyByName(c, name)
			if err != nil || allowedGroups == nil {
				return hostnameQueryResult{pattern: name, items: items, err: err}
			}
			filtered := make([]PropertyItem, 0, len(items))
			for _, item := range items {
				if allowedGroups[item.GroupID] {
					filtered = append(filtered, item)
				}
			}
			return hostnameQueryResult{pattern: name, items: filtered}
		})

		discovered := make(map[string]PropertyItem)
		done := 0
		for res := range results {
			done++
			if bar != nil {
				bar.Describe(fmt.Sprintf("Searching properties (%d/%d)...", done, len(cfg.patterns)))
				_ = bar.Add(1)
			}
			if res.err != nil {
				if rl.handle(res.err) {
					continue
				}
				stdLog.Warn("Failed to search property %q: %v", res.pattern, res.err)
				continue
			}
			if len(res.items) == 0 {
				stdLog.Warn("No match found for property %q", res.pattern)
				continue
			}
			for _, item := range res.items {
				discovered[item.PropertyID] = item
			}
		}

		if rl.err != nil {
			return nil, rl.err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(discovered) == 0 {
			return nil, nil
		}
		return resolveTargetsFromItems(discovered, cfg), nil
	}

	// Wildcard or zero-argument property scan -> GET /papi/v1/properties per (groupId, contractId).
	var scopes []GroupScope
	if cfg.groupFilter != "" {
		var err error
		scopes, _, err = resolveOptionalGroup(ctx, client, cfg.groupFilter, true, bar)
		if err != nil {
			return nil, err
		}
	} else {
		if bar != nil {
			bar.Describe("Fetching groups...")
		}
		stdLog.Info("Fetching all groups via /papi/v1/groups...")
		var err error
		scopes, err = client.FetchAllGroupScopes(ctx)
		if err != nil {
			return nil, err
		}
		if len(scopes) > defaultRateBurst {
			estDur := time.Duration(math.Ceil(float64(len(scopes)-defaultRateBurst)/defaultRatePerSec)) * time.Second
			stdLog.Warn("Scanning %d group/contract scopes across the account (may take ~%s+); use -g/--group to narrow the scope",
				len(scopes), estDur)
		}
	}

	if len(scopes) == 0 {
		return nil, nil
	}

	w := min(cfg.workers, len(scopes))
	stdLog.Info("Scanning properties across %d %s (workers=%d)...",
		len(scopes), plural(len(scopes), "group/contract scope", "group/contract scopes"), w)

	sCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	rl := rateLimitGuard{cancel: cancel}

	results := runPool(sCtx, cfg.workers, scopes, func(c context.Context, sc GroupScope) groupPropsResult {
		items, err := client.FetchGroupProperties(c, sc)
		return groupPropsResult{scope: sc, items: items, err: err}
	})

	discovered := make(map[string]PropertyItem)
	matchedPattern := make(map[string]bool, len(cfg.patterns))
	done := 0
	for res := range results {
		done++
		if bar != nil {
			bar.Describe(fmt.Sprintf("Scanning properties (%d/%d groups)...", done, len(scopes)))
			_ = bar.Add(1)
		}
		if res.err != nil {
			if rl.handle(res.err) {
				continue
			}
			stdLog.Warn("Failed to fetch properties for %s/%s: %v", res.scope.GroupID, res.scope.ContractID, res.err)
			continue
		}

		for _, item := range res.items {
			if len(cfg.patterns) == 0 {
				discovered[item.PropertyID] = item
				continue
			}
			matched := false
			for _, pat := range cfg.patterns {
				if MatchWildcard(pat, item.PropertyName) {
					matchedPattern[pat] = true
					matched = true
				}
			}
			if matched {
				discovered[item.PropertyID] = item
			}
		}
	}

	if rl.err != nil {
		return nil, rl.err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	for _, pat := range cfg.patterns {
		if !matchedPattern[pat] {
			stdLog.Warn("No match found for property %q", pat)
		}
	}

	if len(discovered) == 0 {
		return nil, nil
	}
	return resolveTargetsFromItems(discovered, cfg), nil
}

func targetFromItem(item PropertyItem, ver int) PropertyTarget {
	return PropertyTarget{
		PropertyID:        item.PropertyID,
		PropertyName:      item.PropertyName,
		Version:           ver,
		LatestVersion:     item.LatestVersion,
		ProductionVersion: item.ProductionVersion,
		StagingVersion:    item.StagingVersion,
		ContractID:        item.ContractID,
		GroupID:           item.GroupID,
	}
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
	stdLog.Info("Downloading %s to stdout (workers=%d)...", cfg.formatLabel(), min(cfg.workers, total))
	var dlBar *progressbar.ProgressBar
	if showProgress {
		dlBar = newDownloadBar(total, cfg.formatLabel(), true)
		stdLog.SetActiveBar(dlBar)
	}

	dlCtx, cancelDL := context.WithCancel(ctx)
	defer cancelDL()
	rl := rateLimitGuard{cancel: cancelDL}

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
	for res := range results {
		idx++
		if res.err != nil {
			if rl.handle(res.err) {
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

	if rl.err != nil {
		return rl.err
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
	stdLog.Info("Downloading %s (workers=%d)...", cfg.formatLabel(), min(cfg.workers, total))
	var dlBar *progressbar.ProgressBar
	if showProgress {
		dlBar = newDownloadBar(total, cfg.formatLabel(), false)
		stdLog.SetActiveBar(dlBar)
	}

	dlCtx, cancelDL := context.WithCancel(ctx)
	defer cancelDL()
	rl := rateLimitGuard{cancel: cancelDL}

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
	for res := range results {
		idx++
		if res.err != nil {
			if rl.handle(res.err) {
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

	if rl.err != nil {
		return rl.err
	}

	elapsed := time.Since(startTime).Round(100 * time.Millisecond)
	stdLog.Info("Completed in %s: %d succeeded, %d failed (output: %s)", elapsed, success, failed, cfg.outputDir)
	return nil
}

func formatOptionalVersion(v *int) string {
	if v == nil {
		return "-"
	}
	return fmt.Sprintf("v%d", *v)
}

func writeTargetList(w io.Writer, jsonOutput bool, targets []PropertyTarget) error {
	if jsonOutput {
		type listEntry struct {
			PropertyName      string `json:"propertyName"`
			PropertyID        string `json:"propertyId"`
			ProductionVersion *int   `json:"productionVersion"`
			StagingVersion    *int   `json:"stagingVersion"`
			LatestVersion     *int   `json:"latestVersion"`
			GroupID           string `json:"groupId"`
			ContractID        string `json:"contractId"`
		}
		entries := make([]listEntry, 0, len(targets))
		for _, t := range targets {
			entries = append(entries, listEntry{
				PropertyName:      t.PropertyName,
				PropertyID:        t.PropertyID,
				ProductionVersion: t.ProductionVersion,
				StagingVersion:    t.StagingVersion,
				LatestVersion:     t.LatestVersion,
				GroupID:           t.GroupID,
				ContractID:        t.ContractID,
			})
		}
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		if err := enc.Encode(entries); err != nil {
			return fmt.Errorf("failed to write JSON list to stdout: %w", err)
		}
		return nil
	}

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(tw, "PROPERTY\tPROD\tSTAG\tLATEST"); err != nil {
		return fmt.Errorf("failed to write list to stdout: %w", err)
	}
	for _, t := range targets {
		if _, err := fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n",
			t.PropertyName,
			formatOptionalVersion(t.ProductionVersion),
			formatOptionalVersion(t.StagingVersion),
			formatOptionalVersion(t.LatestVersion),
		); err != nil {
			return fmt.Errorf("failed to write list to stdout: %w", err)
		}
	}
	if err := tw.Flush(); err != nil {
		return fmt.Errorf("failed to write list to stdout: %w", err)
	}
	return nil
}

func printTargetList(cfg config, targets []PropertyTarget, startTime time.Time) error {
	if err := writeTargetList(os.Stdout, cfg.jsonOutput, targets); err != nil {
		return err
	}

	elapsed := time.Since(startTime).Round(100 * time.Millisecond)
	stdLog.Info("Completed in %s: listed %d %s", elapsed, len(targets), plural(len(targets), "property", "properties"))
	return nil
}

func run(ctx context.Context, cfg config) error {
	startTime := time.Now()
	stdLog.SetVerbose(cfg.verbose)
	showProgress := !cfg.verbose && !cfg.listOnly && cfg.outputFile != "-" && isStderrTTY()

	client, err := NewPapiClient(cfg.edgercPath, cfg.section, cfg.accountKey, cfg.workers, cfg.timeout)
	if err != nil {
		return err
	}

	filterDisplay := "* (all active hostnames)"
	if cfg.propertySearch {
		filterDisplay = "* (all properties)"
	}
	if len(cfg.patterns) > 0 {
		filterDisplay = strings.Join(cfg.patterns, ", ")
	}
	outputDisplay := cfg.outputDir
	if cfg.listOnly || cfg.outputFile == "-" {
		outputDisplay = "stdout"
	} else if cfg.outputFile != "" {
		outputDisplay = cfg.outputFile
	}

	stdLog.Info("Starting property-md")
	stdLog.Info("  Access Token : %s", client.AccessToken())
	if cfg.accountKey != "" {
		stdLog.Info("  Account Key  : %s", cfg.accountKey)
	}
	if cfg.groupFilter != "" {
		stdLog.Info("  Group        : %s", cfg.groupFilter)
	}
	stdLog.Info("  Search Mode  : %s", cfg.searchModeDisplay())
	if !cfg.listOnly {
		stdLog.Info("  Version      : %s", cfg.versionDisplay())
	}
	stdLog.Info("  Format       : %s", cfg.formatDisplay())
	stdLog.Info("  Filter       : %s", filterDisplay)
	stdLog.Info("  Output       : %s", outputDisplay)
	stdLog.Info("  Workers      : %d", cfg.workers)

	targets, err := discoverProperties(ctx, client, cfg, showProgress)
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		if cfg.listOnly {
			stdLog.Info("No matching properties found")
		} else {
			stdLog.Info("No matching properties found (version=%s)", cfg.versionDisplay())
		}
		return nil
	}

	stdLog.Info("Matched %d %s", len(targets), plural(len(targets), "property", "properties"))

	if cfg.listOnly {
		return printTargetList(cfg, targets, startTime)
	}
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
