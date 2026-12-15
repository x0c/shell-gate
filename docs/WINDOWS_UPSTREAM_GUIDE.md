# Windows Terminal Upstream Guide (Native ConPTY)

ShellGate includes a built-in, ttyd-compatible terminal server backed by the native Windows Pseudo Console (**ConPTY**, Windows 10 1809+ and Windows 11). No Cygwin, MSYS2, or external `ttyd.exe` binary is required.

## Capabilities

- **Single binary (`shell-gate.exe`)**: pure Go (`CGO_ENABLED=0`) for `windows/amd64` and `windows/arm64`.
- **Full protocol parity**: serves `GET /`, `GET /terminal.js`, `GET /terminal.css`, `GET /token`, and `GET /ws` (`tty` subprotocol with `permessage-deflate` compression and `X-Webauth-User` header verification), compatible with ShellGate's `enhance.js` workspace shell.
- **Shell selection (`--shell`)**: `auto` (prefers `pwsh.exe`, then `powershell.exe`, then `cmd.exe`), `pwsh`, `powershell`, `cmd`, or a custom executable path.
- **Startup command unwrapping**: automatically unwraps ShellGate's interactive login `arg` parameter and runs preset/tab startup commands in PowerShell (`-NoLogo -NoExit -EncodedCommand ...`) or `cmd.exe /K ...`, leaving an interactive prompt afterward.

## Mode 1: Reverse Tunnel with Built-in ConPTY (Recommended)

Works behind NAT with zero inbound firewall ports. One `shell-gate.exe` process serves ConPTY over in-process connections to the authenticated outbound WSS tunnel. It never opens a local TCP listener.

1. Configure the gateway:
   ```sh
   SHELL_TTYD_TARGETS=win=agent://win
   SHELL_AGENT_TOKENS=win=<at-least-32-char-secret>
   ```
2. On Windows, run interactively to test:
   ```powershell
   shell-gate.exe agent `
     --name win `
     --gateways https://shell.example.com `
     --token-file "$env:LOCALAPPDATA\shell-gate\agent-win.token" `
     --ttyd builtin `
     --shell auto
   ```
3. Or register a Scheduled Task. Store the token in a file readable only by the Windows task account and SYSTEM. Do not pass it as a command-line argument.
   ```powershell
   .\deploy\windows\install-windows-upstream.ps1 `
     -Name win `
     -Gateways 'https://shell.example.com' `
     -TokenFile (Join-Path $env:LOCALAPPDATA 'shell-gate\agent-win.token') `
     -Shell pwsh
   ```
   The default starts at user logon. An administrator can add `-StartAtBoot` for a limited, non-interactive task and should verify its network and terminal behavior under that logon type.

## Mode 2: Direct ConPTY Server (`shell-gate pty`)

Use this mode only when the gateway runs on the same trusted Windows host. The terminal listener accepts only loopback addresses. Use the reverse tunnel for remote hosts or when the Windows machine has untrusted local users.

```powershell
shell-gate.exe pty --listen 127.0.0.1:7681 --shell pwsh
```

Gateway configuration:

```sh
SHELL_TTYD_TARGETS=win=http://127.0.0.1:7681
```

## Environment Variables

| Variable | Default | Purpose |
|---|---|---|
| `SHELL_PTY_LISTEN` | `127.0.0.1:7681` | Listen address for `shell-gate pty` |
| `SHELL_PTY_SHELL` | `auto` | Shell choice (`auto`, `pwsh`, `powershell`, `cmd`, or path) |
| `SHELL_PTY_CWD` | User home | Initial working directory |
| `SHELL_AGENT_TTYD` | — | Set to `builtin` to embed ConPTY inside `shell-gate agent` |
| `SHELL_AGENT_SHELL` | `auto` | Shell choice for `--ttyd builtin` |
| `SHELL_AGENT_PTY_CWD` | User home | Working directory for `--ttyd builtin` |

## Acceptance Checklist

1. `GET /api/machines` reports `"transport": "tunnel"` (or healthy direct probes).
2. `GET /t/{id}/` returns HTTP `200` with `#terminal-container` and the injected `/__shellgate/enhance.js` tag.
3. `WS /t/{id}/ws` negotiates `101 Switching Protocols`, subprotocol `tty`, and `permessage-deflate`.
4. Interactive input/output, terminal resize, and preset startup commands complete cleanly in PowerShell 7 / Windows PowerShell / `cmd.exe`.
