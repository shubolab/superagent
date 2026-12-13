# SuperAgent 终端配置

只写要改的值。文件采用单层 YAML，保存后重启生效。
例如，给支持 500K 窗口的模型预留 8192 个输出 token，并让四段会话可以同时工作。

```yaml
context_tokens: 500000
max_output_tokens: 8192
parallel: 4
```

| 系统 | 默认位置 |
| --- | --- |
| macOS | `~/Library/Application Support/superagent/config.yaml` |
| Linux | `$XDG_CONFIG_HOME/superagent/config.yaml`，未设置时为 `~/.config/superagent/config.yaml` |

在终端输入 `/config` 查看文件路径、当前会话权限和生效值。按 `Esc` 返回。
也可在 Shell 执行以下命令。预览无需密钥，不连接模型，只展示网关的协议、主机和端口。

```sh
superagent -coding -show-config
superagent -config ~/work.yaml -coding -show-config
superagent -coding -workspace . -command-timeout 5m
```

`-config` 选择一份文件，替换默认文件。项目内的同名文件不会自动加载。
`-state-dir` 只影响本地记录。配置项改用连字符就是对应的命令行参数，例如 `max_output_tokens` 对应 `-max-output-tokens`。
显式参数优先，其次是 `ANTHROPIC_MODEL` 和 `ANTHROPIC_BASE_URL`，然后是文件。模型仍未指定时，读取 `ANTHROPIC_DEFAULT_SONNET_MODEL`。
凭据通过 `ANTHROPIC_AUTH_TOKEN` 或 `ANTHROPIC_API_KEY` 提供。只使用你信任的配置文件和网关。

## 模型与交互

| 配置项 | 默认值 | 作用 |
| --- | --- | --- |
| `model` | 环境提供 | 模型 ID 或网关别名 |
| `base_url` | Anthropic API | 兼容网关的基础地址，程序会追加 `/v1/messages` |
| `effort` | 由模型决定 | 支持时可选 `low`、`medium`、`high`、`xhigh`、`max`。未设置时不发送该字段 |
| `language` | 随对话 | 默认回复语言，如 `中文`。用户可在问题中另行指定 |
| `theme` | `auto` | 可选 `light`、`dark`、`none`。浅色和深色沿用终端背景。`NO_COLOR` 或 `TERM=dumb` 优先关闭着色 |
| `permission_mode` | `manual` | 编程会话的初始模式。`accept_edits` 自动接受文件修改，命令仍需审批。`plan` 只读 |
| `parallel` | 1 | 同时运行的独立会话数，取正整数。超额时[按顺序等待](tui.md#并行会话)，同一会话内串行执行 |
| `discard_thinking` | `false` | 只在明确兼容的网关上设为 `true`，省略工具轮次的思考块回传 |

新开会话会使用初始权限，切回已打开的会话保留其当前模式。
免审批仍需[显式开启 Bypass](tui.md#bypass-免审批)。文件不接受密钥、免审批授权或自动执行的命令。

## 上下文与执行预算

表中给出编程模式的默认值。时间带单位，字节数用十进制整数。

| 配置项 | 默认值 | 作用 |
| --- | --- | --- |
| `context_tokens` | 128000 | 设为 0 关闭自动压缩，其他值至少 16384。按请求字节保守估算 |
| `max_output_tokens` | 4096 | 单次回复上限。启用压缩时窗口还会预留 1024 token 余量 |
| `compact_percent` | 80 | 可用输入的压缩触发百分比，取 1 到 99。目标为触发点的四分之三 |
| `timeout` | `15m` | 一轮运行总时限 |
| `command_timeout` | `2m` | 一条本机命令的时限 |
| `model_retries` | 0 | 模型开始输出前明确限流或过载时的额外重试次数，取 0 到 9。等待从 1 秒开始倍增，最多 8 秒 |
| `model_requests` | 32 | 本轮模型请求总数，包含重试与压缩摘要 |
| `tool_requests` | 64 | 本轮工具调用总数 |
| `history_bytes` | 2097152 | 组装历史对话时的字节上限 |
| `input_bytes` | 16777216 | 本轮累计模型输入字节上限 |
| `output_bytes` | 1048576 | 本轮模型与工具共享的输出字节预算 |
| `scan_bytes` | 67108864 | 本轮文件扫描字节预算 |

文件中的 `context_tokens`、`command_timeout` 和 `permission_mode` 只在编程模式读取。
恢复未结束的运行时，应继续使用原来的模型、网关、指令和执行策略。完整历史独立保存。

## 从 Claude Code 迁移

对照 [Claude Code 配置项](https://code.claude.com/docs/en/settings-reference)、[权限模式](https://code.claude.com/docs/en/permission-modes)和[环境变量](https://code.claude.com/docs/en/env-vars)，常见需求可按下表设置。
SuperAgent 直接读取自己的 YAML，无需导入 Claude Code 的配置。

| Claude Code | SuperAgent |
| --- | --- |
| `model`、`language`、`theme` | 同名字段，取值见上表 |
| `effortLevel` | `effort`，通过 [Messages API](https://platform.claude.com/docs/en/build-with-claude/effort) 发送。具体档位取决于模型和网关 |
| `permissions.defaultMode` | `permission_mode`，手动、自动接受文件修改、只读计划三种起始模式 |
| `CLAUDE_CODE_MAX_OUTPUT_TOKENS` | `max_output_tokens` |
| `CLAUDE_AUTOCOMPACT_PCT_OVERRIDE` | `compact_percent`。计算基准见[压缩策略](context-compaction.md) |
| `BASH_DEFAULT_TIMEOUT_MS` | `command_timeout`，例如 120000 毫秒写成 `2m` |

Claude Code 的项目权限规则、Hooks 和 MCP 配置不会自动执行。SuperAgent 的单次或会话授权仍在[审批框](tui.md#审批与权限)内完成。
