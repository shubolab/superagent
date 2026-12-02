package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"time"
)

func takeSample(root, phase string, started time.Time, stats *workload) (sample, error) {
	// Samples are at quiescent round boundaries and deliberately force GC.
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	s := sample{Phase: phase, Elapsed: time.Since(started), Counts: stats.snapshot(),
		HeapAlloc: m.HeapAlloc, HeapInuse: m.HeapInuse, HeapObjects: m.HeapObjects,
		TotalAlloc: m.TotalAlloc, NumGC: m.NumGC, Goroutines: runtime.NumGoroutine()}
	err := filepath.WalkDir(root, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err == nil && info.Mode().IsRegular() {
			s.StateFiles++
			s.StateBytes += info.Size()
		}
		return err
	})
	return s, err
}

func writeProfile(output, name, kind string) error {
	f, err := os.OpenFile(filepath.Join(output, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	err = pprof.Lookup(kind).WriteTo(f, 0)
	return errors.Join(err, f.Close())
}
