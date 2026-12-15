//go:build windows

package winpty

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

func TestConPTYPowerShellInputResizeAndRestart(t *testing.T) {
	const marker = "SHELLGATE_CONPTY_OK_98765"
	for i := 0; i < 2; i++ {
		t.Run(fmt.Sprint(i+1), func(t *testing.T) {
			sess := startTestPowerShell(t, "", "SHELLGATE_TEST_MARKER="+marker)
			if err := sess.Resize(120, 35); err != nil {
				t.Fatalf("resize ConPTY: %v", err)
			}
			// The input line does not contain the expected output marker.
			if _, err := io.WriteString(sess, "Write-Output $env:SHELLGATE_TEST_MARKER\r"); err != nil {
				t.Fatalf("write to ConPTY: %v", err)
			}
			waitForTerminalOutput(t, sess, marker)
		})
	}
}

func TestConPTYCloseWithUnreadOutput(t *testing.T) {
	const marker = "SHELLGATE_BUSY_98765"
	sess := startTestPowerShell(t, `Write-Output '`+marker+`'; 1..10000 | ForEach-Object { Write-Output ('X' * 256) }`)
	waitForTerminalOutput(t, sess, marker)
	// The reader has stopped and the shell may still be writing to the pipe.
	closeTestSession(t, sess)
}

func startTestPowerShell(t *testing.T, startup string, env ...string) Session {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	shell, err := ResolveShell("powershell")
	if err != nil {
		t.Fatal(err)
	}
	sess, err := Start(ctx, StartOptions{
		CommandLine: BuildShellCommandLine(shell, startup),
		Env:         append(buildTerminalEnv(), env...),
		Cols:        100,
		Rows:        30,
	})
	if err != nil {
		t.Fatalf("start ConPTY: %v", err)
	}
	t.Cleanup(func() { closeTestSession(t, sess) })
	return sess
}

func waitForTerminalOutput(t *testing.T, sess Session, marker string) {
	t.Helper()
	result := make(chan error, 1)
	go func() {
		buf := make([]byte, 4096)
		var output string
		for {
			n, err := sess.Read(buf)
			output += string(buf[:n])
			if strings.Contains(output, marker) {
				result <- nil
				return
			}
			if err != nil {
				result <- fmt.Errorf("output missing %q: %w; tail %q", marker, err, output)
				return
			}
			if len(output) > 4096 {
				output = output[len(output)-4096:]
			}
		}
	}()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("timed out waiting for %q", marker)
	}
}

func closeTestSession(t *testing.T, sess Session) {
	t.Helper()
	closed := make(chan error, 1)
	go func() { closed <- sess.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Error("ConPTY did not close after the reader stopped")
	}
}
