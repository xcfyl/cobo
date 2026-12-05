#!/bin/sh
set -eu

project="$(CDPATH= cd "$(dirname "$0")/.." && pwd -P)"
bindir="${2:-$HOME/.local/bin}"
launcher="$project/scripts/cobo"
link="$bindir/cobo"

owns_link() {
  [ -L "$link" ] && [ "$(readlink "$link")" = "$launcher" ]
}

case "${1:-}" in
  install)
    if [ ! -f "$project/ui/tui/dist/index.js" ]; then
      printf '请先运行 make -C "%s" build。\n' "$project" >&2
      exit 1
    fi
    mkdir -p "$bindir"
    if ! owns_link; then
      if [ -e "$link" ] || [ -L "$link" ]; then
        printf '已存在同名命令，未覆盖 %s\n' "$link" >&2
        exit 1
      fi
      ln -s "$launcher" "$link"
    fi
    printf 'Cobo 命令已安装到 %s\n' "$link"
    case ":${PATH:-}:" in
      *":$bindir:"*) ;;
      *) printf '将 %s 加入 PATH 后即可运行 cobo。\n' "$bindir" ;;
    esac
    ;;
  uninstall)
    if owns_link; then
      rm "$link"
      printf '已移除 %s\n' "$link"
    elif [ -e "$link" ] || [ -L "$link" ]; then
      printf '该命令不属于此 Cobo 工作区，未移除 %s\n' "$link" >&2
      exit 1
    fi
    ;;
  *)
    printf '用法为 %s install|uninstall [bin 目录]\n' "$0" >&2
    exit 2
    ;;
esac
