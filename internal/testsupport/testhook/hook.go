// Package testhook provides a real cross-platform executable for hook tests.
package testhook

import (
	"fmt"
	"os"
	"testing"
)

const logEnv = "SHELL_GATE_TEST_HOOK_LOG"

// Configure selects the current test binary as the agent hook. TestMain must
// call ExitIfRequested before starting the test suite in a child process.
func Configure(t *testing.T, logPath string) string {
	t.Helper()
	t.Setenv(logEnv, logPath)
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// ExitIfRequested runs only in a test binary launched as a hook.
func ExitIfRequested() {
	path := os.Getenv(logEnv)
	if path == "" {
		return
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err == nil {
		switch args := os.Args[1:]; len(args) {
		case 0:
			_, err = fmt.Fprintln(file, "wake")
		case 2:
			_, err = fmt.Fprintf(file, "lease:%s:%s\n", args[0], args[1])
		default:
			err = fmt.Errorf("unexpected hook arguments: %d", len(args))
		}
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}
