// Package environment owns local workspace roots and per-call read grants.
package environment

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shubolab/superagent/internal/contract"
)

type WorkspaceConfig struct {
	Root         string
	ReadPrefixes []string
}

type workspace struct {
	path     string
	identity fs.FileInfo
	prefixes map[string]fs.FileInfo
}

type allocation struct {
	scope  contract.RunScope
	root   *os.Root
	grants map[contract.EnvironmentGrantRef]*grant
}

type grant struct {
	scope       contract.CallScope
	root        *os.Root
	file        string
	reader      *readHandle
	scanned     atomic.Uint64
	publish     func() error
	releaseSlot func()
}

type Local struct {
	workspaces   map[contract.WorkspaceRef]workspace
	admission    readAdmission
	maxScanBytes uint64
	mu           sync.Mutex
	next         uint64
	runs         map[contract.EnvironmentHandle]*allocation
}

func NewLocal(config map[contract.WorkspaceRef]WorkspaceConfig) (*Local, error) {
	return NewLocalWithOptions(config, DefaultReadOptions())
}

func NewLocalWithOptions(config map[contract.WorkspaceRef]WorkspaceConfig, options ReadOptions) (*Local, error) {
	if options.MaxScanBytes == 0 || options.MaxConcurrentReads <= 0 || options.MaxQueuedReads < 0 {
		return nil, fmt.Errorf("%w: invalid local read capacity", contract.ErrInvalidConfiguration)
	}
	if !supportsRootedRead || len(config) == 0 {
		return nil, fmt.Errorf("%w: local rooted read environment unavailable", contract.ErrInvalidConfiguration)
	}
	local := &Local{
		admission:    readAdmission{active: make(chan struct{}, options.MaxConcurrentReads), waiting: make(chan struct{}, options.MaxQueuedReads)},
		maxScanBytes: options.MaxScanBytes,
		workspaces:   make(map[contract.WorkspaceRef]workspace, len(config)),
		runs:         make(map[contract.EnvironmentHandle]*allocation),
	}
	for ref, cfg := range config {
		if ref == "" || !filepath.IsAbs(cfg.Root) || len(cfg.ReadPrefixes) == 0 {
			return nil, fmt.Errorf("%w: invalid workspace %q", contract.ErrInvalidConfiguration, ref)
		}
		ws, err := inspectWorkspace(cfg)
		if err != nil {
			return nil, fmt.Errorf("%w: workspace %q: %v", contract.ErrInvalidConfiguration, ref, err)
		}
		local.workspaces[ref] = ws
	}
	return local, nil
}

func inspectWorkspace(cfg WorkspaceConfig) (workspace, error) {
	root, err := os.OpenRoot(cfg.Root)
	if err != nil {
		return workspace{}, err
	}
	defer root.Close()
	identity, err := root.Stat(".")
	if err != nil {
		return workspace{}, err
	}
	prefixes := make(map[string]fs.FileInfo, len(cfg.ReadPrefixes))
	for _, prefix := range cfg.ReadPrefixes {
		if !fs.ValidPath(prefix) || strings.Contains(prefix, "\\") {
			return workspace{}, contract.ErrInvalidRequest
		}
		info, err := root.Lstat(prefix)
		if err != nil || !info.IsDir() {
			return workspace{}, contract.ErrAccessDenied
		}
		prefixes[prefix] = info
	}
	return workspace{path: cfg.Root, identity: identity, prefixes: prefixes}, nil
}

func (l *Local) Allocate(ctx context.Context, scope contract.RunScope) (contract.EnvironmentHandle, error) {
	ws, ok := l.workspaces[scope.Workspace]
	if !ok || scope.Runner == "" || scope.Subject == "" || scope.RunID == "" || expired(ctx, scope) {
		return "", contract.ErrAccessDenied
	}
	root, err := os.OpenRoot(ws.path)
	if err != nil {
		return "", err
	}
	info, err := root.Stat(".")
	if err != nil || !os.SameFile(ws.identity, info) {
		_ = root.Close()
		return "", contract.ErrAccessDenied
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.next++
	handle := contract.EnvironmentHandle(strconv.FormatUint(l.next, 10))
	l.runs[handle] = &allocation{scope: scope, root: root, grants: make(map[contract.EnvironmentGrantRef]*grant)}
	return handle, nil
}

func RelativeFile(prefix, file string) (string, bool) {
	if !fs.ValidPath(file) || strings.Contains(file, "\\") {
		return "", false
	}
	if prefix == "." {
		return file, true
	}
	return strings.CutPrefix(file, prefix+"/")
}

func (l *Local) Grant(ctx context.Context, scope contract.CallScope, prefix string) (contract.EnvironmentGrantRef, error) {
	ctx, cancel := context.WithDeadline(ctx, scope.Run.Deadline)
	defer cancel()
	l.mu.Lock()
	_, _, _, err := l.checkGrantLocked(ctx, scope, prefix)
	l.mu.Unlock()
	if err != nil {
		return "", err
	}
	if err := l.admission.acquire(ctx); err != nil {
		return "", err
	}
	granted := false
	defer func() {
		if !granted {
			l.admission.release()
		}
	}()
	l.mu.Lock()
	defer l.mu.Unlock()
	run, file, identity, err := l.checkGrantLocked(ctx, scope, prefix)
	if err != nil {
		return "", err
	}
	root, err := run.root.OpenRoot(prefix)
	if err != nil {
		return "", err
	}
	info, err := root.Stat(".")
	if err != nil || !os.SameFile(identity, info) {
		_ = root.Close()
		return "", contract.ErrAccessDenied
	}
	l.next++
	ref := contract.EnvironmentGrantRef(strconv.FormatUint(l.next, 10))
	run.grants[ref] = &grant{scope: scope, root: root, file: file, releaseSlot: l.admission.release}
	granted = true
	return ref, nil
}

func (l *Local) checkGrantLocked(ctx context.Context, scope contract.CallScope, prefix string) (*allocation, string, fs.FileInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", nil, err
	}
	run := l.runs[scope.Handle]
	identity, allowed := l.workspaces[scope.Run.Workspace].prefixes[prefix]
	file, valid := RelativeFile(prefix, scope.Path)
	if run == nil || run.scope != scope.Run || scope.CallID == "" || scope.Tool == "" ||
		scope.Limits.MaxScanBytes == 0 || scope.Limits.MaxScanBytes > l.maxScanBytes ||
		scope.Limits.MaxResultBytes == 0 || !allowed || !valid {
		return nil, "", nil, contract.ErrAccessDenied
	}
	for _, g := range run.grants {
		if g.scope.CallID == scope.CallID {
			return nil, "", nil, contract.ErrAccessDenied
		}
	}
	return run, file, identity, nil
}

func (l *Local) OpenRead(ctx context.Context, scope contract.CallScope, ref contract.EnvironmentGrantRef, file string) (io.ReadCloser, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, g := l.findGrant(scope, ref)
	if g == nil || g.reader != nil || scope.Path != file || expired(ctx, scope.Run) {
		return nil, contract.ErrAccessDenied
	}
	info, err := g.root.Stat(g.file)
	if err != nil || !info.Mode().IsRegular() {
		return nil, contract.ErrAccessDenied
	}
	f, err := openNonblocking(g.root, g.file)
	if err != nil {
		return nil, err
	}
	info, err = f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, contract.ErrAccessDenied
	}
	return startRead(ctx, scope, g, f), nil
}

func startRead(ctx context.Context, scope contract.CallScope, g *grant, f *os.File) *readHandle {
	readCtx, cancel := context.WithDeadline(ctx, scope.Run.Deadline)
	r := &readHandle{
		f: f, ctx: readCtx, cancel: cancel, limit: scope.Limits.MaxScanBytes,
		closeFile: sync.OnceValue(f.Close),
	}
	r.stop = context.AfterFunc(readCtx, func() { _ = r.closeFile() })
	g.reader = r
	return r
}

func (l *Local) Revoke(ctx context.Context, scope contract.CallScope, ref contract.EnvironmentGrantRef) (uint64, error) {
	l.mu.Lock()
	run, g := l.findGrant(scope, ref)
	if g == nil || ctx.Err() != nil {
		l.mu.Unlock()
		return 0, contract.ErrAccessDenied
	}
	delete(run.grants, ref)
	l.mu.Unlock()
	return g.close()
}

func (l *Local) Release(ctx context.Context, scope contract.RunScope, handle contract.EnvironmentHandle) error {
	l.mu.Lock()
	run := l.runs[handle]
	if run == nil || run.scope != scope || ctx.Err() != nil {
		l.mu.Unlock()
		return contract.ErrAccessDenied
	}
	delete(l.runs, handle)
	l.mu.Unlock()
	var err error
	for _, g := range run.grants {
		_, closeErr := g.close()
		err = errors.Join(err, closeErr)
	}
	return errors.Join(err, run.root.Close())
}

func (l *Local) findGrant(scope contract.CallScope, ref contract.EnvironmentGrantRef) (*allocation, *grant) {
	run := l.runs[scope.Handle]
	if run == nil || run.scope != scope.Run {
		return nil, nil
	}
	g := run.grants[ref]
	if g == nil || g.scope != scope {
		return nil, nil
	}
	return run, g
}

func expired(ctx context.Context, scope contract.RunScope) bool {
	return ctx.Err() != nil || !time.Now().Before(scope.Deadline)
}

func (g *grant) close() (uint64, error) {
	defer g.releaseSlot()
	scanned := g.scanned.Load()
	if g.reader != nil {
		err := g.reader.Close()
		g.reader.mu.Lock()
		scanned = g.reader.used.Load()
		g.reader.mu.Unlock()
		return scanned, errors.Join(err, g.root.Close())
	}
	return scanned, g.root.Close()
}

type readHandle struct {
	f         *os.File
	ctx       context.Context
	cancel    context.CancelFunc
	stop      func() bool
	closeFile func() error
	limit     uint64
	used      atomic.Uint64
	mu        sync.Mutex
}

func (r *readHandle) Read(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) == 0 {
		return 0, nil
	}
	remaining := r.limit - r.used.Load()
	if remaining == 0 {
		return 0, contract.ErrReadLimit
	}
	n, err := r.f.Read(p[:min(uint64(len(p)), remaining)])
	r.used.Add(uint64(n))
	return n, err
}

func (r *readHandle) Close() error {
	r.stop()
	r.cancel()
	return r.closeFile()
}

func (l *Local) AllowsPrefix(workspace contract.WorkspaceRef, prefix string) bool {
	_, ok := l.workspaces[workspace].prefixes[prefix]
	return ok
}
