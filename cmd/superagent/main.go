package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	sdk "github.com/shubolab/superagent"
	"github.com/shubolab/superagent/internal/durable"
	files "github.com/shubolab/superagent/internal/session"
	"github.com/shubolab/superagent/internal/tui"
)

const terminalSubject sdk.SubjectID = "terminal"
const localRunner sdk.RunnerRef = "local"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	return runCommand(ctx, args, launch)
}

type terminalAssembly struct {
	mesh     sdk.MeshConfig
	terminal tui.Config
}

func runCommand(ctx context.Context, args []string, start func(context.Context, terminalAssembly) error) error {
	flags := flag.NewFlagSet("superagent", flag.ContinueOnError)
	defaultModel := os.Getenv("ANTHROPIC_MODEL")
	if defaultModel == "" {
		defaultModel = os.Getenv("ANTHROPIC_DEFAULT_SONNET_MODEL")
	}
	model := flags.String("model", defaultModel, "Anthropic model ID")
	discardThinking := flags.Bool("discard-thinking", false, "discard thinking blocks for a compatible gateway")
	state := flags.String("state-dir", "", "local state directory")
	workspace := flags.String("workspace", "", "explicit read-only root for file search")
	parallel := flags.Int("parallel", 1, "concurrent session Runs (1 or 2)")
	sessionID := flags.String("session", "", "open an existing session ID")
	sessionA := flags.String("session-a", "", "explicit first session ID")
	sessionB := flags.String("session-b", "", "explicit second session ID")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || (*parallel != 1 && *parallel != 2) || strings.TrimSpace(*model) == "" {
		return errors.New("需要 Anthropic 模型 ID 和 1 或 2 个并发名额")
	}
	if (*sessionID != "" && (*sessionA != "" || *sessionB != "")) || (*sessionA != "" && *sessionA == *sessionB) {
		return errors.New("指定的会话 ID 冲突")
	}
	var sessions []sdk.SessionID
	for _, id := range []string{*sessionID, *sessionA, *sessionB} {
		if id == "" {
			continue
		}
		if strings.TrimSpace(id) == "" {
			return errors.New("会话 ID 不能为空白")
		}
		sessions = append(sessions, sdk.SessionID(id))
	}
	directory := *state
	if directory == "" {
		configDir, err := os.UserConfigDir()
		if err != nil {
			return err
		}
		directory = filepath.Join(configDir, "superagent")
	}
	directory, err := filepath.Abs(directory)
	if err != nil {
		return err
	}
	searchEnabled := false
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "workspace" {
			searchEnabled = true
		}
	})
	var search searchAssembly
	if searchEnabled {
		search, err = configureSearch(ctx, *workspace, directory, *parallel)
		if err != nil {
			return err
		}
	}
	credential := os.Getenv("ANTHROPIC_API_KEY")
	auth := sdk.AnthropicAuthAPIKey
	if token := os.Getenv("ANTHROPIC_AUTH_TOKEN"); token != "" {
		credential, auth = token, sdk.AnthropicAuthBearer
	}
	if credential == "" {
		return errors.New("需要 ANTHROPIC_API_KEY 或 ANTHROPIC_AUTH_TOKEN")
	}
	endpoint := os.Getenv("ANTHROPIC_BASE_URL")
	binding, err := durable.Digest(struct {
		Model           string
		Endpoint        string
		Authentication  sdk.AnthropicAuthentication
		DiscardThinking bool
	}{*model, endpoint, auth, *discardThinking})
	if err != nil {
		return err
	}
	bindings, err := sdk.NewModelBindings(ctx, sdk.ModelFactoryConfig{
		Providers: map[sdk.ProviderRef]sdk.ProviderConfig{"anthropic": {
			Adapter: "messages", Endpoint: endpoint, CredentialRef: "environment",
		}},
		Models: map[sdk.ModelRef]sdk.ModelBindingConfig{"chat": {Provider: "anthropic", ModelID: *model}},
		Adapters: map[string]sdk.ModelAdapter{"messages": sdk.NewAnthropicMessagesAdapterWithOptions(sdk.AnthropicMessagesOptions{
			Authentication: auth, MaxOutputTokens: 4096, DiscardThinking: *discardThinking,
		})},
	}, environmentCredential(credential))
	if err != nil {
		return err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = bindings.Close(ctx)
	}()
	budget := sdk.Budget{
		Timeout: pointer(2 * time.Minute), MaxModelRequests: pointer(uint64(4)),
		MaxModelInputBytes: pointer(uint64(256 << 10)), MaxOutputBytes: pointer(uint64(64 << 10)),
	}
	runner := sdk.RunnerConfig{
		AllowedModels: map[sdk.SubjectID][]sdk.ModelRef{terminalSubject: {"chat"}},
		DefaultBudget: budget, BudgetCaps: budget, ObserveBufferBytes: 256 << 10, ResultRetention: 5 * time.Minute,
		Recovery:   &sdk.RecoveryConfig{Directory: filepath.Join(directory, "runs"), BindingVersion: "terminal-v1-" + binding, ReconcileTimeout: time.Second},
		Scheduling: &sdk.SessionSchedulingConfig{MaxActiveRuns: *parallel, MaxQueuedRuns: 2, MaxQueueWait: 30 * time.Second},
	}
	cfg := sdk.MeshConfig{
		LocalModels:   bindings.LocalModels(),
		ResolveCaller: func(context.Context) (sdk.SubjectID, error) { return terminalSubject, nil },
	}
	request := sdk.StartRequest{Model: "chat"}
	if searchEnabled {
		search.bind(&cfg, &runner, &request)
	}
	cfg.LocalRunners = map[sdk.RunnerRef]sdk.RunnerConfig{localRunner: runner}
	store := files.Files{Directory: filepath.Join(directory, "sessions")}
	return start(ctx, terminalAssembly{mesh: cfg, terminal: tui.Config{
		Sessions: sessions,
		ListSessions: func(ctx context.Context) ([]files.Summary, error) {
			return store.List(ctx, terminalSubject, localRunner)
		},
		Store:     sdk.SessionConfig{Directory: store.Directory, MaxTurns: 512, MaxHistoryBytes: 128 << 10},
		Request:   request,
		ModelID:   *model,
		Workspace: *workspace,
	}})
}

func launch(ctx context.Context, assembly terminalAssembly) error {
	mesh, err := sdk.NewMesh(assembly.mesh)
	if err != nil {
		return err
	}
	client, err := sdk.NewClient(mesh, localRunner)
	if err != nil {
		return err
	}
	assembly.terminal.Client = client
	return tui.Run(ctx, os.Stdin, os.Stdout, assembly.terminal)
}

type environmentCredential string

func (c environmentCredential) Resolve(context.Context, string) (string, error) {
	return string(c), nil
}

func pointer[T any](value T) *T { return &value }
