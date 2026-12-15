package winpty

import (
	"encoding/base64"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf16"
)

// ResolveShell picks a shell executable from the user preference ("auto",
// "pwsh", "powershell", "cmd", or an explicit path).
func ResolveShell(requested string) (string, error) {
	pref := strings.TrimSpace(requested)
	if pref == "" || strings.EqualFold(pref, "auto") {
		candidates := []string{"pwsh.exe", "powershell.exe", "cmd.exe"}
		if runtime.GOOS != "windows" {
			candidates = []string{"pwsh", "powershell", "cmd"}
		}
		for _, c := range candidates {
			if found, err := exec.LookPath(c); err == nil {
				return found, nil
			}
		}
		return "powershell.exe", nil
	}
	if strings.EqualFold(pref, "pwsh") {
		if found, err := exec.LookPath("pwsh.exe"); err == nil {
			return found, nil
		}
		if found, err := exec.LookPath("pwsh"); err == nil {
			return found, nil
		}
		return "", fmt.Errorf("pwsh not found in PATH")
	}
	if strings.EqualFold(pref, "powershell") {
		if found, err := exec.LookPath("powershell.exe"); err == nil {
			return found, nil
		}
		if found, err := exec.LookPath("powershell"); err == nil {
			return found, nil
		}
		return "", fmt.Errorf("powershell not found in PATH")
	}
	if strings.EqualFold(pref, "cmd") {
		if found, err := exec.LookPath("cmd.exe"); err == nil {
			return found, nil
		}
		return "cmd.exe", nil
	}
	if found, err := exec.LookPath(pref); err == nil {
		return found, nil
	}
	return pref, nil
}

// ExtractStartupCommand unwraps the POSIX interactive login wrapper injected by
// ShellGate's reverse proxy (e.g. `exec "$SHELL" -li` or
// `exec "$SHELL" -lic $'<cmd>\nexec "$SHELL" -li'`) into the raw startup command.
// Plain commands are returned as-is.
func ExtractStartupCommand(arg string) string {
	trimmed := strings.TrimSpace(arg)
	if trimmed == "" || trimmed == `exec "$SHELL" -li` || trimmed == `exec bash -li` {
		return ""
	}
	for _, prefix := range []string{`exec "$SHELL" -lic `, `exec bash -lic `} {
		if strings.HasPrefix(trimmed, prefix) {
			rest := strings.TrimSpace(strings.TrimPrefix(trimmed, prefix))
			if unquoted, ok := unquoteANSIC(rest); ok {
				unquoted = strings.TrimSuffix(unquoted, "\n"+`exec "$SHELL" -li`)
				unquoted = strings.TrimSuffix(unquoted, "\n"+`exec bash -li`)
				return strings.TrimSpace(unquoted)
			}
			return rest
		}
	}
	return trimmed
}

func unquoteANSIC(s string) (string, bool) {
	if len(s) < 3 || !strings.HasPrefix(s, "$'") || !strings.HasSuffix(s, "'") {
		return "", false
	}
	inner := s[2 : len(s)-1]
	var out strings.Builder
	out.Grow(len(inner))
	for i := 0; i < len(inner); i++ {
		if inner[i] != '\\' || i+1 >= len(inner) {
			out.WriteByte(inner[i])
			continue
		}
		i++
		switch inner[i] {
		case '\\':
			out.WriteByte('\\')
		case '\'':
			out.WriteByte('\'')
		case 'n':
			out.WriteByte('\n')
		case 'r':
			out.WriteByte('\r')
		case 't':
			out.WriteByte('\t')
		default:
			out.WriteByte('\\')
			out.WriteByte(inner[i])
		}
	}
	return out.String(), true
}

// BuildShellCommandLine builds a Windows CreateProcess command line for shellPath
// and an optional startup command (which runs first and leaves an interactive shell).
func BuildShellCommandLine(shellPath, startupCmd string) string {
	quotedShell := quoteWindowsArg(shellPath)
	base := strings.ToLower(strings.TrimSuffix(filepath.Base(strings.ReplaceAll(shellPath, "\\", "/")), ".exe"))
	cmd := strings.TrimSpace(startupCmd)

	switch base {
	case "pwsh", "powershell":
		if cmd == "" {
			return quotedShell + " -NoLogo"
		}
		return quotedShell + " -NoLogo -NoExit -EncodedCommand " + encodePowerShellUTF16(cmd)
	case "cmd":
		if cmd == "" {
			return quotedShell
		}
		return quotedShell + " /K " + cmd
	default:
		if cmd == "" {
			return quotedShell
		}
		return quotedShell + " -c " + quoteWindowsArg(cmd)
	}
}

func encodePowerShellUTF16(script string) string {
	u16 := utf16.Encode([]rune(script))
	raw := make([]byte, len(u16)*2)
	for i, v := range u16 {
		raw[i*2] = byte(v)
		raw[i*2+1] = byte(v >> 8)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func quoteWindowsArg(arg string) string {
	if arg == "" {
		return `""`
	}
	if !strings.ContainsAny(arg, " \t\"\r\n\v\f") {
		return arg
	}
	var b strings.Builder
	b.WriteByte('"')
	backslashes := 0
	for i := 0; i < len(arg); i++ {
		switch arg[i] {
		case '\\':
			backslashes++
		case '"':
			for j := 0; j < backslashes*2+1; j++ {
				b.WriteByte('\\')
			}
			b.WriteByte('"')
			backslashes = 0
		default:
			for j := 0; j < backslashes; j++ {
				b.WriteByte('\\')
			}
			backslashes = 0
			b.WriteByte(arg[i])
		}
	}
	// Double trailing backslashes so they do not escape the closing quote.
	for j := 0; j < backslashes*2; j++ {
		b.WriteByte('\\')
	}
	b.WriteByte('"')
	return b.String()
}
