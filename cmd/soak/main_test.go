package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestSoakRejectsUnboundedOrAmbiguousArguments(t *testing.T) {
	for _, args := range [][]string{
		{"-sessions", "0"}, {"-sessions", "17"}, {"-rounds", "0"}, {"-rounds", "1001"},
		{"-duration", "11m"}, {"-duration", "-1s"}, {"-duration", "1ns"},
		{"-duration", "1s", "-rounds", "4"}, {"-interval", "-1s"}, {"-interval", "2m"},
		{"-sample", "1ms"}, {"-duration", "5m", "-sample", "10ms"}, {"-profile"}, {"extra"},
	} {
		if _, err := parse(args, io.Discard); err == nil {
			t.Fatalf("accepted invalid limits %v", args)
		}
	}
	if err := command(t.Context(), []string{"-help"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
}

func TestSoakOfflineCompositionProfilesAndCleanup(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	output := filepath.Join(tmp, "result")
	var stdout bytes.Buffer
	err := command(t.Context(), []string{"-sessions", "3", "-rounds", "2", "-interval", "0", "-output", output, "-profile"}, &stdout, io.Discard)
	if err != nil {
		t.Fatalf("command: %v\n%s", err, stdout.String())
	}
	var r report
	if err := json.Unmarshal(stdout.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if !r.OK || !r.StateRemoved || r.Rounds != 2 || r.Stop != "round_limit" || len(r.Samples) < 3 {
		t.Fatalf("invalid report: %+v", r)
	}
	before, after := r.Samples[len(r.Samples)-2], r.Samples[len(r.Samples)-1]
	c := after.Counts
	if c.Completed != 6 || c.Succeeded != 2 || c.Cancelled != 2 || c.BudgetStopped != 2 ||
		c.Attempts != 22 || c.Tools != 6 || c.Opened != 10 || c.Closed != 10 || c.Active != 0 || c.Peak > 3 {
		t.Fatalf("workload invariants: %+v", c)
	}
	if before.StateFiles != after.StateFiles || before.StateBytes != after.StateBytes ||
		after.Phase != "after_retention_start_sweep" || before.Counts.Attempts != after.Counts.Attempts {
		t.Fatalf("retention probe changed durable state or dispatched a model: %+v / %+v", before, after)
	}
	disk, err := os.ReadFile(filepath.Join(output, "summary.json"))
	if err != nil || !bytes.Equal(disk, stdout.Bytes()) {
		t.Fatalf("saved report differs: %v", err)
	}
	for _, name := range []string{"heap-before.pprof", "heap-after.pprof", "allocs.pprof"} {
		f, err := os.Open(filepath.Join(output, name))
		if err != nil {
			t.Fatal(err)
		}
		z, err := gzip.NewReader(f)
		if err != nil {
			f.Close()
			t.Fatal(err)
		}
		n, err := io.Copy(io.Discard, z)
		z.Close()
		f.Close()
		if err != nil || n == 0 {
			t.Fatalf("invalid profile %s: bytes=%d error=%v", name, n, err)
		}
	}
	entries, err := os.ReadDir(tmp)
	if err != nil || len(entries) != 1 || entries[0].Name() != "result" {
		t.Fatalf("temporary workload state left behind: %v / %v", entries, err)
	}
	// An existing measurement directory is rejected before starting any workload.
	if err := command(t.Context(), []string{"-output", output}, io.Discard, io.Discard); err == nil {
		t.Fatal("existing output directory accepted")
	}
}

func TestSoakCancellationReturnsFailureAndRemovesState(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var stdout bytes.Buffer
	if err := command(ctx, nil, &stdout, io.Discard); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation not preserved: %v", err)
	}
	var r report
	if err := json.Unmarshal(stdout.Bytes(), &r); err != nil || r.OK || !r.StateRemoved || r.Failure == "" {
		t.Fatalf("failure report: %+v, %v", r, err)
	}
	entries, err := os.ReadDir(tmp)
	if err != nil || len(entries) != 0 {
		t.Fatalf("cancelled workload state left behind: %v / %v", entries, err)
	}
}

func TestSoakDurationStopsStartingRounds(t *testing.T) {
	var stdout bytes.Buffer
	err := command(t.Context(), []string{"-duration", "10ms", "-interval", "0", "-sessions", "1"}, &stdout, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var r report
	if err := json.Unmarshal(stdout.Bytes(), &r); err != nil || !r.OK || r.Stop != "duration" || r.Rounds < 1 || r.Rounds >= maxRounds {
		t.Fatalf("duration report: %+v, %v", r, err)
	}
}
