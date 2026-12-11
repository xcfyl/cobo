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
    if [ ! -x "$project/build/cobo" ]; then
      printf 'Cobo has not been built yet. Run: make -C "%s" build\n' "$project" >&2
      exit 1
    fi
    mkdir -p "$bindir"
    if ! owns_link; then
      if [ -e "$link" ] || [ -L "$link" ]; then
        printf 'A different command already exists at %s; refusing to overwrite.\n' "$link" >&2
        exit 1
      fi
      ln -s "$launcher" "$link"
    fi
    printf 'Installed cobo CLI to %s\n' "$link"
    case ":${PATH:-}:" in
      *":$bindir:"*) ;;
      *) printf 'Add %s to your PATH to run cobo.\n' "$bindir" ;;
    esac
    ;;
  uninstall)
    if owns_link; then
      rm "$link"
      printf 'Removed %s\n' "$link"
    elif [ -e "$link" ] || [ -L "$link" ]; then
      printf '%s does not point to this Cobo checkout; left untouched.\n' "$link" >&2
      exit 1
    fi
    ;;
  *)
    printf 'Usage: %s install|uninstall [bindir]\n' "$0" >&2
    exit 2
    ;;
esac
