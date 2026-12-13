#!/usr/bin/env bash
# 用本地下载夹具验证安装、升级和失败时保留旧版本，全程不联网。
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")"
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
export HOME="$tmp/test home" PATH="$tmp:$PATH"
bin="$HOME/.local/bin/superagent"

cat > "$tmp/curl" <<'BASH'
#!/usr/bin/env bash
set -eu
while (( $# )); do
  case "$1" in
    -o) out=$2; shift ;;
    https://*) url=$1 ;;
  esac
  shift
done
case "$url" in
  */latest/download/SHA256SUMS)
    echo '11507a0e2f5e69d5dfa40a62a1bd7b6ee57e6bcd85c67c9b8431b36fff21c437  superagent_v1.2.3_linux_arm64' > "$out"
    printf %s "$status" ;;
  */download/v1.2.3/superagent_v1.2.3_linux_arm64)
    printf %s "$payload" > "$out" ;;
  *) exit 1 ;;
esac
BASH
cat > "$tmp/uname" <<'BASH'
#!/usr/bin/env bash
case "$1" in -s) echo Linux ;; -m) echo aarch64 ;; esac
BASH
cat > "$tmp/go" <<'BASH'
#!/usr/bin/env bash
case "$*" in
  'env GOVERSION') echo go1.27.0 ;;
  'install -trimpath github.com/shubolab/superagent/cmd/superagent@latest') printf source > "$GOBIN/superagent" ;;
  *) exit 1 ;;
esac
BASH
chmod +x "$tmp/curl" "$tmp/uname" "$tmp/go"

status=404 bash ./install.sh
[[ -x "$bin" && $(cat "$bin") == source ]]
for code in 200 503; do
  if status=$code payload=corrupt bash ./install.sh 2>"$tmp/error"; then exit 1; fi
  grep -Eq 'SHA-256|HTTP 503' "$tmp/error"
  [[ $(cat "$bin") == source ]]
done
status=200 payload=new bash ./install.sh
[[ -x "$bin" && $(cat "$bin") == new ]]
[[ -z $(find "$HOME/.local/bin" -name '.superagent.*') ]]
