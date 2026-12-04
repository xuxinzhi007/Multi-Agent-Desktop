#!/bin/sh
# 安装 mad 到 ~/.local/bin，并在登录配置里补上 PATH。不使用 sudo。
# MAD_INSTALL_SKIP=1 时只定义函数，供测试调用。
set -eu

mad_asset_name() {
  case "$(uname -s)-$(uname -m)" in
    Linux-x86_64) printf '%s\n' mad_linux_amd64 ;;
    Darwin-x86_64) printf '%s\n' mad_darwin_amd64 ;;
    Darwin-arm64|Darwin-aarch64) printf '%s\n' mad_darwin_arm64 ;;
    *) return 1 ;;
  esac
}

# mad_ensure_path DEST RC PATH
# DEST 已在 PATH 里，或 RC 里已经有 .local/bin 时，不再写第二行。
mad_ensure_path() {
  dest=$1
  rc=$2
  path=$3
  case ":$path:" in
    *":$dest:"*) return 0 ;;
  esac
  if [ -f "$rc" ] && grep -F '.local/bin' "$rc" >/dev/null 2>&1; then
    return 0
  fi
  printf '\nexport PATH="$HOME/.local/bin:$PATH"\n' >> "$rc"
}

# releases/latest 会 302 到 /releases/tag/vX.Y.Z。用这个页面取版本，不走 api.github.com。
mad_latest_tag() {
  repo=$1
  url=$(curl -fsSL -o /dev/null -w '%{url_effective}' -H "User-Agent: mad-install" \
    "https://github.com/${repo}/releases/latest") || return 1
  case "$url" in
    */releases/tag/v*)
      tag=${url##*/}
      tag=${tag%%\?*}
      printf '%s\n' "$tag"
      ;;
    *) return 1 ;;
  esac
}

mad_sha256() {
  file=$1
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$file" | awk '{print $1}'
    return
  fi
  if command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$file" | awk '{print $1}'
    return
  fi
  echo "没有 sha256 工具，没有安装。" >&2
  return 1
}

mad_install() {
  repo=xuxinzhi007/Multi-Agent-Desktop
  asset=$(mad_asset_name) || {
    echo "不支持这个系统：$(uname -s)/$(uname -m)" >&2
    exit 1
  }
  tag=$(mad_latest_tag "$repo") || {
    echo "没有取到最新版本，没有安装。" >&2
    exit 1
  }
  base="https://github.com/${repo}/releases/download/${tag}"
  tmp=$(mktemp)
  sums=$(mktemp)
  if ! curl -fsSL -H "User-Agent: mad-install" -o "$tmp" "${base}/${asset}"; then
    rm -f "$tmp" "$sums"
    echo "这个版本没有 ${asset}，没有安装。" >&2
    exit 1
  fi
  if ! curl -fsSL -H "User-Agent: mad-install" -o "$sums" "${base}/checksums.txt"; then
    rm -f "$tmp" "$sums"
    echo "没有下到校验和，没有安装。" >&2
    exit 1
  fi
  want=$(awk -v name="$asset" '
    { n = $NF; sub(/^\*/, "", n); if (n == name) print tolower($1) }
  ' "$sums")
  got=$(mad_sha256 "$tmp" | tr 'A-F' 'a-f')
  if [ -z "$want" ] || [ "$got" != "$want" ]; then
    rm -f "$tmp" "$sums"
    echo "校验和不对，没有安装。" >&2
    exit 1
  fi
  rm -f "$sums"
  dest="${HOME}/.local/bin"
  mkdir -p "$dest"
  mv "$tmp" "${dest}/mad"
  chmod 755 "${dest}/mad"
  if [ "$(uname -s)" = "Darwin" ]; then
    rc="${HOME}/.zprofile"
  else
    rc="${HOME}/.profile"
  fi
  mad_ensure_path "$dest" "$rc" "${PATH:-}"
  printf 'mad %s\n' "$tag"
  case ":${PATH:-}:" in
    *":${dest}:"*) printf '输入 mad\n' ;;
    *) printf '新开一个终端，输入 mad\n' ;;
  esac
}

if [ "${MAD_INSTALL_SKIP:-}" != "1" ]; then
  mad_install
fi
