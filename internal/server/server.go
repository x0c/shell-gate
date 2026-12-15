package server

import (
	"context"
	"crypto/cipher"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	authkit "github.com/x0c/shell-gate/internal/auth"
	"github.com/x0c/shell-gate/internal/server/store"
	"github.com/x0c/shell-gate/internal/tunnel"
)

//go:embed web/login.html
var loginHTML []byte

//go:embed web/edge-pick.html
var edgePickHTML []byte

//go:embed web/workspace.html
var workspaceHTML []byte

//go:embed web/vendor/external-auth.js
var externalAuthJS []byte

//go:embed web/assets
var frontendAssets embed.FS

//go:embed web/enhance.js
var enhanceJS []byte

//go:embed web/favicon.png
var faviconPNG []byte

// enhanceScriptTag 注入进 ttyd 终端页面的增强脚本标签：中文全角标点修复、
// 截图/图片粘贴、剪贴板桥接、手机端键盘避让与快捷键栏、卡顿诊断采样。
// 见 web/enhance.js。
const enhanceScriptTag = `<script src="/__shellgate/enhance.js"></script>`

const authHeaderName = "X-Webauth-User"

// upstream 是一台可反代的终端主机（ttyd）：每台机器独立持有反代与网络监控，
// 互不影响--一台机器的探测超时不会拖慢另一台的转发。
type upstream struct {
	name      string
	agentName string
	target    *url.URL
	proxy     TerminalBackend
	netmon    *netMonitor
	waker     *upstreamWaker
	leaser    *sessionLeaser
}

// Server 是通行密钥门禁 + 多 Tab 工作台 + ttyd 反代。
type Server struct {
	cfg             Config
	verifier        TokenVerifier
	sessionVerifier TokenVerifier
	passkeys        *localPasskeys
	passwords       *passwordGuard
	oidc            *oidcClient
	totpCipher      cipher.AEAD
	sessionSecret   []byte
	sessionIssuer   string
	sessionAudience string
	store           *store.Store
	tabs            *tabStore
	tunnels         *tunnel.Registry
	presence        *harborPresenceClient
	httpSrv         *http.Server
	upstreams       []*upstream // 顺序即配置顺序（展示顺序），第一台是默认机器
	upstreamByName  map[string]*upstream
	ready           bool
	// allDownNotified 标记「全部上游同时不可用」是否已记过一行日志，避免每 15s
	// 刷一条；恢复后再进全红会重新记。见 noteUpstreamHealthChanged。
	healthMu        sync.Mutex
	allDownNotified bool
	debugLogMu      sync.Mutex
	mu              sync.RWMutex
	wg              sync.WaitGroup
}

func upstreamHTTPTarget(u *url.URL) *url.URL {
	if u != nil && u.Scheme == "agent" {
		return &url.URL{Scheme: "http", Host: u.Host + ".shellgate.internal"}
	}
	return u
}

func targetDisplay(u *url.URL) string {
	if u == nil {
		return ""
	}
	if u.Scheme == "agent" {
		return u.String()
	}
	return u.Host
}

func makeTunnelDialer(tunnels *tunnel.Registry, agentName, service string, directAllowed bool, timeout time.Duration) func(context.Context, string, string) (net.Conn, error) {
	direct := (&net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}).DialContext
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if agentName != "" && tunnels != nil && tunnels.HasAgent(agentName) {
			conn, err := tunnels.DialService(ctx, agentName, service)
			if err == nil {
				return conn, nil
			}
			if !directAllowed || !errors.Is(err, tunnel.ErrAgentOffline) {
				return nil, err
			}
		}
		if !directAllowed {
			return nil, tunnel.ErrAgentOffline
		}
		return direct(ctx, network, addr)
	}
}

// initUpstreams 按配置构建全部上游机器（每台一个反代 + 一个监控器）。
func (s *Server) initUpstreams() {
	s.upstreams = make([]*upstream, 0, len(s.cfg.Machines))
	s.upstreamByName = make(map[string]*upstream, len(s.cfg.Machines))
	var presence homePresence
	if s.cfg.WakeHomePresence.URL != "" {
		var presenceDial func(context.Context, string, string) (net.Conn, error)
		if s.cfg.WakeHomePresence.Agent != "" && s.tunnels != nil {
			presenceDial = makeTunnelDialer(s.tunnels, s.cfg.WakeHomePresence.Agent, tunnel.ServicePresence, true, presenceCheckTimeout)
		}
		pc := newHarborPresenceClientWithDial(s.cfg.WakeHomePresence.URL, s.cfg.WakeHomePresence.Token, presenceDial)
		s.presence = pc
		presence = pc
	}
	for _, mc := range s.cfg.Machines {
		agentName := ""
		directAllowed := true
		if mc.URL != nil && mc.URL.Scheme == "agent" {
			agentName = mc.URL.Host
			directAllowed = false
		} else if s.tunnels != nil && s.tunnels.HasToken(mc.Name) {
			agentName = mc.Name
		}
		dialTTYD := makeTunnelDialer(s.tunnels, agentName, tunnel.ServiceTTYD, directAllowed, 10*time.Second)

		u := &upstream{name: mc.Name, agentName: agentName, target: mc.URL}
		u.netmon = newNetMonitorWithDial(upstreamHTTPTarget(mc.URL), s.cfg.NetmonInterval, s.cfg.probeIdentity(), dialTTYD, targetDisplay(mc.URL))
		u.netmon.onHealthChange = s.noteUpstreamHealthChanged
		u.proxy = newTTYDProxy(mc.URL, u.netmon)
		if mc.WakeCommand != "" || mc.WakeAgent != "" {
			var homeCheck homePresence
			if presence != nil && s.cfg.suppressWakeWhenHome(mc.Name) {
				homeCheck = presence
			}
			u.waker = newUpstreamWakerLocked(mc.WakeCommand, mc.URL.Host, mc.Name, s.store, homeCheck)
			wakeDial := makeTunnelDialer(s.tunnels, agentName, tunnel.ServiceTTYD, directAllowed, wakeProbeTimeout)
			probeTarget := mc.URL.Host
			u.waker.customProbe = func(ctx context.Context) error {
				pctx, cancel := context.WithTimeout(ctx, wakeProbeTimeout)
				defer cancel()
				c, err := wakeDial(pctx, "tcp", probeTarget)
				if err != nil {
					return err
				}
				return c.Close()
			}
			wakeAgent := mc.WakeAgent
			wakeCmd := mc.WakeCommand
			machineName := mc.Name
			u.waker.customRun = func(ctx context.Context) error {
				if wakeAgent != "" && s.tunnels != nil && s.tunnels.HasAgent(wakeAgent) {
					err := s.tunnels.InvokeWake(ctx, wakeAgent, machineName)
					if err == nil || wakeCmd == "" || !errors.Is(err, tunnel.ErrAgentOffline) {
						return err
					}
				}
				if wakeCmd == "" {
					return tunnel.ErrAgentOffline
				}
				return runWakeCommand(ctx, wakeCmd)
			}
		}
		if mc.SessionLeaseCommand != "" || mc.LeaseAgent != "" {
			u.leaser = newSessionLeaser(mc.SessionLeaseCommand)
			leaseAgent := mc.LeaseAgent
			leaseCmd := mc.SessionLeaseCommand
			machineName := mc.Name
			u.leaser.customRun = func(ctx context.Context, action, tabID string) error {
				if leaseAgent != "" && s.tunnels != nil && s.tunnels.HasAgent(leaseAgent) {
					err := s.tunnels.InvokeLease(ctx, leaseAgent, machineName, action, tabID)
					if err == nil || leaseCmd == "" || !errors.Is(err, tunnel.ErrAgentOffline) {
						return err
					}
				}
				if leaseCmd == "" {
					return tunnel.ErrAgentOffline
				}
				return runSessionLeaseCommand(ctx, leaseCmd, action, tabID)
			}
		}
		s.upstreams = append(s.upstreams, u)
		s.upstreamByName[mc.Name] = u
	}
}

// noteUpstreamHealthChanged 在任一上游健康翻转时重估全局。多台机器同时不可用
// 几乎不可能是多台上游同时宕机——2026-10-21 实测是门禁边缘到家里的整条覆盖网
// 单向中断，而两台上游本身都活着。只在进出「全红」时各记一行：平时单台抖动不打扰，
// 全红时直接给出排查方向，避免对着每台上游逐台误排。
func (s *Server) noteUpstreamHealthChanged() {
	down := make([]string, 0, len(s.upstreams))
	for _, u := range s.upstreams {
		if !u.netmon.healthy() {
			down = append(down, u.name)
		}
	}
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	allDown := len(s.upstreams) > 0 && len(down) == len(s.upstreams)
	switch {
	case allDown && !s.allDownNotified:
		s.allDownNotified = true
		log.Printf("上游机器全部不可用(n=%d, machines=%s)：多台同时失联优先排查门禁出口/覆盖网，而非逐台重启上游",
			len(down), strings.Join(down, ","))
	case !allDown && s.allDownNotified:
		s.allDownNotified = false
		log.Printf("上游机器恢复可用(healthy=%d/%d)", len(s.upstreams)-len(down), len(s.upstreams))
	}
}

// primaryUpstream 是默认机器：门禁自身指标与浏览器上报（与机器无关）挂在这一份下。
func (s *Server) primaryUpstream() *upstream {
	if len(s.upstreams) == 0 {
		return nil
	}
	return s.upstreams[0]
}

// New 构造服务。
func New(cfg Config) (*Server, error) {
	if cfg.AuthMode == "oidc" {
		cfg.AuthMode = "sso"
	}
	if cfg.AuthMode == "" {
		cfg.AuthMode = "local"
		if cfg.SupabaseURL != "" {
			cfg.AuthMode = "supabase"
		}
	}
	if len(cfg.Machines) == 0 || len(cfg.AllowedEmails) == 0 || cfg.SessionTTL < time.Second || cfg.DataDir == "" {
		return nil, fmt.Errorf("incomplete server configuration")
	}
	cfg.SSOEnabled = cfg.SSOEnabled || cfg.AuthMode == "sso"
	if cfg.SSOEnabled {
		if cfg.SSO.EmailClaim == "" {
			cfg.SSO.EmailClaim = "email"
		}
		cfg.SSO.Scopes = parseSSOScopes(strings.Join(cfg.SSO.Scopes, " "))
		if err := cfg.SSO.validate(); err != nil {
			return nil, err
		}
		if cfg.EdgeRoutingEnabled() && !cfg.CookieSecure {
			return nil, fmt.Errorf("SSO edge routing requires secure cookies")
		}
		if !cfg.EdgeRoutingEnabled() {
			origin, err := parsePublicURL(cfg.PublicURL)
			if err != nil {
				return nil, err
			}
			if origin.Scheme == "https" && !cfg.CookieSecure {
				return nil, fmt.Errorf("HTTPS requires secure cookies")
			}
		}
	}
	var verifier TokenVerifier
	var passkeys *localPasskeys
	var passwords *passwordGuard
	var oidc *oidcClient
	var key []byte
	var err error
	switch cfg.AuthMode {
	case "supabase":
		verifier, err = authkit.New(cfg.Auth)
		if err != nil {
			return nil, err
		}
		derived := sha256.Sum256(append([]byte("shellgate-session:v1:"), cfg.Auth.Secret...))
		key = derived[:]
	case "sso":
		origin := strings.TrimRight(cfg.PublicURL, "/")
		if cfg.EdgeRoutingEnabled() {
			origin = cfg.ApexOrigin()
		}
		derived := sha256.Sum256([]byte("shellgate-sso:v1:" + cfg.SSO.Issuer + "\x00" + cfg.SSO.ClientID + "\x00" + origin + "\x00" + cfg.SSO.ClientSecret))
		key = derived[:]
	case "local":
		origin, err := parsePublicURL(cfg.PublicURL)
		if err != nil {
			return nil, err
		}
		if origin.Scheme == "https" && !cfg.CookieSecure {
			return nil, fmt.Errorf("HTTPS requires secure cookies")
		}
		passkeys, err = newLocalPasskeys(cfg.PublicURL)
		if err != nil {
			return nil, err
		}
		passwords, err = newPasswordGuard()
		if err != nil {
			return nil, err
		}
		key, err = loadSessionKey(cfg.DataDir)
		if err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unsupported authentication adapter")
	}
	if cfg.SSOEnabled {
		oidc = newOIDCClient(cfg.SSO)
	}
	sessionVerifier, err := authkit.New(authkit.Config{Secret: key, Issuers: []string{"shellgate-session"}, Audience: "shellgate"})
	if err != nil {
		return nil, err
	}
	st, err := store.Open(cfg.DatabaseURL)
	if err != nil {
		return nil, err
	}
	if cfg.LegacySQLitePath != "" {
		imported, migErr := st.ImportFromSQLite(cfg.LegacySQLitePath)
		if migErr != nil {
			_ = st.Close()
			return nil, fmt.Errorf("导入旧 SQLite 失败: %w", migErr)
		}
		if imported {
			log.Printf("已从 %s 导入 Tab/预置到共享库", cfg.LegacySQLitePath)
		}
	}
	totpCipher, err := loadTOTPCipher(cfg.DataDir, key, st)
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	st.Defaults = cfg.DefaultPresets
	tabs, err := newTabStore(st)
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	var tunnels *tunnel.Registry
	if len(cfg.AgentTokens) > 0 {
		tunnels = tunnel.NewRegistry(cfg.AgentTokens)
	}
	s := &Server{
		cfg:             cfg,
		verifier:        verifier,
		sessionSecret:   key,
		sessionIssuer:   "shellgate-session",
		sessionAudience: "shellgate",
		sessionVerifier: sessionVerifier,
		passkeys:        passkeys,
		passwords:       passwords,
		oidc:            oidc,
		totpCipher:      totpCipher,
		store:           st,
		tabs:            tabs,
		tunnels:         tunnels,
		ready:           true,
	}
	s.initUpstreams()
	if err := s.reacquireSessionLeases(); err != nil {
		_ = st.Close()
		return nil, err
	}
	for _, u := range s.upstreams {
		u.netmon.startLoop()
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	serveFavicon := func(ct string, data []byte) http.HandlerFunc {
		sum := sha256.Sum256(data)
		etag := `"` + hex.EncodeToString(sum[:8]) + `"`
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Content-Type", ct)
			w.Header().Set("ETag", etag)
			w.Header().Set("Cache-Control", "public, max-age=3600")
			_, _ = w.Write(data)
		}
	}
	mux.HandleFunc("GET /favicon.svg", serveFavicon("image/svg+xml; charset=utf-8", []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="-20 -20 168 168" fill="none"><rect x="-20" y="-20" width="168" height="168" fill="#FFFFFF"/><path fill="#16A34A" d="M 98.36 28.64 A 50 50 0 1 0 47.47 111.53 L 73.34 85.66 A 24 24 0 1 1 79.97 47.03 Z"/><polygon fill="#1E293B" points="115,56 115,114 57,114"/></svg>`)))
	mux.HandleFunc("GET /favicon.png", serveFavicon("image/png", faviconPNG))
	mux.HandleFunc("GET /login", s.handleLogin)
	mux.HandleFunc("GET /api/config", s.handleConfig)
	mux.HandleFunc("GET /api/edge-probe", s.handleEdgeProbe)
	mux.HandleFunc("OPTIONS /api/edge-probe", s.handleEdgeProbe)
	mux.HandleFunc("GET /api/machines", s.handleMachines)
	mux.HandleFunc("POST /api/machines/{name}/ready", s.handleMachineReady)
	mux.HandleFunc("GET "+tunnel.TunnelPath, s.handleAgentTunnel)
	mux.HandleFunc("POST /api/session", s.handleSession)
	if s.oidc != nil {
		mux.HandleFunc("GET /api/sso/login", s.handleSSOLogin)
		mux.HandleFunc("GET /api/sso/callback", s.handleSSOCallback)
	}
	if s.passkeys != nil {
		mux.HandleFunc("POST /api/password/register", s.handlePasswordRegister)
		mux.HandleFunc("POST /api/password/login", s.handlePasswordLogin)
		mux.HandleFunc("POST /api/passkeys/register/begin", s.handlePasskeyRegisterBegin)
		mux.HandleFunc("POST /api/passkeys/register/finish", s.handlePasskeyRegisterFinish)
		mux.HandleFunc("POST /api/passkeys/login/begin", s.handlePasskeyLoginBegin)
		mux.HandleFunc("POST /api/passkeys/login/finish", s.handlePasskeyLoginFinish)
	}
	mux.HandleFunc("GET /api/totp", s.handleTOTPStatus)
	mux.HandleFunc("POST /api/totp/setup", s.handleTOTPSetup)
	mux.HandleFunc("POST /api/totp/enable", s.handleTOTPEnable)
	mux.HandleFunc("POST /api/totp/disable", s.handleTOTPChange)
	mux.HandleFunc("POST /api/totp/recovery", s.handleTOTPChange)
	mux.HandleFunc("GET /api/totp/pending", s.handleTOTPPending)
	mux.HandleFunc("POST /api/totp/verify", s.handleTOTPVerify)
	mux.HandleFunc("POST /logout", s.handleLogout)
	mux.HandleFunc("GET /logout", s.handleLogout)
	mux.HandleFunc("GET /api/presets", s.handleListPresets)
	mux.HandleFunc("POST /api/presets", s.handleCreatePreset)
	mux.HandleFunc("PUT /api/presets/{id}", s.handleUpdatePreset)
	mux.HandleFunc("DELETE /api/presets/{id}", s.handleDeletePreset)
	mux.HandleFunc("POST /api/tabs", s.handleCreateTab)
	mux.HandleFunc("GET /api/tabs", s.handleListTabs)
	mux.HandleFunc("DELETE /api/tabs/{id}", s.handleDeleteTab)
	mux.HandleFunc("GET /api/netmon", s.handleNetmon)
	mux.HandleFunc("GET /api/netmon/ping", s.handleNetmonPing)
	mux.HandleFunc("POST /api/netmon/sample", s.handleNetmonSample)
	mux.HandleFunc("GET /assets/{name}", serveFrontendAsset)
	mux.HandleFunc("GET /__shellgate/enhance.js", s.handleEnhanceJS)
	mux.HandleFunc("GET /__shellgate/external-auth.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		_, _ = w.Write(externalAuthJS)
	})
	mux.HandleFunc("POST /__shellgate/debug-log", s.handleDebugLog)
	mux.HandleFunc("/", s.handleRoot)

	s.httpSrv = &http.Server{
		Addr:              cfg.Listen,
		Handler:           s.protectRequests(s.stripClientAuthHeader(mux)),
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    32 << 10,
		ReadHeaderTimeout: 10 * time.Second,
	}
	return s, nil
}

// reacquireSessionLeases 在门禁重启后为库里仍在的 Mac Tab 重新申请睡眠租约。
// 失败只记日志：Tab 目录仍保留，用户下次主动用 Mac 时再走唤醒/租约路径。
func (s *Server) reacquireSessionLeases() error {
	tabs, err := s.tabs.All()
	if err != nil {
		return err
	}
	for _, tab := range tabs {
		u := s.upstreamByName[tab.Machine]
		if u == nil || u.leaser == nil {
			continue
		}
		if err := u.leaser.acquire(context.Background(), tab.ID); err != nil {
			log.Printf("重启后补申请 Mac 睡眠租约失败 machine=%s tab=%s: %v", tab.Machine, tab.ID, err)
		}
	}
	return nil
}

// ListenAndServe 启动 HTTP 服务。
func (s *Server) ListenAndServe() error {
	ln, err := net.Listen("tcp", s.cfg.Listen)
	if err != nil {
		return err
	}
	return s.httpSrv.Serve(ln)
}

// Shutdown 优雅关闭。
func (s *Server) Shutdown() error {
	s.mu.Lock()
	s.ready = false
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, u := range s.upstreams {
		u.netmon.stopLoop()
		u.netmon.closeConnections()
		if rp, ok := u.proxy.(*httputil.ReverseProxy); ok {
			if tr, ok := rp.Transport.(*http.Transport); ok {
				tr.CloseIdleConnections()
			}
		}
	}
	if s.tunnels != nil {
		s.tunnels.Close()
	}
	if s.oidc != nil {
		s.oidc.http.CloseIdleConnections()
	}
	if s.presence != nil {
		s.presence.client.CloseIdleConnections()
	}
	err := s.httpSrv.Shutdown(ctx)
	for _, u := range s.upstreams {
		if u.leaser != nil {
			u.leaser.shutdown()
		}
	}
	s.wg.Wait()
	return errors.Join(err, s.store.Close())
}

func (s *Server) stripClientAuthHeader(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del(authHeaderName)
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	ready := s.ready
	s.mu.RUnlock()
	if !ready {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "starting"})
		return
	}
	if s.store != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := s.store.Ping(ctx); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "starting"})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "running"})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	// 与工作台同口径：禁止嵌进终端 iframe，否则已登录时 302 到 / 会再画一套顶栏。
	denyFraming(w)
	if _, err := s.identityFromCookieErr(r); err == nil {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	} else if !errors.Is(err, authkit.ErrInvalidToken) {
		http.Error(w, "Authentication is unavailable. Please try again.", http.StatusServiceUnavailable)
		return
	}
	// Passkey 只在 apex origin；边缘未登录时跳回登录入口。
	if s.cfg.EdgeRoutingEnabled() && s.cfg.IsEdgeHost(r.Host) {
		http.Redirect(w, r, s.cfg.ApexOrigin()+"/login", http.StatusFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(loginHTML)
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{
		"authMode":    s.cfg.AuthMode,
		"ssoEnabled":  s.oidc != nil,
		"supabaseUrl": s.cfg.SupabaseURL,
		"anonKey":     s.cfg.SupabaseAnon,
	}
	if s.oidc != nil {
		out["ssoIssuer"] = s.cfg.SSO.Issuer
	}
	if s.cfg.EdgeRoutingEnabled() {
		out["apexOrigin"] = s.cfg.ApexOrigin()
		edges := make([]map[string]string, 0, len(s.cfg.Edges))
		for _, e := range s.cfg.Edges {
			edges = append(edges, map[string]string{
				"name":   e.Name,
				"host":   e.Host,
				"origin": "https://" + e.Host,
			})
		}
		out["edges"] = edges
	}
	writeJSON(w, http.StatusOK, out)
}

// handleEdgeProbe 供浏览器跨边缘测 RTT；不鉴权、无 Cookie。CORS 仅放行 apex 与已配置边缘。
func (s *Server) handleEdgeProbe(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.EdgeRoutingEnabled() {
		http.NotFound(w, r)
		return
	}
	origin := r.Header.Get("Origin")
	if origin != "" {
		if !s.cfg.edgeProbeAllowedOrigin(origin) {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Vary", "Origin")
		w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
		w.Header().Set("Access-Control-Max-Age", "600")
	}
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// machineView 是 /api/machines 的单个条目。机器目录由服务端下发（含展示名），
// 客户端不内置任何机器名--新增机器后所有客户端不刷新即可见。
// LastError 是最近一次探测失败文本（超时 / 拒绝 / 407 等），健康时为空，
// 便于在面板或 curl 里直接区分死法，不必再翻网关日志。
type machineView struct {
	Name       string `json:"name"`
	Target     string `json:"target"`
	Default    bool   `json:"default"`
	Healthy    bool   `json:"healthy"`
	FailStreak int    `json:"failStreak"`
	LastError  string `json:"lastError,omitempty"`
	Wakeable   bool   `json:"wakeable"`
	Transport  string `json:"transport,omitempty"`
}

func (s *Server) handleAgentTunnel(w http.ResponseWriter, r *http.Request) {
	if s.tunnels == nil {
		http.NotFound(w, r)
		return
	}
	s.tunnels.HandleUpgrade(w, r)
}

// handleMachines 返回全部上游机器列表（登录态保护）。
func (s *Server) handleMachines(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireIdentity(w, r); !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	defaultName := s.cfg.DefaultMachineName()
	out := make([]machineView, 0, len(s.upstreams))
	for _, u := range s.upstreams {
		transport := "direct"
		if u.agentName != "" && s.tunnels != nil && s.tunnels.HasAgent(u.agentName) {
			transport = "tunnel"
		}
		healthy, streak, lastErr := u.netmon.healthSummary()
		out = append(out, machineView{
			Name:       u.name,
			Target:     targetDisplay(u.target),
			Default:    u.name == defaultName,
			Healthy:    healthy,
			FailStreak: streak,
			LastError:  lastErr,
			Wakeable:   u.waker != nil,
			Transport:  transport,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"machines": out})
}

func (s *Server) handleMachineReady(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireIdentity(w, r); !ok {
		return
	}
	name := r.PathValue("name")
	u, ok := s.upstreamByName[name]
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "Machine not found: " + name})
		return
	}
	woke, err := u.ensureReady(r.Context())
	if err != nil {
		log.Printf("自动唤醒上游失败 machine=%s: %v", name, err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"message": wakeFailureMessage(name, err),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ready": true, "woke": woke})
}

func (u *upstream) ensureReady(ctx context.Context) (bool, error) {
	if u.waker == nil {
		return false, nil
	}
	return u.waker.ensureReady(ctx)
}

func (s *Server) handleRoot(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if path == "/login" || strings.HasPrefix(path, "/api/") || path == "/healthz" || path == "/logout" {
		http.NotFound(w, r)
		return
	}
	id, err := s.identityFromCookieErr(r)
	if errors.Is(err, authkit.ErrInvalidToken) {
		s.redirectToLogin(w, r)
		return
	}
	if err != nil {
		http.Error(w, "Authentication is unavailable. Please try again.", http.StatusServiceUnavailable)
		return
	}
	if strings.HasPrefix(path, "/t/") {
		// apex 不承载终端反代：强制回选路页，避免长连接粘在登录入口主机上。
		if s.cfg.EdgeRoutingEnabled() && s.cfg.IsApexHost(r.Host) {
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		s.handleTermProxy(w, r, id.Email)
		return
	}
	if path != "/" {
		http.NotFound(w, r)
		return
	}
	// 终端 iframe 的 src 若误成空 path（拼出 "?rendererType=…"），浏览器会解析成
	// 当前页的 /?…，于是工作台被嵌进 iframe，顶栏出现「双层 title bar」。
	// 顶层打开仍正常；只拦 iframe/embed。/t/{id}/ 反代 ttyd 不受影响。
	if isEmbeddedDocumentRequest(r) {
		http.Error(w, "工作台不能嵌套在终端里", http.StatusForbidden)
		return
	}
	denyFraming(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if s.cfg.EdgeRoutingEnabled() && s.cfg.IsApexHost(r.Host) {
		_, _ = w.Write(edgePickHTML)
		return
	}
	_, _ = w.Write(workspaceHTML)
}

func (s *Server) redirectToLogin(w http.ResponseWriter, r *http.Request) {
	if s.cfg.EdgeRoutingEnabled() && s.cfg.IsEdgeHost(r.Host) {
		http.Redirect(w, r, s.cfg.ApexOrigin()+"/login", http.StatusFound)
		return
	}
	http.Redirect(w, r, "/login", http.StatusFound)
}

// denyFraming 禁止把登录页/工作台嵌进 iframe（双保险，配合 isEmbeddedDocumentRequest）。
func denyFraming(w http.ResponseWriter) {
	w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
	w.Header().Set("X-Frame-Options", "DENY")
}

// isEmbeddedDocumentRequest 识别浏览器把本响应当 iframe/embed 文档加载的请求。
func isEmbeddedDocumentRequest(r *http.Request) bool {
	switch strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Dest"))) {
	case "iframe", "embed", "object":
		return true
	default:
		return false
	}
}

// serveFrontendAsset serves the Vite-generated, content-hashed React assets.
func serveFrontendAsset(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" || strings.Contains(name, "/") {
		http.NotFound(w, r)
		return
	}
	body, err := frontendAssets.ReadFile("web/assets/" + name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	contentType := mime.TypeByExtension(path.Ext(name))
	if contentType == "" {
		contentType = http.DetectContentType(body)
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	_, _ = w.Write(body)
}

// handleEnhanceJS 提供终端增强脚本静态资源，同源加载不受 iframe 跨域限制。
func (s *Server) handleEnhanceJS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(enhanceJS)
}

func readJSON(r *http.Request, v any) (err error) {
	defer func() {
		if closeErr := r.Body.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("关闭请求正文: %w", closeErr))
		}
	}()
	dec := json.NewDecoder(io.LimitReader(r.Body, (1<<20)+1))
	if err := dec.Decode(v); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("expected exactly one JSON value")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
