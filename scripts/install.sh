#!/usr/bin/env bash
# 只安装当前用户的 TUI，不修改 shell 配置或系统 Go。
set -euo pipefail

fail() { printf 'SuperAgent: %s\n' "$*" >&2; exit 1; }
download() { curl -q -sSL --proto '=https' --retry 2 --connect-timeout 15 "$@"; }
verify() {
  local actual
  if command -v sha256sum >/dev/null; then
    actual=$(sha256sum < "$1")
  else
    actual=$(shasum -a 256 < "$1")
  fi
  [[ ${actual%% *} == "$2" ]] || fail "$1 的 SHA-256 不匹配，已取消安装。"
}

case "$(uname -s)" in
  Darwin) os=darwin ;;
  Linux)  os=linux ;;
  *) fail '目前只支持 macOS 和 Linux。' ;;
esac
case "$(uname -m)" in
  arm64|aarch64) arch=arm64 ;;
  x86_64|amd64)  arch=amd64 ;;
  *) fail '目前只支持 arm64 和 amd64。' ;;
esac

bin="${HOME:?需要设置 HOME}/.local/bin"
mkdir -p "$bin"
[[ ! -d "$bin/superagent" ]] || fail "$bin/superagent 是目录。"
work=$(mktemp -d "$bin/.superagent.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
cd "$work"

releases=https://github.com/shubolab/superagent/releases
status=$(download -o SHA256SUMS -w '%{http_code}' "$releases/latest/download/SHA256SUMS")
case "$status" in
  200)
    # 从清单确定版本，防止下载期间 latest 切换。
    read -r sum name < <(awk -v suffix="_${os}_${arch}" '$2 ~ (suffix "$") {print $1, $2; exit}' SHA256SUMS) ||
      fail "发布包缺少 $os/$arch。"
    [[ $name =~ ^superagent_(v[0-9]+\.[0-9]+\.[0-9]+)_${os}_${arch}$ ]] || fail '发布文件名无效。'
    tag=${BASH_REMATCH[1]}
    printf '下载 SuperAgent %s (%s/%s)…\n' "$tag" "$os" "$arch"
    download -f "$releases/download/$tag/$name" -o superagent
    verify superagent "$sum"
    ;;
  404)
    echo '未找到正式发布包，将从 Go 模块构建 SuperAgent。'
    export GOWORK=off GOTOOLCHAIN=auto CGO_ENABLED=0
    unset GOOS GOARCH
    if [[ ! $(go env GOVERSION 2>/dev/null) =~ ^go1\.([0-9]+) ]] || (( BASH_REMATCH[1] < 21 )); then
      echo '正在下载临时 Go 工具链，安装结束后自动清理。'
      download -f 'https://go.dev/dl/?mode=json' -o go.json
      read -r file sum < <(awk -F'"' -v target="[.]$os-$arch[.]tar[.]gz$" '
        $2 == "filename" {file = $4}
        $2 == "sha256" && file ~ /^go[0-9]+\.[0-9]+\.[0-9]+\./ && file ~ target {print file, $4; exit}
      ' go.json) || fail "找不到适用于 $os/$arch 的 Go 工具链。"
      download -f "https://go.dev/dl/$file" -o go.tar.gz
      verify go.tar.gz "$sum"
      tar -xzf go.tar.gz
      export GOROOT="$work/go" PATH="$work/go/bin:$PATH"
      export GOPATH="$work/gopath" GOCACHE="$work/cache" GOMODCACHE="$work/modules" GOFLAGS=-modcacherw
    fi
    echo '正在构建，请稍候…'
    GOBIN="$work" go install -trimpath github.com/shubolab/superagent/cmd/superagent@latest
    ;;
  *) fail "查询发布包失败 (HTTP $status)。" ;;
esac

chmod 755 superagent
mv -f superagent "$bin/superagent"
printf '已安装 %s/superagent\n' "$bin"
if [[ $(command -v superagent || true) != "$bin/superagent" ]]; then
  echo '在当前终端运行 export PATH="$HOME/.local/bin:$PATH" 即可使用新版本。'
fi
