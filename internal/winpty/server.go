package winpty

import (
	"bytes"
	"compress/gzip"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

//go:embed web/index.html web/terminal.js web/terminal.css
var webAssets embed.FS

const (
	cmdOutput   byte = '0'
	cmdSetTitle byte = '1'
	cmdSetPrefs byte = '2'

	cmdInput  byte = '0'
	cmdResize byte = '1'
	cmdPause  byte = '2'
	cmdResume byte = '3'

	defaultCols = 80
	defaultRows = 24
	maxCols     = 500
	maxRows     = 200

	gatewayUserHeader = "X-Webauth-User"
)

// Config configures the ttyd-compatible terminal HTTP/WebSocket server.
type Config struct {
	Shell              string // "auto", "pwsh", "powershell", "cmd", or executable path
	WorkDir            string // defaults to os.UserHomeDir()
	Starter            Starter
	AllowCrossOriginWS bool   // true only behind the authenticated in-memory TunnelListener
}

type cachedAsset struct {
	contentType string
	raw         []byte
	gzipped     []byte
}

// Server implements a ttyd 1.7.7 protocol-compatible HTTP/WebSocket terminal upstream.
type Server struct {
	shellPath          string
	shellDisplay       string
	workDir            string
	hostname           string
	starter            Starter
	allowCrossOriginWS bool
	assets             map[string]cachedAsset
	sessions           sync.WaitGroup
	mux                *http.ServeMux
}

// NewServer validates cfg and creates a ready-to-serve ttyd-compatible terminal handler.
func NewServer(cfg Config) (*Server, error) {
	shellPath, err := ResolveShell(cfg.Shell)
	if err != nil {
		return nil, err
	}
	workDir := strings.TrimSpace(cfg.WorkDir)
	if workDir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			workDir = home
		}
	}
	starter := cfg.Starter
	if starter == nil {
		if err := checkConPTYSupport(); err != nil {
			return nil, err
		}
		starter = Start
	}
	hostname, _ := os.Hostname()
	if hostname == "" {
		hostname = "windows"
	}
	display := strings.TrimSuffix(filepath.Base(shellPath), ".exe")
	if display == "" {
		display = "shell"
	}

	assets, err := loadCachedAssets()
	if err != nil {
		return nil, err
	}

	s := &Server{
		shellPath:          shellPath,
		shellDisplay:       display,
		workDir:            workDir,
		hostname:           hostname,
		starter:            starter,
		allowCrossOriginWS: cfg.AllowCrossOriginWS,
		assets:             assets,
		mux:                http.NewServeMux(),
	}
	s.mux.HandleFunc("GET /", s.handleIndex)
	s.mux.HandleFunc("GET /terminal.js", s.handleAsset("web/terminal.js"))
	s.mux.HandleFunc("GET /terminal.css", s.handleAsset("web/terminal.css"))
	s.mux.HandleFunc("GET /token", s.handleToken)
	s.mux.HandleFunc("GET /ws", s.handleWS)
	return s, nil
}

// Wait blocks until all active terminal WebSocket/PTY sessions have closed.
func (s *Server) Wait() {
	s.sessions.Wait()
}

func loadCachedAssets() (map[string]cachedAsset, error) {
	specs := []struct {
		path        string
		contentType string
	}{
		{"web/index.html", "text/html; charset=utf-8"},
		{"web/terminal.js", "application/javascript; charset=utf-8"},
		{"web/terminal.css", "text/css; charset=utf-8"},
	}
	out := make(map[string]cachedAsset, len(specs))
	for _, sp := range specs {
		raw, err := webAssets.ReadFile(sp.path)
		if err != nil {
			return nil, fmt.Errorf("read embedded %s: %w", sp.path, err)
		}
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		if _, err := gz.Write(raw); err != nil {
			return nil, err
		}
		if err := gz.Close(); err != nil {
			return nil, err
		}
		out[sp.path] = cachedAsset{
			contentType: sp.contentType,
			raw:         raw,
			gzipped:     buf.Bytes(),
		}
	}
	return out, nil
}

// ServeHTTP requires an authenticated identity from the trusted gateway transport.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(r.Header.Get(gatewayUserHeader)) == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	s.mux.ServeHTTP(w, r)
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	s.serveEmbedded(w, r, "web/index.html")
}

func (s *Server) handleAsset(assetPath string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.serveEmbedded(w, r, assetPath)
	}
}

func acceptsGzip(header string) bool {
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		name, params, hasParams := strings.Cut(part, ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}
		if !hasParams {
			return true
		}
		qZero := false
		for _, p := range strings.Split(params, ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(p), "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
				if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil && f <= 0 {
					qZero = true
				}
			}
		}
		if !qZero {
			return true
		}
	}
	return false
}

func (s *Server) serveEmbedded(w http.ResponseWriter, r *http.Request, assetPath string) {
	asset, ok := s.assets[assetPath]
	if !ok {
		http.Error(w, "asset unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", asset.contentType)
	w.Header().Set("Cache-Control", "no-store")
	if acceptsGzip(r.Header.Get("Accept-Encoding")) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Add("Vary", "Accept-Encoding")
		w.Header().Set("Content-Length", strconv.Itoa(len(asset.gzipped)))
		_, _ = w.Write(asset.gzipped)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(asset.raw)))
	_, _ = w.Write(asset.raw)
}

func (s *Server) handleToken(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(`{"token":""}`))
}

type wsInitMessage struct {
	AuthToken string `json:"AuthToken"`
	Columns   int    `json:"columns"`
	Rows      int    `json:"rows"`
}

type wsResizeMessage struct {
	Columns int `json:"columns"`
	Rows    int `json:"rows"`
}

func clampDim(v, def, maxVal int) int {
	if v <= 0 {
		return def
	}
	if v > maxVal {
		return maxVal
	}
	return v
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	s.sessions.Add(1)
	defer s.sessions.Done()

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		Subprotocols:         []string{"tty"},
		InsecureSkipVerify:   s.allowCrossOriginWS,
		CompressionMode:      websocket.CompressionContextTakeover,
		CompressionThreshold: 64,
	})
	if err != nil {
		log.Printf("winpty websocket accept failed: %v", err)
		return
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(1 << 20)

	initCtx, initCancel := context.WithTimeout(r.Context(), 10*time.Second)
	_, rawInit, err := conn.Read(initCtx)
	initCancel()
	if err != nil {
		return
	}

	var initMsg wsInitMessage
	if err := json.Unmarshal(rawInit, &initMsg); err != nil {
		_ = conn.Close(websocket.StatusProtocolError, "invalid init frame")
		return
	}
	cols := clampDim(initMsg.Columns, defaultCols, maxCols)
	rows := clampDim(initMsg.Rows, defaultRows, maxRows)

	startupCmd := ExtractStartupCommand(r.URL.Query().Get("arg"))
	cmdLine := BuildShellCommandLine(s.shellPath, startupCmd)

	sessCtx, cancel := context.WithCancel(r.Context())
	defer cancel()

	ptySess, err := s.starter(sessCtx, StartOptions{
		CommandLine: cmdLine,
		WorkDir:     s.workDir,
		Env:         buildTerminalEnv(),
		Cols:        cols,
		Rows:        rows,
	})
	if err != nil {
		log.Printf("winpty start failed: %v", err)
		_ = conn.Close(websocket.StatusInternalError, "pty start failed")
		return
	}
	defer func() { _ = ptySess.Close() }()

	// Send initial ttyd control frames (title + client preferences).
	title := fmt.Sprintf("%s — %s", s.shellDisplay, s.hostname)
	if err := writeControlFrame(sessCtx, conn, cmdSetTitle, []byte(title)); err != nil {
		return
	}
	if err := writeControlFrame(sessCtx, conn, cmdSetPrefs, []byte(`{"rendererType":"canvas"}`)); err != nil {
		return
	}

	var (
		pauseMu  sync.Mutex
		paused   bool
		resumeCh = make(chan struct{}, 1)
	)
	setPaused := func(p bool) {
		pauseMu.Lock()
		wasPaused := paused
		paused = p
		pauseMu.Unlock()
		if wasPaused && !p {
			select {
			case resumeCh <- struct{}{}:
			default:
			}
		}
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		buf := make([]byte, 32*1024+1)
		buf[0] = cmdOutput
		for {
			pauseMu.Lock()
			isPaused := paused
			pauseMu.Unlock()
			if isPaused {
				select {
				case <-sessCtx.Done():
					return
				case <-resumeCh:
					continue
				}
			}

			n, rerr := ptySess.Read(buf[1:])
			if n > 0 {
				if werr := conn.Write(sessCtx, websocket.MessageBinary, buf[:n+1]); werr != nil {
					cancel()
					return
				}
			}
			if rerr != nil {
				if !errors.Is(rerr, io.EOF) && sessCtx.Err() == nil {
					log.Printf("winpty read ended: %v", rerr)
				}
				_ = conn.Close(websocket.StatusNormalClosure, "process exited")
				cancel()
				return
			}
		}
	}()

	for {
		_, msg, rerr := conn.Read(sessCtx)
		if rerr != nil {
			break
		}
		if len(msg) == 0 {
			continue
		}
		switch msg[0] {
		case cmdInput:
			if len(msg) > 1 {
				if _, werr := ptySess.Write(msg[1:]); werr != nil {
					cancel()
				}
			}
		case cmdResize:
			var rm wsResizeMessage
			if json.Unmarshal(msg[1:], &rm) == nil && rm.Columns > 0 && rm.Rows > 0 {
				_ = ptySess.Resize(clampDim(rm.Columns, cols, maxCols), clampDim(rm.Rows, rows, maxRows))
			}
		case cmdPause:
			setPaused(true)
		case cmdResume:
			setPaused(false)
		}
	}

	cancel()
	_ = ptySess.Close()
	wg.Wait()
}

func writeControlFrame(ctx context.Context, conn *websocket.Conn, cmd byte, payload []byte) error {
	frame := make([]byte, len(payload)+1)
	frame[0] = cmd
	copy(frame[1:], payload)
	return conn.Write(ctx, websocket.MessageBinary, frame)
}

func buildTerminalEnv() []string {
	base := os.Environ()
	out := make([]string, 0, len(base)+2)
	for _, kv := range base {
		upper := strings.ToUpper(kv)
		if strings.HasPrefix(upper, "TERM=") || strings.HasPrefix(upper, "COLORTERM=") || strings.HasPrefix(upper, "SHELL_AGENT_") {
			continue
		}
		out = append(out, kv)
	}
	out = append(out, "TERM=xterm-256color", "COLORTERM=truecolor")
	return out
}
