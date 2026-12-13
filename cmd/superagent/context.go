package main

import (
	"context"
	"path/filepath"

	sdk "github.com/shubolab/superagent"
)

const contextSafetyMargin = 1024
const byteEstimateVersion = "anthropic-request-bytes-v1"

func contextProfile(window uint64) sdk.AnthropicInputProfile {
	return sdk.AnthropicInputProfile{
		Limits: sdk.ModelContextLimits{WindowTokens: window},
		Kind:   sdk.MeasurementEstimated, Version: byteEstimateVersion,
		// 直接按编码后的请求字节保守估算，兼容没有计数接口的网关。
		CountTokens: func(ctx context.Context, body []byte) (uint64, error) {
			return uint64(len(body)), ctx.Err()
		},
	}
}

func enableCompaction(directory string, cfg *sdk.MeshConfig, runner *sdk.RunnerConfig, req *sdk.StartRequest, maxTokens uint64, compactPercent int) error {
	const source sdk.ToolRef = "original_context"
	binding := sdk.NewContextSourceTool()
	var err error
	binding.Tool, err = sdk.NewLocalReceiptTool(filepath.Join(directory, "search-receipts"), binding.Tool)
	if err != nil {
		return err
	}
	if cfg.LocalTools == nil {
		cfg.LocalTools = make(map[sdk.ToolRef]sdk.LocalToolBinding)
	}
	if runner.AllowedTools == nil {
		runner.AllowedTools = make(map[sdk.SubjectID]map[sdk.ToolRef]sdk.ToolPermission)
	}
	if runner.AllowedTools[terminalSubject] == nil {
		runner.AllowedTools[terminalSubject] = make(map[sdk.ToolRef]sdk.ToolPermission)
	}
	if runner.ContextPolicies == nil {
		runner.ContextPolicies = make(map[sdk.ModelRef]sdk.ModelContextPolicy)
	}
	cfg.LocalTools[source] = binding
	runner.AllowedTools[terminalSubject][source] = sdk.ToolPermission{}
	req.Tools = append(req.Tools, source)
	runner.ContextPolicies[req.Model] = sdk.ModelContextPolicy{
		MaxOutputTokens: maxTokens, SafetyMarginTokens: contextSafetyMargin, CalibratedEstimateVersion: byteEstimateVersion,
		Compaction: &sdk.ContextCompactionPolicy{
			TriggerRatio: float64(compactPercent) / 100, TargetRatio: float64(compactPercent) * .75 / 100, KeepRecentTokens: 4096,
			SummaryMaxTokens: min(maxTokens, 1024), SummaryMaxBytes: 4096, MinSavedTokens: 256,
			MaxCompactionsPerRun: 3, SourcePageBytes: 4096, SourceTool: source,
		},
	}
	return nil
}
