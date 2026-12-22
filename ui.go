package main

import (
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/schollz/progressbar/v3"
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

func newDownloadBar(total int, formatLabel string, clearOnFinish bool) *progressbar.ProgressBar {
	opts := []progressbar.Option{
		progressbar.OptionSetWriter(os.Stderr),
		progressbar.OptionSetDescription("Downloading " + formatLabel),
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
