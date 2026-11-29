package session

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/shubolab/superagent/internal/contract"
	"github.com/shubolab/superagent/internal/durable"
)

// Summary describes a saved session without opening it for writes or recovery.
type Summary struct {
	Session string
	Prompt  string
	Updated time.Time
}

func (f Files) List(ctx context.Context, subject contract.SubjectID, runner contract.RunnerRef) ([]Summary, error) {
	dir, err := os.Open(f.Directory)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	var list []Summary
	for {
		entries, err := dir.ReadDir(64)
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			key, ok := strings.CutSuffix(entry.Name(), ".session")
			if !ok || !validDigest(key) || !entry.Type().IsRegular() {
				continue
			}
			info, err := entry.Info()
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			path := filepath.Join(f.Directory, entry.Name())
			var idx Index
			if err := durable.Read(path, &idx); err != nil || idx.Scope.Subject != subject || idx.Scope.Runner != runner ||
				idx.Scope.Session == "" || indexKey(idx.Scope) != key || idx.Version != uint64(len(idx.Receipts)) ||
				!validHistoryOffsets(idx) || (idx.Version == 0 && idx.Pending == nil) {
				continue
			}
			list = append(list, Summary{Session: idx.Scope.Session, Prompt: firstPrompt(path, idx), Updated: info.ModTime()})
		}
		if errors.Is(err, io.EOF) {
			return list, ctx.Err()
		}
		if err != nil {
			return nil, err
		}
	}
}

func firstPrompt(path string, idx Index) string {
	if idx.Version > 0 {
		store := Store{indexPath: path, scope: idx.Scope}
		if turn, err := store.ReadTurn(idx, 1); err == nil {
			for _, message := range turn.Messages {
				if message.User != nil {
					return promptLine(message.User.Text)
				}
			}
		}
	}
	if idx.Pending != nil {
		return promptLine(idx.Pending.Request.Input.Text)
	}
	return ""
}

func promptLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	for offset := range line {
		if offset >= 256 {
			return strings.Clone(line[:offset])
		}
	}
	return strings.Clone(line)
}
