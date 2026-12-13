package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	sdk "github.com/shubolab/superagent"
	"github.com/shubolab/superagent/internal/durable"
)

const scanLimit = 1 << 20

type workspaceAssembly struct {
	environment sdk.EnvironmentProvider
	requirement sdk.EnvironmentRequirement
	tools       map[sdk.ToolRef]sdk.LocalToolBinding
}

func configureWorkspace(ctx context.Context, workspace, state string, coding *sdk.CodingConfig) (workspaceAssembly, error) {
	if strings.TrimSpace(workspace) == "" {
		return workspaceAssembly{}, errors.New("需要有效的 -workspace 目录")
	}
	absolute, err := filepath.Abs(workspace)
	if err != nil {
		return workspaceAssembly{}, fmt.Errorf("无效的 -workspace: %w", err)
	}
	root, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return workspaceAssembly{}, fmt.Errorf("无效的 -workspace: %w", err)
	}
	// The runner keeps the original state path as part of its session authority.
	physicalState, err := resolveStatePath(state)
	if err != nil {
		return workspaceAssembly{}, fmt.Errorf("无效的状态目录: %w", err)
	}
	receiptDir := filepath.Join(physicalState, "search-receipts")
	for _, dir := range []string{physicalState, receiptDir, filepath.Join(physicalState, "runs"), filepath.Join(physicalState, "sessions"), filepath.Join(physicalState, "artifacts")} {
		resolved, err := resolveStatePath(dir)
		if err != nil {
			return workspaceAssembly{}, fmt.Errorf("无法核对状态目录: %w", err)
		}
		inside, err := directoriesOverlap(root, resolved)
		if err != nil {
			return workspaceAssembly{}, fmt.Errorf("无法核对工作区和状态目录: %w", err)
		}
		if inside {
			return workspaceAssembly{}, errors.New("工作区与状态目录不能重叠")
		}
	}
	var env sdk.EnvironmentProvider
	var tools map[sdk.ToolRef]sdk.LocalToolBinding
	var workspaceRef sdk.WorkspaceRef = "search-root"
	if coding != nil {
		workspaceRef = "coding-root"
		coding.Root, coding.Workspace = root, workspaceRef
		env, tools, err = sdk.NewCodingWorkspace(*coding)
	} else {
		env, err = sdk.NewLocalReadEnvironment(map[sdk.WorkspaceRef]sdk.WorkspaceConfig{
			workspaceRef: {Root: root, ReadPrefixes: []string{"."}},
		})
		tools = map[sdk.ToolRef]sdk.LocalToolBinding{"search": sdk.NewBoundedFileSearch()}
	}
	if err != nil {
		return workspaceAssembly{}, err
	}
	identity, err := env.(sdk.RecoveryWorkspace).RecoveryWorkspace(ctx, sdk.RunScope{Workspace: workspaceRef})
	if err != nil {
		return workspaceAssembly{}, fmt.Errorf("无法核对工作区身份: %w", err)
	}
	// Keep the logical runner and its legacy text binding. Search pins the actual
	// directory in its own environment reference, which is part of the frozen request.
	key, err := durable.Digest([2]string{root, identity})
	if err != nil {
		return workspaceAssembly{}, err
	}
	requirement := sdk.EnvironmentRequirement{Ref: sdk.EnvironmentRef("search-" + key), Workspace: workspaceRef}
	for name, binding := range tools {
		binding.Tool, err = sdk.NewLocalReceiptTool(receiptDir, binding.Tool)
		if err != nil {
			return workspaceAssembly{}, err
		}
		tools[name] = binding
	}
	return workspaceAssembly{env, requirement, tools}, nil
}

func (s workspaceAssembly) bind(cfg *sdk.MeshConfig, runner *sdk.RunnerConfig, req *sdk.StartRequest) {
	cfg.LocalEnvironments = map[sdk.EnvironmentRef]sdk.EnvironmentProvider{s.requirement.Ref: s.environment}
	cfg.LocalTools = s.tools
	access := make(map[sdk.ToolRef]sdk.ToolPermission)
	for ref, binding := range s.tools {
		access[ref] = sdk.ToolPermission{Environment: s.requirement, ReadPrefix: ".", AllowArtifacts: binding.Spec.NeedsArtifactOutput, AllowWorkspaceWrite: binding.Spec.NeedsWorkspaceWrite}
	}
	runner.AllowedTools = map[sdk.SubjectID]map[sdk.ToolRef]sdk.ToolPermission{terminalSubject: access}
	req.Tools, req.Environment = slices.Sorted(maps.Keys(s.tools)), &s.requirement
}

// A new state directory may be missing. Resolve the deepest existing ancestor
// before checking overlap or creating anything under that path.
func resolveStatePath(path string) (string, error) {
	physical, err := filepath.EvalSymlinks(path)
	if !errors.Is(err, os.ErrNotExist) {
		return physical, err
	}
	parent := filepath.Dir(path)
	if parent == path {
		return "", err
	}
	physical, err = resolveStatePath(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(physical, filepath.Base(path)), nil
}

// Check actual ancestor identities so symlink aliases and case-insensitive paths
// cannot let the search root include its own journal or session store.
func directoriesOverlap(workspace, state string) (bool, error) {
	work, err := os.Stat(workspace)
	if err != nil {
		return false, err
	}
	if !work.IsDir() {
		return false, fmt.Errorf("无效的 -workspace: %s 不是目录", workspace)
	}
	stateInfo, err := os.Stat(state)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if stateInfo != nil {
		if !stateInfo.IsDir() {
			return false, fmt.Errorf("%s 不是状态目录", state)
		}
		contained, err := hasAncestor(workspace, stateInfo)
		if contained || err != nil {
			return contained, err
		}
	}
	return hasAncestor(state, work)
}

func hasAncestor(path string, root os.FileInfo) (bool, error) {
	for {
		info, err := os.Stat(path)
		switch {
		case err == nil:
			if os.SameFile(info, root) {
				return true, nil
			}
		case !errors.Is(err, os.ErrNotExist):
			return false, err
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false, nil
		}
		path = parent
	}
}
