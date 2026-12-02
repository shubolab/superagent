package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	agent "github.com/shubolab/superagent"
	"github.com/shubolab/superagent/examples/internal/demo"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ctx = demo.WithCaller(ctx, demo.Subject)
	root, err := os.MkdirTemp("", "superagent-tools-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)
	if err := os.Mkdir(filepath.Join(root, "docs"), 0700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(root, "docs", "health.txt"), []byte("status=ready\n"), 0600); err != nil {
		return err
	}
	environment, err := agent.NewLocalReadEnvironment(map[agent.WorkspaceRef]agent.WorkspaceConfig{
		"fixture": {Root: root, ReadPrefixes: []string{"docs"}},
	})
	if err != nil {
		return err
	}
	var modelCalls, toolCalls atomic.Uint64
	model := demo.ModelFunc(func(ctx context.Context, req agent.ModelRequest) (agent.ModelStream, error) {
		modelCalls.Add(1)
		if req.Step == 1 {
			calls := []agent.ModelToolCall{{CallID: "first", Tool: "search", Arguments: json.RawMessage(`{"path":"docs/health.txt","query":"status"}`)}}
			if req.RunID == "budget-demo" {
				second := calls[0]
				second.CallID = "second"
				calls = append(calls, second)
			}
			return demo.Reply(ctx, agent.ModelReply{Finish: agent.ModelFinishToolCalls, ToolCalls: calls}), nil
		}
		tool := req.Messages[len(req.Messages)-1].Tool
		if tool == nil || tool.Result.Completion == nil || tool.Result.Completion.Outcome != agent.ToolSucceeded {
			return nil, errors.New("expected a successful search receipt")
		}
		var report agent.SearchReport
		if err := json.Unmarshal([]byte(tool.Result.Completion.Content), &report); err != nil {
			return nil, err
		}
		if report.Coverage != "complete" || report.ScannedBytes != 13 || len(report.Matches) != 1 {
			return nil, fmt.Errorf("unexpected search report: %+v", report)
		}
		answer := report.Matches[0].Preview
		return demo.Reply(ctx, agent.ModelReply{Finish: agent.ModelFinishStop, Text: answer}), nil
	})
	cfg := demo.Config(model)
	work := agent.EnvironmentRequirement{Ref: "files", Workspace: "fixture"}
	runner := cfg.LocalRunners["local"]
	runner.AllowedModels["guest"] = []agent.ModelRef{"offline"}
	runner.AllowedTools = map[agent.SubjectID]map[agent.ToolRef]agent.ToolPermission{
		demo.Subject: {"search": {Environment: work, ReadPrefix: "docs"}},
	}
	cfg.LocalRunners["local"] = runner
	binding := agent.NewBoundedFileSearch()
	binding.Tool = countedTool{Tool: binding.Tool, calls: &toolCalls}
	cfg.LocalTools = map[agent.ToolRef]agent.LocalToolBinding{"search": binding}
	cfg.LocalEnvironments = map[agent.EnvironmentRef]agent.EnvironmentProvider{"files": environment}
	client, err := demo.Client(cfg)
	if err != nil {
		return err
	}
	req := agent.StartRequest{
		ID: "authorized-demo", Model: "offline", Input: agent.UserMessage{Text: "Read the service status."},
		Tools: []agent.ToolRef{"search"}, Environment: &work,
	}
	// The host grants search only to developer. A selected tool alone grants nothing.
	_, err = client.Start(demo.WithCaller(ctx, "guest"), req)
	if !errors.Is(err, agent.ErrAccessDenied) || modelCalls.Load() != 0 || toolCalls.Load() != 0 {
		return fmt.Errorf("guest should be rejected before dispatch: %v", err)
	}
	fmt.Println("guest: access denied; model_calls=0 tool_calls=0")
	run, err := client.Start(ctx, req)
	if err != nil {
		return err
	}
	result, err := run.Wait(ctx)
	if err != nil {
		return err
	}
	if result.Outcome != agent.Succeeded || result.Answer == nil || result.Answer.Text != "status=ready" || toolCalls.Load() != 1 {
		return fmt.Errorf("unexpected authorized result: %+v", result)
	}
	fmt.Printf("developer: %s answer=%q tool_calls=1 scanned_bytes=13\n", result.Outcome, result.Answer.Text)
	// The host's cap allows one tool request. The model now asks for two.
	req.ID = "budget-demo"
	req.Budget.MaxToolRequests = demo.Ptr(uint64(1))
	run, err = client.Start(ctx, req)
	if err != nil {
		return err
	}
	result, err = run.Wait(ctx)
	if err != nil {
		return err
	}
	if result.Outcome != agent.BudgetExceeded || result.Stop == nil ||
		result.Stop.Code != agent.StopToolRequestLimit || toolCalls.Load() != 2 {
		return fmt.Errorf("unexpected budget result: %+v", result)
	}
	fmt.Printf("budget: %s stop=%s dispatched=1 requested=2\n", result.Outcome, result.Stop.Code)
	return nil
}

type countedTool struct {
	agent.Tool
	calls *atomic.Uint64
}

func (t countedTool) Invoke(ctx context.Context, req agent.ToolRequest) (agent.ToolResult, error) {
	t.calls.Add(1)
	return t.Tool.Invoke(ctx, req)
}
