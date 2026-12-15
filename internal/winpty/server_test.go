package winpty

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/coder/websocket"
	"github.com/x0c/shell-gate/internal/tunnel"
)

func TestExtractStartupCommand(t *testing.T) {
	cases := []struct {
		name string
		arg  string
		want string
	}{
		{"empty", "", ""},
		{"default shell", `exec "$SHELL" -li`, ""},
		{"legacy bash", `exec bash -li`, ""},
		{"wrapped command", `exec "$SHELL" -lic $'git status\nexec "$SHELL" -li'`, "git status"},
		{"wrapped escaped quotes", `exec "$SHELL" -lic $'echo \'hello\\world\'\nexec "$SHELL" -li'`, `echo 'hello\world'`},
		{"plain command", "Get-Date", "Get-Date"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExtractStartupCommand(tc.arg); got != tc.want {
				t.Fatalf("ExtractStartupCommand(%q) = %q, want %q", tc.arg, got, tc.want)
			}
		})
	}
}

func TestBuildShellCommandLine(t *testing.T) {
	if got := BuildShellCommandLine(`C:\Program Files\PowerShell\7\pwsh.exe`, ""); got != `"C:\Program Files\PowerShell\7\pwsh.exe" -NoLogo` {
		t.Fatalf("unexpected idle pwsh cmdline: %q", got)
	}

	withCmd := BuildShellCommandLine(`pwsh.exe`, `Write-Host "hi"`)
	if !strings.HasPrefix(withCmd, `pwsh.exe -NoLogo -NoExit -EncodedCommand `) {
		t.Fatalf("unexpected pwsh startup cmdline: %q", withCmd)
	}
	b64 := strings.TrimPrefix(withCmd, `pwsh.exe -NoLogo -NoExit -EncodedCommand `)
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatalf("decode encoded command: %v", err)
	}
	u16 := make([]uint16, len(raw)/2)
	for i := range u16 {
		u16[i] = uint16(raw[i*2]) | uint16(raw[i*2+1])<<8
	}
	if decoded := string(utf16.Decode(u16)); decoded != `Write-Host "hi"` {
		t.Fatalf("decoded command = %q, want %q", decoded, `Write-Host "hi"`)
	}

	if got := BuildShellCommandLine(`C:\Windows\System32\cmd.exe`, "dir"); got != `C:\Windows\System32\cmd.exe /K dir` {
		t.Fatalf("unexpected cmd.exe cmdline: %q", got)
	}
}

type fakePTY struct {
	r       *io.PipeReader
	w       *io.PipeWriter
	inR     *io.PipeReader
	inW     *io.PipeWriter
	mu      sync.Mutex
	resizes [][2]int
	closed  bool
}

func newFakePTY() *fakePTY {
	outR, outW := io.Pipe()
	inR, inW := io.Pipe()
	f := &fakePTY{r: outR, w: outW, inR: inR, inW: inW}
	// Echo stdin back to stdout with prefix.
	go func() {
		buf := make([]byte, 1024)
		for {
			n, err := inR.Read(buf)
			if n > 0 {
				_, _ = outW.Write(append([]byte("echo:"), buf[:n]...))
			}
			if err != nil {
				_ = outW.Close()
				return
			}
		}
	}()
	return f
}

func (f *fakePTY) Read(p []byte) (int, error)  { return f.r.Read(p) }
func (f *fakePTY) Write(p []byte) (int, error) { return f.inW.Write(p) }
func (f *fakePTY) Resize(cols, rows int) error {
	f.mu.Lock()
	f.resizes = append(f.resizes, [2]int{cols, rows})
	f.mu.Unlock()
	return nil
}
func (f *fakePTY) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	_ = f.inW.Close()
	_ = f.w.Close()
	_ = f.r.Close()
	return nil
}

func TestServerProtocolAndAuth(t *testing.T) {
	var (
		mu       sync.Mutex
		lastOpts StartOptions
		lastPTY  *fakePTY
	)
	srv, err := NewServer(Config{
		Shell: "cmd",
		Starter: func(_ context.Context, opts StartOptions) (Session, error) {
			mu.Lock()
			defer mu.Unlock()
			lastOpts = opts
			lastPTY = newFakePTY()
			return lastPTY, nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	client, target := newTunneledTerminalClient(t, srv)

	// Unauthenticated request must fail with 401.
	resp, err := client.Get(target + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET / = %d, want 401", resp.StatusCode)
	}

	// Authenticated index and token endpoints.
	req, _ := http.NewRequest(http.MethodGet, target+"/", nil)
	req.Header.Set("X-Webauth-User", "alice@example.com")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatalf("auth GET /: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `id="terminal-container"`) {
		t.Fatalf("unexpected index response: status=%d body=%q", resp.StatusCode, string(body))
	}

	reqTok, _ := http.NewRequest(http.MethodGet, target+"/token", nil)
	reqTok.Header.Set("X-Webauth-User", "alice@example.com")
	respTok, err := client.Do(reqTok)
	if err != nil {
		t.Fatalf("GET /token: %v", err)
	}
	tokBody, _ := io.ReadAll(respTok.Body)
	_ = respTok.Body.Close()
	if respTok.StatusCode != http.StatusOK || string(tokBody) != `{"token":""}` {
		t.Fatalf("unexpected /token response: status=%d body=%q", respTok.StatusCode, string(tokBody))
	}

	// WebSocket ttyd handshake, input/output echo, and resize.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(target, "http") + "/ws?arg=" + `exec+%22%24SHELL%22+-lic+%24%27whoami%5Cnexec+%22%24SHELL%22+-li%27`
	conn, wsResp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPClient:      client,
		Subprotocols:    []string{"tty"},
		HTTPHeader:      http.Header{"X-Webauth-User": {"alice@example.com"}},
		CompressionMode: websocket.CompressionContextTakeover,
	})
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	defer func() { _ = conn.CloseNow() }()
	if wsResp.Header.Get("Sec-WebSocket-Protocol") != "tty" {
		t.Fatalf("subprotocol = %q, want tty", wsResp.Header.Get("Sec-WebSocket-Protocol"))
	}

	initPayload, _ := json.Marshal(wsInitMessage{AuthToken: "", Columns: 100, Rows: 30})
	if err := conn.Write(ctx, websocket.MessageBinary, initPayload); err != nil {
		t.Fatalf("write init: %v", err)
	}

	// Expect title ('1') and prefs ('2') frames.
	_, f1, err := conn.Read(ctx)
	if err != nil || len(f1) == 0 || f1[0] != cmdSetTitle {
		t.Fatalf("expected title frame, got err=%v frame=%q", err, string(f1))
	}
	_, f2, err := conn.Read(ctx)
	if err != nil || len(f2) == 0 || f2[0] != cmdSetPrefs {
		t.Fatalf("expected prefs frame, got err=%v frame=%q", err, string(f2))
	}

	// Send resize frame.
	if err := conn.Write(ctx, websocket.MessageBinary, append([]byte{cmdResize}, []byte(`{"columns":120,"rows":40}`)...)); err != nil {
		t.Fatalf("write resize: %v", err)
	}
	// Send input frame and verify echoed output.
	if err := conn.Write(ctx, websocket.MessageBinary, append([]byte{cmdInput}, []byte("hello-win\r")...)); err != nil {
		t.Fatalf("write input: %v", err)
	}
	_, outFrame, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	if len(outFrame) == 0 || outFrame[0] != cmdOutput || string(outFrame[1:]) != "echo:hello-win\r" {
		t.Fatalf("unexpected output frame: %q", string(outFrame))
	}

	mu.Lock()
	gotOpts := lastOpts
	ptyRef := lastPTY
	mu.Unlock()
	if gotOpts.Cols != 100 || gotOpts.Rows != 30 {
		t.Fatalf("initial dims = %dx%d, want 100x30", gotOpts.Cols, gotOpts.Rows)
	}
	if !strings.Contains(gotOpts.CommandLine, "/K whoami") {
		t.Fatalf("expected extracted startup command in %q", gotOpts.CommandLine)
	}
	ptyRef.mu.Lock()
	resizes := append([][2]int(nil), ptyRef.resizes...)
	ptyRef.mu.Unlock()
	if len(resizes) != 1 || resizes[0] != [2]int{120, 40} {
		t.Fatalf("resizes = %v, want [[120 40]]", resizes)
	}
}

func newTunneledTerminalClient(t *testing.T, handler http.Handler) (*http.Client, string) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	listener := NewTunnelListener(ctx)
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: time.Second}
	t.Cleanup(func() { _ = srv.Close() })
	go func() { _ = srv.Serve(listener) }()

	const name = "win-test"
	const token = "only-a-fixed-test-token-not-for-use"
	registry := tunnel.NewRegistry(map[string]string{name: token})
	t.Cleanup(registry.Close)
	gateway := httptest.NewServer(http.HandlerFunc(registry.HandleUpgrade))
	t.Cleanup(gateway.Close)
	agent, err := tunnel.NewAgent(tunnel.AgentConfig{
		Name: name, Token: token, Gateways: []string{gateway.URL}, DialTTYD: listener.DialContext,
	})
	if err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() { finished <- agent.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-finished:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("agent stopped with error: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("agent did not stop")
		}
	})
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for !registry.HasAgent(name) {
		select {
		case <-deadline.C:
			t.Fatal("agent did not connect")
		case <-time.After(10 * time.Millisecond):
		}
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return registry.DialService(ctx, name, tunnel.ServiceTTYD)
		},
	}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: 5 * time.Second}, "http://terminal.internal"
}

func TestTerminalEnvOmitsAgentCredentials(t *testing.T) {
	t.Setenv("SHELL_AGENT_TOKEN", "test-value")
	t.Setenv("SHELL_AGENT_TOKEN_FILE", "test-path")
	t.Setenv("TERM", "inherited-term")
	t.Setenv("SHELLGATE_TEST_TERMINAL_ENV", "kept")
	got := strings.Join(buildTerminalEnv(), "\n")
	if strings.Contains(got, "SHELL_AGENT_") || strings.Contains(got, "inherited-term") {
		t.Fatal("agent configuration or stale terminal settings leaked into shell environment")
	}
	if !strings.Contains(got, "SHELLGATE_TEST_TERMINAL_ENV=kept") || !strings.Contains(got, "TERM=xterm-256color") {
		t.Fatal("terminal lost its required environment")
	}
}

func TestQuoteWindowsArgTrailingBackslash(t *testing.T) {
	cases := map[string]string{
		`C:\Program Files\`:        `"C:\Program Files\\"`,
		`C:\Program Files\a\"b`:   `"C:\Program Files\a\\\"b"`,
		`simple`:                    `simple`,
		``:                          `""`,
	}
	for in, want := range cases {
		if got := quoteWindowsArg(in); got != want {
			t.Errorf("quoteWindowsArg(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestServerWSOriginEnforcement(t *testing.T) {
	fakeStarter := func(_ context.Context, _ StartOptions) (Session, error) {
		return nil, errors.New("should not start on rejected origin")
	}

	// Standalone mode (AllowCrossOriginWS=false) must reject cross-origin WebSocket upgrades.
	srv, err := NewServer(Config{Shell: "cmd", Starter: fakeStarter})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(srv)
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
	_, resp, err := websocket.Dial(context.Background(), wsURL, &websocket.DialOptions{
		Subprotocols: []string{"tty"},
		HTTPHeader: http.Header{
			gatewayUserHeader: []string{"alice"},
			"Origin":          []string{"https://evil.example"},
		},
	})
	if err == nil {
		t.Fatalf("expected cross-origin WebSocket dial to fail in standalone mode")
	}
	if resp == nil || resp.StatusCode != http.StatusForbidden {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("expected 403 Forbidden for cross-origin WS, got status=%d err=%v", status, err)
	}
}
