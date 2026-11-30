package hook

import (
	"io/fs"
	"testing"
)

func TestExecutableForOS(t *testing.T) {
	for _, tc := range []struct {
		name, path, goos string
		mode             fs.FileMode
		want             bool
	}{
		{"unix executable", "hook", "linux", 0o700, true},
		{"unix not executable", "hook", "linux", 0o600, false},
		{"unix directory", "hook", "darwin", fs.ModeDir | 0o700, false},
		{"windows exe", "hook.exe", "windows", 0o600, true},
		{"windows uppercase exe", "hook.EXE", "windows", 0o600, true},
		{"windows batch rejected", "hook.cmd", "windows", 0o700, false},
		{"windows shell script rejected", "hook.sh", "windows", 0o700, false},
		{"windows directory rejected", "hook.exe", "windows", fs.ModeDir | 0o700, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := executableForOS(tc.path, tc.mode, tc.goos); got != tc.want {
				t.Fatalf("executableForOS(%q, %v, %q) = %v, want %v", tc.path, tc.mode, tc.goos, got, tc.want)
			}
		})
	}
}
