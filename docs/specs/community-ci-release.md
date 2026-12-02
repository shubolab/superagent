# 社区 CI 与标签发布

```mermaid
flowchart LR
  PR[PR / 分支 push] --> CI[Linux + macOS 质量门禁]
  Tag[显式推送 vMAJOR.MINOR.PATCH 标签] --> CI
  CI -->|标签且全部通过| Build[交叉构建 4 个二进制 + SHA256SUMS]
  Build --> Verify[上传产物并校验 SHA256]
  Verify --> Draft[草稿 Release]
  Draft --> Review[维护者审查后手动发布]
```

- `mise.toml` 的 `[tools].go` 是唯一工具链版本源；`go.mod` 声明最低 Go 版本。脚本检查实际版本，`GOTOOLCHAIN=local` 禁止隐式切换。
- `ci.yml` 在 `ubuntu-24.04`、`macos-15` 各运行 gofmt、`go vet ./...`、普通和 race 全量测试。`./...` 自动纳入主模块新增包；独立的 `tests/consumer` 模块由 `scripts/check-consumer.sh` 分别执行 vet、普通和 race，避免嵌套模块被漏过。gofmt 检查全部 Git 跟踪的 Go 文件。
- CI 与脚本均强制 `SUPERAGENT_ANTHROPIC_LIVE=0`、`SUPERAGENT_ANTHROPIC_EVAL=0`。测试不传供应商密钥，不过滤或重试失败用例。
- `cmd/soak`、`cmd/modelcheck` 的离线组合、资源收尾和 HTTP/SSE 回环测试随主模块进入普通/race 门禁。模型探测测试中的 `-live` 只连接 `httptest` 回环；CI 不执行线上能力探测，也不把本地回环结果当作供应商兼容结论。
- Actions 固定提交；工作流默认仅 `contents: read`，checkout 不保留凭据。只有下载产物并创建草稿的 job 有 `contents: write`，不检出或执行仓库代码。
- 同一工作流、同一 ref 的新运行取消旧运行。Release 等待两个系统的全部检查通过；分支与 PR 不触发 Release。

本地使用仓库声明的 Go 版本与 C 编译器（race 需要）：

```sh
mise install
mise exec -- ./scripts/check.sh
# 可单独执行 fmt、vet、test、race
mise exec -- ./scripts/check.sh race
```

发布只接受无前导零的稳定版本标签 `vMAJOR.MINOR.PATCH`；workflow 的 tag glob 是预筛选，构建脚本再严格校验。不会创建标签，也没有手动或定时发布入口。

```sh
# 仅本地构建，不创建标签或联系 GitHub；输出目录必须尚不存在。
mise exec -- ./scripts/build-release.sh v0.1.0 /tmp/superagent-v0.1.0
cd /tmp/superagent-v0.1.0
shasum -a 256 -c SHA256SUMS
```

产物是 `superagent_<tag>_<linux|darwin>_<amd64|arm64>` 裸二进制与 `SHA256SUMS`；诊断工具 `cmd/soak`、`cmd/modelcheck` 从源码运行，不在发布资产中。下载后需赋予可执行权限。构建关闭 CGO，固定架构基线、关闭实验特性，使用 `-mod=readonly -trimpath -buildvcs=false -ldflags='-s -w -buildid='`，排除绝对路径、VCS 工作区状态和本机 Go 配置。相同源代码、依赖与工具链应生成相同字节。

构建产物保留 7 天。标签流水线用 `gh release create --verify-tag --draft` 创建草稿并附带生成的变更说明，供维护者检查产物、SHA256 与测试记录后手动发布。已有同名 Release 时失败，不覆盖资产；维护者处理已有草稿后再重跑。本工作不创建标签或执行外部发布。
