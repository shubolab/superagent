# 参与 SuperAgent

先阅读 [仓库规则](../../AGENTS.md) 和 [架构图解](architecture.md)。修复问题时附上最小复现；新增能力时说明实际使用场景和必要边界。

## 本地开发

使用仓库 `mise.toml` 指定的 Go 版本。当前本地恢复与终端验收支持 macOS 和 Linux。

```sh
mise install
mise exec -- go vet ./...
SUPERAGENT_ANTHROPIC_LIVE=0 SUPERAGENT_ANTHROPIC_EVAL=0 mise exec -- go test -count=1 ./...
SUPERAGENT_ANTHROPIC_LIVE=0 SUPERAGENT_ANTHROPIC_EVAL=0 mise exec -- go test -race -count=1 ./...
```

提交前用 `gofmt` 格式化改动的 Go 文件。行为修改需要覆盖相应的成功或失败边界；文档修改检查命令、链接和能力描述。真实供应商验收需要显式配置，会产生调用费用。

`mise exec -- ./scripts/check.sh` 可运行与 CI 相同的完整门禁；单项检查和草稿发布流程见 [流水线说明](../specs/community-ci-release.md)。

## 提交改动

1. 从 `main` 创建工作分支，保持一次改动围绕一个目标。
2. PR 描述具体问题、修改后的行为和实际验证结果；涉及公共接口或存储格式时说明影响。
3. 面向使用者的说明放在 `docs/humanized/`；契约、参考与验收记录放在 `docs/specs/`。

开发期只维护当前存储格式。格式变更应说明如何处理开发数据；旧格式兼容由明确需求决定。

问题反馈请提供提交或版本、Go 版本、操作系统、脱敏配置、复现步骤和预期结果。安全问题按 [安全说明](security.md) 反馈。
