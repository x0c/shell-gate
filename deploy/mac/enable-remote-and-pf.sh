#!/usr/bin/env bash
# Install, verify or print the boot enabler for an operator-reviewed pf policy
# for the Mac ttyd upstream. Never infers machine addresses.
#
#   sudo bash enable-remote-and-pf.sh [--boot-enable] REVIEWED_PF_CONFIG
#       install the anchor, load it and enable pf now; with --boot-enable also
#       install a LaunchDaemon that enables pf at every boot
#   bash enable-remote-and-pf.sh --check
#       report the state; runtime checks need sudo and print SKIP without it;
#       exits non-zero when a check fails
#   bash enable-remote-and-pf.sh --print-plist
#       print the boot enabler plist (for review or plutil -lint)
set -euo pipefail

LABEL=io.shellgate.pf-enable
PLIST=/Library/LaunchDaemons/$LABEL.plist
ANCHOR=/etc/pf.anchors/shellgate.ttyd
ANCHOR_LINE='anchor "shellgate.ttyd"'
LOAD_LINE='load anchor "shellgate.ttyd" from "/etc/pf.anchors/shellgate.ttyd"'

usage() {
  sed -n '2,11p' "$0" | sed 's/^# \{0,1\}//' >&2
  exit 64
}

boot=0
mode=install
config=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --boot-enable) boot=1; shift ;;
    --check) mode=check; shift ;;
    --print-plist) mode=print; shift ;;
    -h|--help) usage ;;
    -*) echo "unknown option: $1" >&2; usage ;;
    *) config="$1"; shift ;;
  esac
done

plist_body() {
  cat <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>$LABEL</string>
  <key>ProgramArguments</key>
  <array>
    <string>/sbin/pfctl</string>
    <string>-e</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>StandardErrorPath</key>
  <string>/var/log/shellgate-pf-enable.log</string>
</dict>
</plist>
PLIST
}

check() {
  local fail=0 status n
  if grep -qF "$ANCHOR_LINE" /etc/pf.conf 2>/dev/null; then
    echo "PASS  /etc/pf.conf references the shellgate.ttyd anchor"
  else
    echo "FAIL  /etc/pf.conf does not reference the shellgate.ttyd anchor (not loaded at boot)"
    fail=1
  fi
  if [ -f "$ANCHOR" ] && pfctl -nf "$ANCHOR" >/dev/null 2>&1; then
    echo "PASS  anchor file exists and parses: $ANCHOR"
  else
    echo "FAIL  anchor file is missing or does not parse: $ANCHOR"
    fail=1
  fi
  if [ -f "$PLIST" ]; then
    echo "PASS  boot enabler is installed: $PLIST"
  else
    echo "WARN  boot enabler is not installed; pf may stay disabled after a reboot"
  fi
  if [ "$(id -u)" -eq 0 ]; then
    status=$(pfctl -s info 2>/dev/null | awk '/^Status/ {print $2}')
    if [ "$status" = "Enabled" ]; then
      echo "PASS  pf status: Enabled"
    else
      echo "FAIL  pf status: ${status:-unknown}"
      fail=1
    fi
    n=$(pfctl -a shellgate.ttyd -sr 2>/dev/null | wc -l | tr -d ' ')
    if [ "$n" -gt 0 ]; then
      echo "PASS  shellgate.ttyd rules loaded: $n"
    else
      echo "FAIL  no shellgate.ttyd rules are loaded"
      fail=1
    fi
  else
    echo "SKIP  runtime pf status and loaded rules need root: sudo bash $0 --check"
  fi
  return "$fail"
}

case "$mode" in
  print)
    plist_body
    ;;
  check)
    check || exit 1
    ;;
  install)
    [ -n "$config" ] && [ -f "$config" ] || usage
    [ "$EUID" -eq 0 ] || { echo 'Administrator privileges are required to install.' >&2; exit 1; }
    pfctl -nf "$config"
    install -m 644 "$config" "$ANCHOR"
    if ! grep -qF "$ANCHOR_LINE" /etc/pf.conf; then
      printf '\n%s\n%s\n' "$ANCHOR_LINE" "$LOAD_LINE" >> /etc/pf.conf
    fi
    pfctl -f /etc/pf.conf
    pfctl -e 2>/dev/null || true
    pfctl -a shellgate.ttyd -s rules
    if [ "$boot" -eq 1 ]; then
      tmp="$PLIST.tmp"
      plist_body > "$tmp"
      chown root:wheel "$tmp"
      chmod 644 "$tmp"
      plutil -lint "$tmp" >/dev/null
      mv -f "$tmp" "$PLIST"
      launchctl bootout system "$PLIST" 2>/dev/null || true
      launchctl bootstrap system "$PLIST"
      echo "boot enabler loaded: $LABEL"
    fi
    check || true
    ;;
esac
