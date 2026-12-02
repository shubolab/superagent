// Command soak exercises a bounded, offline SDK workload and samples resources.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"time"
)

const maxRounds = 1000

type options struct {
	Sessions int           `json:"sessions"`
	Rounds   int           `json:"round_limit"`
	Duration time.Duration `json:"duration_ns"`
	Interval time.Duration `json:"interval_ns"`
	Sample   time.Duration `json:"sample_interval_ns"`
	output   string
	profile  bool
}

func parse(args []string, stderr io.Writer) (options, error) {
	o := options{}
	f := flag.NewFlagSet("soak", flag.ContinueOnError)
	f.SetOutput(stderr)
	f.IntVar(&o.Sessions, "sessions", 3, "concurrent sessions (1..16)")
	f.IntVar(&o.Rounds, "rounds", 4, "rounds per session (1..1000); exclusive with duration")
	f.DurationVar(&o.Duration, "duration", 0, "stop starting rounds after this duration (up to 10m); cap 1000 rounds")
	f.DurationVar(&o.Interval, "interval", 250*time.Millisecond, "pause between quiescent rounds (0..1m)")
	f.DurationVar(&o.Sample, "sample", 5*time.Second, "minimum interval between post-GC samples (10ms..1m)")
	f.StringVar(&o.output, "output", "", "new directory to retain summary.json and optional profiles")
	f.BoolVar(&o.profile, "profile", false, "write before/after heap and final allocs pprof; requires output")
	if err := f.Parse(args); err != nil {
		return o, err
	}
	explicitRounds := false
	f.Visit(func(v *flag.Flag) { explicitRounds = explicitRounds || v.Name == "rounds" })
	if f.NArg() != 0 || o.Sessions < 1 || o.Sessions > 16 || o.Rounds < 1 || o.Rounds > maxRounds ||
		o.Duration < 0 || o.Duration > 10*time.Minute || (o.Duration > 0 && o.Duration < 10*time.Millisecond) || (o.Duration > 0 && explicitRounds) ||
		o.Interval < 0 || o.Interval > time.Minute || o.Sample < 10*time.Millisecond || o.Sample > time.Minute ||
		(o.Duration > 0 && o.Duration/o.Sample > 250) || (o.profile && o.output == "") {
		return o, errors.New("invalid limits: see -help; duration/sample must not exceed 250")
	}
	if o.Duration > 0 {
		o.Rounds = maxRounds
	}
	return o, nil
}

type counts struct {
	Completed     uint64 `json:"completed_runs"`
	Succeeded     uint64 `json:"succeeded"`
	Cancelled     uint64 `json:"cancelled"`
	BudgetStopped uint64 `json:"budget_stopped"`
	Attempts      uint64 `json:"model_attempts"`
	Tools         uint64 `json:"tool_invocations"`
	Opened        int64  `json:"streams_opened"`
	Closed        int64  `json:"streams_closed"`
	Active        int64  `json:"streams_active"`
	Peak          int64  `json:"streams_peak"`
	HookFinished  uint64 `json:"hook_finished_delivered"`
	HookDropped   uint64 `json:"hook_notifications_dropped"`
}

type sample struct {
	Phase       string        `json:"phase"`
	Elapsed     time.Duration `json:"elapsed_ns"`
	Counts      counts        `json:"counts"`
	HeapAlloc   uint64        `json:"heap_alloc_bytes"`
	HeapInuse   uint64        `json:"heap_inuse_bytes"`
	HeapObjects uint64        `json:"heap_objects"`
	TotalAlloc  uint64        `json:"total_alloc_bytes"`
	NumGC       uint32        `json:"num_gc"`
	Goroutines  int           `json:"goroutines"`
	StateFiles  int64         `json:"state_files"`
	StateBytes  int64         `json:"state_logical_bytes"`
}

type report struct {
	Schema         int           `json:"schema"`
	GoVersion      string        `json:"go_version"`
	Platform       string        `json:"platform"`
	GOMAXPROCS     int           `json:"gomaxprocs"`
	Config         options       `json:"config"`
	OK             bool          `json:"ok"`
	Failure        string        `json:"failure,omitempty"`
	Stop           string        `json:"stop"`
	Rounds         int           `json:"rounds_completed"`
	Retention      time.Duration `json:"result_retention_ns"`
	Elapsed        time.Duration `json:"elapsed_ns"`
	StateRemoved   bool          `json:"temporary_state_removed"`
	SamplesOmitted uint64        `json:"periodic_samples_omitted"`
	Samples        []sample      `json:"samples"`
}

func command(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	o, err := parse(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	if o.output != "" {
		// Never overwrite a prior measurement or put workload state in its output.
		if err := os.Mkdir(o.output, 0700); err != nil {
			return fmt.Errorf("create output directory: %w", err)
		}
	}
	r, runErr := execute(ctx, o)
	r.OK = runErr == nil
	if runErr != nil {
		r.Failure = "workload_or_output_failed"
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return errors.Join(runErr, err)
	}
	data = append(data, '\n')
	if o.output != "" {
		err = os.WriteFile(filepath.Join(o.output, "summary.json"), data, 0600)
		if err != nil {
			r.OK, r.Failure = false, "report_write_failed"
			data, _ = json.MarshalIndent(r, "", "  ")
			data = append(data, '\n')
		}
	}
	_, writeErr := stdout.Write(data)
	return errors.Join(runErr, err, writeErr)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := command(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "soak:", err)
		os.Exit(1)
	}
}

func initialReport(o options) report {
	return report{Schema: 1, Config: o, GoVersion: runtime.Version(),
		Platform: runtime.GOOS + "/" + runtime.GOARCH, GOMAXPROCS: runtime.GOMAXPROCS(0), Retention: 2 * time.Second}
}
