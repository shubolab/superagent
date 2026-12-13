package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	sdk "github.com/shubolab/superagent"
	"github.com/shubolab/superagent/internal/anthropic"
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
	configDir, configErr := os.UserConfigDir()
	var defaultConfig string
	if configDir != "" {
		defaultConfig = filepath.Join(configDir, "superagent", "config.yaml")
	}
	configPath := flags.String("config", defaultConfig, "使用指定的用户配置文件")
	showConfig := flags.Bool("show-config", false, "打印生效配置后退出，隐藏凭据及网关路径")
	model := flags.String("model", "", "模型 ID")
	endpoint := flags.String("base-url", "", "Anthropic 兼容网关地址")
	effort := flags.String("effort", "", "推理强度 low、medium、high、xhigh 或 max，需模型支持")
	language := flags.String("language", "", "默认回复语言，如 中文")
	theme := flags.String("theme", "auto", "终端配色 auto、light、dark 或 none")
	mode := flags.String("permission-mode", "manual", "编程模式默认审批 manual、accept_edits 或 plan")
	maxTokens := flags.Uint64("max-output-tokens", 4096, "单次模型回复的 token 上限")
	compact := flags.Int("compact-percent", 80, "可用输入达到该百分比时压缩，范围 1 到 99")
	retries := flags.Int("model-retries", 0, "模型明确限流或过载时最多额外重试次数，范围 0 到 9")
	discardThinking := flags.Bool("discard-thinking", false, "仅在兼容网关上省略工具轮次的思考块")
	state := flags.String("state-dir", "", "本地状态目录")
	workspace := flags.String("workspace", "", "显式工作区，默认仅允许搜索")
	coding := flags.Bool("coding", false, "启用编程工具，默认手动审批，Shift+Tab 切换模式，仅用于受信任的工作区")
	bypass := flags.Bool("dangerously-skip-permissions", false, "首个会话启用 Bypass，文件修改和命令无需审批，无沙箱，仅用于可信项目")
	commandTimeout := flags.Duration("command-timeout", 2*time.Minute, "单次命令超时")
	window := flags.Uint64("context-tokens", 0, "上下文窗口，覆盖编程模式 config.yaml 中的 context_tokens，默认 128000，0 关闭压缩")
	timeout := flags.Duration("timeout", 2*time.Minute, "每轮超时，编程模式默认 15m")
	modelRequests := flags.Uint64("model-requests", 4, "每轮模型请求上限，编程模式默认 32")
	toolRequests := flags.Uint64("tool-requests", 2, "每轮工具请求上限，编程模式默认 64")
	scanBytes := flags.Uint64("scan-bytes", scanLimit, "每轮文件扫描字节上限，编程模式默认 64 MiB")
	inputBytes := flags.Uint64("input-bytes", 256<<10, "每轮累计模型输入上限，编程模式默认 16 MiB")
	outputBytes := flags.Uint64("output-bytes", 64<<10, "每轮累计输出上限，编程模式默认 1 MiB")
	historyBytes := flags.Uint64("history-bytes", 128<<10, "模型历史窗口字节上限，编程模式默认 2 MiB")
	parallel := flags.Int("parallel", 1, "可并行运行的会话数，须为正整数")
	var sessionIDs []string
	flags.Func("session", "打开会话 ID，可重复指定", func(id string) error {
		sessionIDs = append(sessionIDs, id)
		return nil
	})
	sessionA := flags.String("session-a", "", "指定第一个会话 ID")
	sessionB := flags.String("session-b", "", "指定第二个会话 ID")
	if err := flags.Parse(args); err != nil {
		return err
	}
	explicit := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	if !explicit["model"] && os.Getenv("ANTHROPIC_MODEL") != "" {
		*model, explicit["model"] = os.Getenv("ANTHROPIC_MODEL"), true
	}
	if !explicit["base-url"] && os.Getenv("ANTHROPIC_BASE_URL") != "" {
		*endpoint, explicit["base-url"] = os.Getenv("ANTHROPIC_BASE_URL"), true
	}
	if err := applyConfig(flags, *configPath, explicit, *coding); err != nil {
		return err
	}
	if !explicit["model"] {
		*model = os.Getenv("ANTHROPIC_DEFAULT_SONNET_MODEL")
	}
	if !anthropic.ValidEffort(*effort) {
		return errors.New("effort 只支持 low、medium、high、xhigh 或 max")
	}
	if flags.NArg() != 0 {
		return errors.New("不支持位置参数")
	}
	if !*showConfig && strings.TrimSpace(*model) == "" {
		return errors.New("需要用 -model、ANTHROPIC_MODEL 或配置文件中的 model 指定模型")
	}
	if *parallel < 1 {
		return errors.New("parallel 必须为正整数")
	}
	if *endpoint != "" {
		u, err := url.Parse(*endpoint)
		if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			return errors.New("base_url 需要 HTTP 或 HTTPS 地址，不能包含凭据、查询参数或片段")
		}
	}
	if *mode != "manual" && *mode != "accept_edits" && *mode != "plan" {
		return errors.New("permission_mode 只支持 manual、accept_edits 或 plan。Bypass 需在终端显式开启")
	}
	if *theme != "auto" && *theme != "light" && *theme != "dark" && *theme != "none" {
		return errors.New("theme 只支持 auto、light、dark 或 none")
	}
	if *retries < 0 || *retries > 9 {
		return errors.New("model_retries 必须为 0 到 9")
	}
	if *compact < 1 || *compact > 99 {
		return errors.New("compact_percent 必须为 1 到 99")
	}
	if len(sessionIDs) > 0 && (*sessionA != "" || *sessionB != "") {
		return errors.New("指定的会话 ID 冲突")
	}
	for _, id := range []string{*sessionA, *sessionB} {
		if id != "" {
			sessionIDs = append(sessionIDs, id)
		}
	}
	var sessions []sdk.SessionID
	seen := make(map[string]bool)
	for _, id := range sessionIDs {
		if seen[id] {
			return errors.New("指定的会话 ID 冲突")
		}
		seen[id] = true
		if strings.TrimSpace(id) == "" {
			return errors.New("会话 ID 不能为空白")
		}
		sessions = append(sessions, sdk.SessionID(id))
	}
	directory := *state
	if directory == "" {
		if configErr != nil {
			return configErr
		}
		directory = filepath.Join(configDir, "superagent")
	}
	directory, err := filepath.Abs(directory)
	if err != nil {
		return err
	}
	if *bypass && !*coding {
		return errors.New("--dangerously-skip-permissions 需要 -coding 和明确的 -workspace")
	}
	var approvals chan tui.Approval
	var codingOptions *sdk.CodingConfig
	if *coding {
		if !explicit["workspace"] && !*showConfig {
			return errors.New("-coding 需要明确指定 -workspace")
		}
		approvals = make(chan tui.Approval)
		codingOptions = codingConfig(ctx, *commandTimeout, approvals)
		if !explicit["timeout"] {
			*timeout = 15 * time.Minute
		}
		if !explicit["model-requests"] {
			*modelRequests = 32
		}
		if !explicit["tool-requests"] {
			*toolRequests = 64
		}
		if !explicit["scan-bytes"] {
			*scanBytes = 64 << 20
		}
		if !explicit["input-bytes"] {
			*inputBytes = 16 << 20
		}
		if !explicit["output-bytes"] {
			*outputBytes = 1 << 20
		}
		if !explicit["history-bytes"] {
			*historyBytes = 2 << 20
		}
		if !explicit["context-tokens"] {
			*window = 128000
		}
	}
	if *window != 0 && *window < 16384 {
		return fmt.Errorf("%s 的 context_tokens 或 -context-tokens 必须为 0 或至少 16384", *configPath)
	}
	if *maxTokens == 0 || (*window > 0 && *maxTokens >= *window-contextSafetyMargin) {
		return errors.New("max_output_tokens 必须为正，且上下文需在预留输出和 1024 token 余量后仍有可用输入")
	}
	if *timeout <= 0 || *commandTimeout <= 0 || *modelRequests == 0 || *inputBytes == 0 || *outputBytes == 0 {
		return errors.New("timeout、command_timeout、model_requests、input_bytes 和 output_bytes 必须为正")
	}
	if *historyBytes < 2 || *historyBytes > durable.MaxRecordBytes {
		return fmt.Errorf("history_bytes 必须在 2 到 %d 之间", durable.MaxRecordBytes)
	}
	settings := settingsYAML(flags, *coding, explicit["workspace"] || *coding)
	if *showConfig {
		fmt.Printf("# %q\n%s\n", *configPath, settings)
		return nil
	}
	var work workspaceAssembly
	if explicit["workspace"] {
		work, err = configureWorkspace(ctx, *workspace, directory, codingOptions)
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
	var commandLimit time.Duration
	if *coding {
		commandLimit = *commandTimeout
	}
	var profiles map[string]sdk.AnthropicInputProfile
	if *window > 0 {
		profiles = map[string]sdk.AnthropicInputProfile{*model: contextProfile(*window)}
	}
	binding, err := durable.Digest(struct {
		Model           string
		Endpoint        string
		Authentication  sdk.AnthropicAuthentication
		DiscardThinking bool
		Coding          bool          `json:",omitempty"`
		Window          uint64        `json:",omitempty"`
		CommandTimeout  time.Duration `json:",omitempty"`
		Effort          string
		MaxTokens       uint64
		CompactPercent  int
		Language        string
		ModelRetries    int
	}{*model, *endpoint, auth, *discardThinking, *coding, *window, commandLimit, *effort, *maxTokens, *compact, *language, *retries})
	if err != nil {
		return err
	}
	bindings, err := sdk.NewModelBindings(ctx, sdk.ModelFactoryConfig{
		Providers: map[sdk.ProviderRef]sdk.ProviderConfig{"anthropic": {
			Adapter: "messages", Endpoint: *endpoint, CredentialRef: "environment",
		}},
		Models: map[sdk.ModelRef]sdk.ModelBindingConfig{"chat": {Provider: "anthropic", ModelID: *model}},
		Adapters: map[string]sdk.ModelAdapter{"messages": sdk.NewAnthropicMessagesAdapterWithOptions(sdk.AnthropicMessagesOptions{
			Authentication: auth, MaxOutputTokens: *maxTokens, Effort: *effort, DiscardThinking: *discardThinking, InputProfiles: profiles,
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
		Timeout: timeout, MaxModelRequests: modelRequests, MaxModelInputBytes: inputBytes, MaxOutputBytes: outputBytes,
	}
	if *window > 0 || explicit["workspace"] {
		budget.MaxToolRequests = toolRequests
	}
	if explicit["workspace"] {
		budget.MaxToolScanBytes = scanBytes
	}
	if *coding {
		budget.MaxToolRawOutputBytes = pointer(uint64(16 << 20))
	}
	runner := sdk.RunnerConfig{
		AllowedModels: map[sdk.SubjectID][]sdk.ModelRef{terminalSubject: {"chat"}},
		DefaultBudget: budget, BudgetCaps: budget, ObserveBufferBytes: 256 << 10, ResultRetention: 5 * time.Minute,
		Recovery:   &sdk.RecoveryConfig{Directory: filepath.Join(directory, "runs"), BindingVersion: "terminal-v1-" + binding, ReconcileTimeout: time.Second},
		Scheduling: &sdk.SessionSchedulingConfig{MaxActiveRuns: *parallel, MaxQueuedRuns: max(2, *parallel), MaxQueueWait: 30 * time.Second},
	}
	if *retries > 0 {
		runner.ModelRetry = &sdk.ModelRetryPolicy{
			MaxAttempts: uint32(1 + *retries), InitialBackoff: time.Second, MaxBackoff: 8 * time.Second,
		}
	}
	cfg := sdk.MeshConfig{
		LocalModels:   bindings.LocalModels(),
		ResolveCaller: func(context.Context) (sdk.SubjectID, error) { return terminalSubject, nil },
	}
	request := sdk.StartRequest{Model: "chat"}
	if explicit["workspace"] {
		work.bind(&cfg, &runner, &request)
	}
	var mentionRoot *os.Root
	if *coding {
		mentionRoot, err = os.OpenRoot(codingOptions.Root)
		if err != nil {
			return err
		}
		defer mentionRoot.Close()
		cfg.LocalModels["terminal-shell"] = shellCommand{}
		runner.AllowedModels[terminalSubject] = append(runner.AllowedModels[terminalSubject], "terminal-shell")
		if err = enableCoding(directory, &cfg, &runner, &request); err != nil {
			return err
		}
		defer cfg.LocalArtifacts.Close()
	}
	if *language != "" {
		request.Instruction = strings.TrimSpace(request.Instruction + "\n默认使用" + *language + "回复，用户另有要求时遵循用户的要求。")
	}
	if *window > 0 {
		if err = enableCompaction(directory, &cfg, &runner, &request, *maxTokens, *compact); err != nil {
			return err
		}
	}
	cfg.LocalRunners = map[sdk.RunnerRef]sdk.RunnerConfig{localRunner: runner}
	store := files.Files{Directory: filepath.Join(directory, "sessions")}
	return start(ctx, terminalAssembly{mesh: cfg, terminal: tui.Config{
		Sessions: sessions, Approvals: approvals, Bypass: *bypass,
		PermissionMode: *mode, Theme: *theme, ConfigPath: *configPath, Settings: settings,
		ListSessions: func(ctx context.Context) ([]files.Summary, error) {
			return store.List(ctx, terminalSubject, localRunner)
		},
		Store:         sdk.SessionConfig{Directory: store.Directory, MaxTurns: 512, MaxHistoryBytes: *historyBytes},
		Request:       request,
		ModelID:       *model,
		ContextTokens: *window,
		MentionRoot:   mentionRoot,
		Workspace:     *workspace,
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
