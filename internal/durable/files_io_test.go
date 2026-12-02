package durable

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A LimitedReader's EOF is not the source's EOF, even after a complete value.
func TestReadRecordIOBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, suffix string
		padding      int64
		wantLimit    bool
	}{
		{"exact", "", MaxRecordBytes - 2, false},
		{"extra-whitespace", " ", MaxRecordBytes - 2, true},
		{"second-json-at-limit", "{}", MaxRecordBytes - 2, true},
		{"second-json-across-limit", "{}", MaxRecordBytes - 3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := io.MultiReader(strings.NewReader("{}"), io.LimitReader(spacesIO{}, tc.padding), strings.NewReader(tc.suffix))
			err := readRecord(reader, new(struct{}))
			if (tc.wantLimit && !errors.Is(err, errRecordLimit)) || (!tc.wantLimit && err != nil) {
				t.Fatalf("read boundary: %v", err)
			}
		})
	}
}

type spacesIO struct{}

func (spacesIO) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	return len(p), nil
}

func TestReadRecordIOStrictJSON(t *testing.T) {
	for _, input := range []string{
		`{"Unknown":true}`, `{"Value":{"Unknown":true}}`, `{} {}`, "{}\x00", `{"Value":`, "",
	} {
		var value struct{ Value struct{} }
		if err := readRecord(strings.NewReader(input), &value); err == nil {
			t.Fatalf("accepted malformed record %q", input)
		}
	}
	if err := readRecord(strings.NewReader("{} \n\t"), new(struct{})); err != nil {
		t.Fatal(err)
	}
	want := errors.New("reader failure")
	if err := readRecord(failingIO{want}, new(struct{})); !errors.Is(err, want) {
		t.Fatalf("lost read failure: %v", err)
	}
	if err := readRecord(io.MultiReader(strings.NewReader("{}"), failingIO{want}), new(struct{})); !errors.Is(err, want) {
		t.Fatalf("lost suffix read failure: %v", err)
	}
}

type failingIO struct{ err error }

func (f failingIO) Read([]byte) (int, error) { return 0, f.err }

func TestReadIOOversizedMalformed(t *testing.T) {
	for _, prefix := range []string{`{} {}`, `{"Unknown":true}`, `{"Value":!}`} {
		path := filepath.Join(t.TempDir(), "record")
		if err := os.WriteFile(path, []byte(prefix), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(path, MaxRecordBytes+1); err != nil {
			t.Fatal(err)
		}
		if err := Read(path, new(struct{ Value int })); !errors.Is(err, errRecordLimit) {
			t.Fatalf("oversized record with prefix %q: %v", prefix, err)
		}
	}
}
