package sdk

import (
	"context"
	"io"

	"github.com/shubolab/superagent/internal/contract"
	"github.com/shubolab/superagent/internal/environment"
	"github.com/shubolab/superagent/internal/search"
)

type WorkspaceConfig = environment.WorkspaceConfig

// CodingConfig 配置本地编程工具的工作区、审批与执行限制。
type CodingConfig = environment.CodingConfig

// NewCodingWorkspace 为可恢复、支持接管的执行器装配本地编程工具。
func NewCodingWorkspace(cfg CodingConfig) (contract.EnvironmentProvider, map[contract.ToolRef]contract.LocalToolBinding, error) {
	return environment.NewCoding(cfg)
}

// NewLocalReadEnvironment registers host-owned local workspace directory permissions.
func NewLocalReadEnvironment(workspaces map[contract.WorkspaceRef]WorkspaceConfig) (contract.EnvironmentProvider, error) {
	return environment.NewLocal(workspaces)
}

type LocalReadEnvironmentOptions = environment.ReadOptions

// NewLocalReadEnvironmentWithOptions sets shared capacity for all workspaces in the binding.
func NewLocalReadEnvironmentWithOptions(workspaces map[contract.WorkspaceRef]WorkspaceConfig, options LocalReadEnvironmentOptions) (contract.EnvironmentProvider, error) {
	return environment.NewLocalWithOptions(workspaces, options)
}

type SearchReport = search.Report
type SearchMatch = search.Match

// NewBoundedFileSearch returns the built-in read-only single-file literal search tool.
func NewBoundedFileSearch() contract.LocalToolBinding {
	return search.New()
}

// OpenToolFile uses the workspace permission carried with an admitted tool invocation.
func OpenToolFile(ctx context.Context, req contract.ToolRequest, path string) (io.ReadCloser, error) {
	return contract.OpenToolFile(ctx, req, path)
}
