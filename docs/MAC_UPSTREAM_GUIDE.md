# Mac terminal upstream

A Mac is an optional ttyd upstream, not a required part of ShellGate. Keep the terminal private and preserve the account's zsh/bash login environment, prompt and line-editing plugins. The Mac wrapper resolves the account shell and supplies true-color support.

## Install

From the repository on macOS, run `bash deploy/mac/install-mac-upstream.sh`. It builds the pinned ttyd 1.7.7 + libwebsockets 4.3.10 combination with WebSocket compression, renders a user-specific LaunchAgent and starts it. Homebrew, build tools and Python 3 are installation dependencies; they are not remote runtime services. Binding defaults to `127.0.0.1:7681`. `TTYD_ADDR` may select an operator-controlled private interface, such as an overlay address that gateways use for direct fallback. Restrict that interface to your gateways before exposing it, as described below. Binding to loopback only is not an alternative when the gateway fallback is required, because it removes that path. The installer does not alter SSH or firewall policy.

`--no-start` renders the scripts and LaunchAgent without building or starting a service. The plist template is not installable directly: launchd does not expand home variables in paths. The installer uses plist serialization to safely write real local paths, including homes containing spaces. Generated files stay on the operator's machine and must not be committed.

The LaunchAgent supervises clean and abnormal exits. The wrapper waits for the chosen interface and yields to an already occupied port. Logs, cache and leases live under `~/.config/shell-gate` or `XDG_CONFIG_HOME`; executable tooling lives under `~/.local/bin`. Review `launchctl print gui/$(id -u)/io.shellgate.ttyd`, the private port and a real gateway terminal command after installation.

## Compression and security

Do not replace the pinned build with Homebrew libwebsockets 5.0: its default build omits extensions, while enabling them reproduced compressed-paste disconnects. Keep both directions tested using `deploy/mac/check-ttyd-compression.py`. Do not reduce output refresh rate or merge terminal frames to hide transport problems. See [compression troubleshooting](troubleshooting/2026-09-10-mac-corral-line-by-line-refresh.md).

The trusted identity header is not an independent network authentication mechanism. Do not publish ttyd on the internet. Review `deploy/mac/pf-ttyd-restrict.conf` as an example, substitute your own addresses, validate it, then apply it explicitly with `enable-remote-and-pf.sh YOUR_CONFIG`. This changes only the supplied anchor; it does not infer topology or replace SSH access rules. `harden-upstream-security.sh --key-access-verified` is a separate operator action that disables password SSH after a working key login has been verified.

**Allowlist scope.** The allowlist must admit every legitimate caller of ttyd on this upstream and nothing else:

- each gateway's overlay address, used for the direct fallback while the agent tunnel to that gateway is down; and
- the upstream's own overlay address, which the local `shell-gate agent` dials through `--ttyd` / `SHELL_AGENT_TTYD`. That connection stays on loopback. pf rules without an interface filter also match loopback traffic, so a gateway-only allowlist can drop the tunnel-backed terminal path. The reviewed template scopes this self-exemption to `lo0` (not a source-address match), so it cannot admit a spoofed packet from another member.

**Verification after applying a reviewed config.** Use `GET /` for the header test only. A WebSocket upgrade against a production upstream opens a login shell.

1. From a non-gateway overlay peer, `GET /` with `X-Webauth-User` must time out or be refused, not return 200.
2. From a gateway, `GET /` with the header must still return 200.
3. With the agent tunnel connected, a terminal opened through a gateway must still upgrade (101).

**Persistence.** `enable-remote-and-pf.sh` runs `pfctl -e` for the current boot only. Apple's boot job `com.apple.pfctl` runs `pfctl -f /etc/pf.conf` without `-e`, so it does not guarantee pf's enable state after boot. macOS updates have rewritten `/etc/pf.conf` and dropped the anchor reference (observed 2026-11-14; see the [2026-09-05 audit](troubleshooting/2026-09-05-dual-upstream-security-audit.md)). After each reboot and macOS update, confirm that `/etc/pf.conf` still references the `shellgate.ttyd` anchor and that `sudo pfctl -s info` reports `Status: Enabled`. A boot-time enabler is available with `--boot-enable` (below); it is not installed unless that flag is passed.

**Applying a reviewed policy.** Render the policy outside the repository (it names private addresses), install it with the boot enabler, then check the result:

```sh
bash deploy/mac/render-pf-config.sh --ttyd-addr <ttyd-overlay-ip> --gateway <gateway-overlay-ip> \
    --gateway <second-gateway-overlay-ip> --ssh-from <allowed-ssh-source> \
    --out ~/.config/shell-gate/pf-ttyd.conf
sudo bash deploy/mac/enable-remote-and-pf.sh --boot-enable ~/.config/shell-gate/pf-ttyd.conf
bash deploy/mac/enable-remote-and-pf.sh --check   # with sudo, also prints runtime status and loaded rules
```

`--check` exits non-zero when a check fails. `--print-plist` prints the boot enabler for review. The renderer refuses to write inside the repository and refuses any policy that does not parse.

## Optional wake and sleep leases

Map `SHELL_WAKE_COMMANDS` and `SHELL_SESSION_LEASE_COMMANDS` to executable scripts for that machine. Only explicit user actions may wake a sleeping host. Background monitoring and hidden reconnects cannot wake it. A tab lease blocks system sleep, survives refresh/background/temporary network loss and is released on explicit tab close. Successful terminal WebSocket connections renew existing leases every 15 minutes; reconnect renews immediately. A disconnected client retains protection for up to eight hours after the last renewal. Saved tabs and health monitoring do not periodically renew or wake the host. Never hold a permanent caffeinate assertion for the whole ttyd service. Upgrade the Mac hook and all relay/edge hook validators to accept `acquire|renew|release` before deploying a gateway that renews. Native `lockf -k` serializes each tab, and renew cannot recreate a released lease.

`deploy/edge/` uses an operator-configured restricted SSH alias (`SHELL_GATE_RELAY`). `deploy/relay/shell-gate-mac-bridge.sh` accepts only empty wake requests or validated lease actions and 32-character lowercase hex tab IDs. Configure `SHELL_GATE_MAC_HOST` and `SHELL_GATE_MAC_LEASE_PATH` on the relay. The wake script requires `SHELL_GATE_WAKE_MAC`, `SHELL_GATE_WAKE_BROADCAST` and `SHELL_GATE_WAKE_SSH_HOST`; it sends a magic packet and optionally nudges the Mac's SSH service. The key must have a forced command, no port forwarding and a pinned host key. Generic shell access through this key is prohibited.

An optional presence adapter can suppress wake while `comfort_home` is true. Its failure permits wake for compatibility; this is not an authentication boundary. See [presence design](design/2026-09-09-wake-suppress-when-home.md) and [product behavior](PRODUCT_BEHAVIOR.md).

## Outbound HTTPS/WSS tunnel (`shell-gate agent`)

When UDP-based overlay networks suffer carrier drops or an upstream sits behind residential NAT without an overlay, run `shell-gate agent` on the upstream hosts so terminal, presence, wake, and sleep-lease traffic travels over standard outbound TCP 443 WebSocket tunnels (`GET /api/agent/tunnel?name=<agent>`). See [the native agent tunnel design](design/2026-11-24-native-agent-tunnel.md) and templates in `deploy/agent/shell-gate-agent.service` and `deploy/mac/io.shellgate.agent.plist`. The Mac agent holds no sleep/power assertions and watches wall-clock sleep-wake jumps to reconnect immediately after wake.
