#!/usr/bin/env bash
# Render an operator-reviewed pf allowlist for the Mac ttyd upstream.
# Addresses come only from arguments. The output must live outside this
# repository because it names private overlay and LAN addresses.
#
# Usage:
#   render-pf-config.sh --ttyd-addr IP --gateway IP [--gateway IP ...] \
#       [--ssh-from IP_OR_CIDR ...] --out PATH
#
#   --ttyd-addr  overlay address that ttyd binds (the local agent dials it too)
#   --gateway    gateway overlay address allowed to reach ttyd (direct fallback)
#   --ssh-from   source allowed to reach sshd on port 22; omit to leave SSH unrestricted
#   --out        where to write the rendered file (outside the repository)
#
# Then install with: sudo bash deploy/mac/enable-remote-and-pf.sh PATH --boot-enable
set -euo pipefail

usage() {
  sed -n '2,15p' "$0" | sed 's/^# \{0,1\}//' >&2
  exit 64
}

ttyd_addr=""
out=""
gateways=()
ssh_from=()
while [ "$#" -gt 0 ]; do
  case "$1" in
    --ttyd-addr) ttyd_addr="${2:-}"; shift 2 ;;
    --gateway)   gateways+=("${2:-}"); shift 2 ;;
    --ssh-from)  ssh_from+=("${2:-}"); shift 2 ;;
    --out)       out="${2:-}"; shift 2 ;;
    -h|--help)   usage ;;
    *) echo "unknown argument: $1" >&2; usage ;;
  esac
done
[ -n "$ttyd_addr" ] && [ -n "$out" ] && [ "${#gateways[@]}" -gt 0 ] || usage

is_ipv4() { python3 -c 'import ipaddress,sys; ipaddress.IPv4Address(sys.argv[1])' "$1" 2>/dev/null; }
is_ipv4_or_cidr() { python3 -c 'import ipaddress,sys; ipaddress.IPv4Network(sys.argv[1], strict=False)' "$1" 2>/dev/null; }

is_ipv4 "$ttyd_addr" || { echo "--ttyd-addr is not an IPv4 address" >&2; exit 65; }
for g in "${gateways[@]}"; do
  is_ipv4 "$g" || { echo "--gateway is not an IPv4 address: $g" >&2; exit 65; }
done
for s in ${ssh_from[@]+"${ssh_from[@]}"}; do
  is_ipv4_or_cidr "$s" || { echo "--ssh-from is not an IPv4 address or CIDR: $s" >&2; exit 65; }
done

mkdir -p "$(dirname "$out")"
out_dir=$(cd "$(dirname "$out")" && pwd)
script_dir=$(cd "$(dirname "$0")" && pwd)
if repo=$(git -C "$script_dir" rev-parse --show-toplevel 2>/dev/null); then
  case "$out_dir/" in
    "$repo"/*) echo "refusing to write inside the repository: $out" >&2; exit 65 ;;
  esac
fi

tmp="$out_dir/.$(basename "$out").tmp.$$"
{
  echo "# Rendered by render-pf-config.sh. Do not commit: it names private addresses."
  echo "# Reviewed allowlist for the Mac ttyd upstream (docs/MAC_UPSTREAM_GUIDE.md, Allowlist scope)."
  echo "# ttyd: gateways (direct fallback) and the local agent, which dials the same address over loopback."
  echo "# The local exemption is scoped to lo0: a source-address match alone would admit a spoofed packet."
  for g in "${gateways[@]}"; do
    echo "pass in quick proto tcp from $g to $ttyd_addr port 7681"
  done
  echo "pass in quick on lo0 proto tcp from any to $ttyd_addr port 7681"
  echo "block drop in quick proto tcp from any to $ttyd_addr port 7681"
  if [ "${#ssh_from[@]}" -gt 0 ]; then
    echo "# sshd: key-only; only the listed sources and local loopback reach port 22."
    echo "pass in quick on lo0 proto tcp to any port 22"
    for s in "${ssh_from[@]}"; do
      echo "pass in quick proto tcp from $s to any port 22"
    done
    echo "block drop in quick proto tcp from any to any port 22"
  fi
} > "$tmp"

# Never leave an invalid policy in place.
if ! pfctl -nf "$tmp" >/dev/null 2>&1; then
  rm -f "$tmp"
  echo "rendered policy failed pfctl -nf; nothing written" >&2
  exit 1
fi
mv -f "$tmp" "$out"
chmod 600 "$out"
echo "wrote $out (parse check passed; not installed)"
echo "rules:"
grep -v '^#' "$out" | sed 's/^/  /'
