#!/bin/sh
set -eu

label=local.cobo.agent
domain="gui/$(id -u)"
plist="$HOME/Library/LaunchAgents/$label.plist"
data="${COBO_HOME:-$HOME/Library/Application Support/Cobo}"

escape_xml() {
  printf '%s' "$1" | sed -e 's/\&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g'
}

case "${1:-}" in
  install)
    binary="${2:?Provide the absolute path to cobod}"
    case "$binary" in /*) ;; *) echo 'Use an absolute path to cobod.' >&2; exit 1;; esac
    case "$data" in /*) ;; *) echo 'Use an absolute COBO_HOME for launchd.' >&2; exit 1;; esac
    [ -x "$binary" ] || { echo "Missing executable: $binary" >&2; exit 1; }
    if [ -e "$plist" ]; then
      echo 'Cobo LaunchAgent is already installed. Uninstall it before replacing its configuration.' >&2
      exit 1
    fi
    umask 077
    mkdir -p "$HOME/Library/LaunchAgents" "$data"
    tmp="$(mktemp "$HOME/Library/LaunchAgents/.cobo.XXXXXXXX")"
    trap 'rm -f "$tmp"' EXIT
    trap 'exit 1' HUP INT TERM
    cat > "$tmp" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>$label</string>
  <key>ProgramArguments</key><array>
    <string>$(escape_xml "$binary")</string>
    <string>-data</string>
    <string>$(escape_xml "$data")</string>
  </array>
  <key>EnvironmentVariables</key><dict>
    <key>PATH</key><string>$(escape_xml "${PATH:-/opt/homebrew/bin:/usr/bin:/bin}")</string>
  </dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardErrorPath</key><string>$(escape_xml "$data/backend.log")</string>
</dict></plist>
EOF
    /usr/bin/plutil -lint "$tmp"
    mv "$tmp" "$plist"
    if ! launchctl bootstrap "$domain" "$plist"; then
      rm -f "$plist"
      exit 1
    fi
    printf 'Cobo LaunchAgent installed. Logs: %s\n' "$data/backend.log"
    ;;
  uninstall)
    if launchctl print "$domain/$label" >/dev/null 2>&1; then
      launchctl bootout "$domain/$label"
    fi
    if [ -e "$plist" ]; then rm "$plist"; fi
    echo 'Cobo LaunchAgent uninstalled.'
    ;;
  *)
    echo 'Usage: launch-agent.sh install /absolute/path/to/cobod | uninstall' >&2
    exit 2
    ;;
esac
