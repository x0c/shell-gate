// Package hook defines the executable contract shared by direct and tunnel hooks.
package hook

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Executable reports whether a resolved file can be used as a configured hook.
// Windows supports native executables, not shell-mediated batch files.
func Executable(path string, info os.FileInfo) bool {
	return executableForOS(path, info.Mode(), runtime.GOOS)
}

func executableForOS(path string, mode fs.FileMode, goos string) bool {
	if mode.IsDir() {
		return false
	}
	if goos == "windows" {
		return strings.EqualFold(filepath.Ext(path), ".exe")
	}
	return mode&0o111 != 0
}
