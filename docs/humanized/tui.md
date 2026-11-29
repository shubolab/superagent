# SuperAgent 终端

```mermaid
flowchart LR
    Start[启动或新建] --> Blank[空白输入页]
    Blank -->|首次发送| V[当前对话]
    H[历史选择器] -->|选择后打开| V
    V -->|按 Ctrl+S| H
    V -->|按 Ctrl+N| Blank
    R[SDK 运行事件] -->|按会话归属| V
```

| 按键 | 行为 |
| --- | --- |
| `Ctrl+N` 或 `/new` | 新建空白对话，首次发送时保存会话 |
| `Ctrl+S` 或 `/sessions` | 按标题或 ID 搜索历史并打开，保留各自的草稿和滚动位置 |
| `Enter` / `Ctrl+J` | 按当前提示提交或继续 / 在草稿中换行 |
| `PgUp` / `PgDn` | 浏览历史，回到底部时继续跟随流式输出 |
| `Esc` / `Ctrl+D` | 取消当前会话的排队或运行 / 退出终端 |

## 源码参考

- 默认打开空白输入页，首次发送再创建会话。新建和打开历史是两个独立入口。 [OpenCode 启动路由](https://github.com/anomalyco/opencode/blob/dev/packages/tui/src/context/route.tsx) · [OpenCode 会话命令](https://github.com/anomalyco/opencode/blob/dev/packages/tui/src/app.tsx) · [OpenCode 历史选择器](https://github.com/anomalyco/opencode/blob/dev/packages/tui/src/component/dialog-session-list.tsx)
- 输入框和视口独立维护状态，输出默认跟随底部。 [OpenCode 输入组件](https://github.com/anomalyco/opencode/blob/dev/packages/tui/src/component/prompt/index.tsx) · [OpenCode 会话路由](https://github.com/anomalyco/opencode/blob/dev/packages/tui/src/routes/session/index.tsx)
- 用户消息、助手回复和工具事件按原顺序进入同一个消息视口。 [Grok Build 消息视口](https://github.com/xai-org/grok-build/blob/main/crates/codegen/xai-grok-pager/src/scrollback/scrollback_pane.rs)
