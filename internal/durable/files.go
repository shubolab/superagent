// Package durable provides local process-safe storage for checkpoints and receipts.
package durable

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

const MaxRecordBytes = 32 << 20

var ErrLocked = errors.New("durable record is locked")
var errRecordLimit = errors.New("durable record exceeds size limit")

func Directory(path string) error {
	if !filepath.IsAbs(path) {
		return errors.New("durable storage requires an absolute directory")
	}
	if err := os.MkdirAll(path, 0700); err != nil {
		return err
	}
	return SyncDirectory(filepath.Dir(path))
}

func Digest(value any) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func Read(path string, dst any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	err = readRecord(f, dst)
	if err != nil {
		// Preserve the size error for oversized files even if malformed JSON
		// lets the decoder stop early. Valid reads need no metadata syscall.
		if info, statErr := f.Stat(); statErr == nil && info.Size() > MaxRecordBytes {
			return errRecordLimit
		}
	}
	return err
}

func readRecord(source io.Reader, dst any) error {
	// Read one byte beyond the limit so decoder EOF cannot hide an oversized
	// record. Atomic writes remain the authority; no file contents are retained
	// between calls.
	reader := &io.LimitedReader{R: source, N: MaxRecordBytes + 1}
	decoder := json.NewDecoder(reader)
	decoder.DisallowUnknownFields()
	err := decoder.Decode(dst)
	if reader.N == 0 {
		return errRecordLimit
	}
	if err != nil {
		return err
	}
	err = decoder.Decode(new(any))
	if reader.N == 0 {
		return errRecordLimit
	}
	if err != io.EOF {
		return errors.Join(errors.New("invalid durable record suffix"), err)
	}
	return nil
}

// Write distinguishes failures after rename, where the commit must be checked by reopening.
func Write(path string, value any) (renamed bool, err error) {
	data, err := json.Marshal(value)
	if err != nil {
		return false, err
	}
	return WriteBytes(path, data)
}

// WriteBytes atomically replaces a bounded file and syncs its parent directory.
func WriteBytes(path string, data []byte) (renamed bool, err error) {
	if len(data) > MaxRecordBytes {
		return false, errRecordLimit
	}
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".record-")
	if err != nil {
		return false, err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return false, err
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return false, err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return false, err
	}
	return true, SyncDirectory(dir)
}

func SyncDirectory(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
