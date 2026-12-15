// Command shell-gate runs the gateway and local operator tools.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/x0c/shell-gate/internal/server"
	"github.com/x0c/shell-gate/internal/server/store"
	"github.com/x0c/shell-gate/internal/tunnel"
	"github.com/x0c/shell-gate/internal/winpty"
)

var version = "dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		jsonOutput := false
		for _, arg := range os.Args[1:] {
			jsonOutput = jsonOutput || arg == "--json" || arg == "--json=true"
		}
		if jsonOutput {
			_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"ok": false, "error": map[string]string{"code": "request_failed", "message": err.Error()}})
		} else {
			log.Printf("%v", err)
		}
		os.Exit(1)
	}
}

func run(args []string) error {
	command := "serve"
	if len(args) > 0 {
		command = args[0]
		args = args[1:]
	}
	switch command {
	case "version", "--version":
		if len(args) == 1 && args[0] == "--json" {
			return json.NewEncoder(os.Stdout).Encode(map[string]any{"ok": true, "data": map[string]string{"version": version}})
		}
		if len(args) != 0 {
			return fmt.Errorf("unexpected version arguments")
		}
		fmt.Println(version)
		return nil
	case "help", "--help", "-h":
		fmt.Println("Usage: shell-gate [serve|agent|pty|version|doctor|invite|totp-reset]\n\nConfiguration: SHELL_PUBLIC_URL, SHELL_ALLOWED_EMAILS, SHELL_TTYD_URL.\nOptional storage: SHELL_DATA_DIR, SHELL_DATABASE_URL.\nReverse tunnel agent: shell-gate agent --name <agent> --gateways <url,...> --token-file <path> --ttyd <host:port|builtin>\nBuilt-in Windows ConPTY server: shell-gate pty --listen 127.0.0.1:7681 --shell auto\nInvite: shell-gate invite --email user@example.com [--ttl 1h] [--json]\nLost authenticator: shell-gate totp-reset --email user@example.com [--dry-run] [--json]")
		return nil
	case "agent":
		return runAgent(args)
	case "pty":
		return runPTY(args)
	case "serve", "doctor", "invite", "totp-reset":
	default:
		return fmt.Errorf("unknown command %q; run shell-gate help", command)
	}
	cfg, err := server.ConfigFromEnv()
	if err != nil {
		return fmt.Errorf("configuration: %w", err)
	}
	if command == "doctor" {
		flags := flag.NewFlagSet("doctor", flag.ContinueOnError)
		jsonOutput := flags.Bool("json", false, "structured output")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return fmt.Errorf("unexpected doctor arguments")
		}
		result := map[string]any{"version": version, "auth": cfg.AuthMode, "machines": len(cfg.Machines), "configuration": "valid"}
		if *jsonOutput {
			return json.NewEncoder(os.Stdout).Encode(map[string]any{"ok": true, "data": result})
		}
		fmt.Printf("ShellGate %s: configuration valid; %s authentication; %d terminal(s)\n", version, cfg.AuthMode, len(cfg.Machines))
		return nil
	}
	if command == "totp-reset" {
		flags := flag.NewFlagSet("totp-reset", flag.ContinueOnError)
		email := flags.String("email", "", "allowed account email")
		jsonOutput := flags.Bool("json", false, "structured output")
		dryRun := flags.Bool("dry-run", false, "validate without writing")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return fmt.Errorf("unexpected totp-reset arguments")
		}
		*email = strings.ToLower(strings.TrimSpace(*email))
		if _, ok := cfg.AllowedEmails[*email]; !ok {
			return fmt.Errorf("email must be in SHELL_ALLOWED_EMAILS")
		}
		result := map[string]string{"email": *email, "state": "planned"}
		if !*dryRun {
			st, err := store.Open(cfg.DatabaseURL)
			if err != nil {
				return err
			}
			defer func() { _ = st.Close() }()
			if err := st.ResetTOTP(*email); err != nil {
				return fmt.Errorf("reset two-factor authentication: %w", err)
			}
			result["state"] = "reset"
		}
		if *jsonOutput {
			return json.NewEncoder(os.Stdout).Encode(map[string]any{"ok": true, "data": result})
		}
		fmt.Printf("Two-factor reset for %s: %s.\n", *email, result["state"])
		return nil
	}
	if command == "invite" {
		flags := flag.NewFlagSet("invite", flag.ContinueOnError)
		email := flags.String("email", "", "allowed account email")
		ttl := flags.Duration("ttl", time.Hour, "invitation lifetime (up to 24h)")
		jsonOutput := flags.Bool("json", false, "structured output")
		dryRun := flags.Bool("dry-run", false, "validate without writing")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return fmt.Errorf("unexpected invite arguments")
		}
		if cfg.AuthMode != "local" {
			return fmt.Errorf("invitations require local authentication")
		}
		*email = strings.ToLower(strings.TrimSpace(*email))
		if _, ok := cfg.AllowedEmails[*email]; !ok {
			return fmt.Errorf("email must be in SHELL_ALLOWED_EMAILS")
		}
		if *ttl <= 0 || *ttl > 24*time.Hour {
			return fmt.Errorf("invitation lifetime must be positive and at most 24h")
		}
		result := map[string]any{"email": *email, "expiresIn": ttl.String(), "state": "planned"}
		if !*dryRun {
			st, err := store.Open(cfg.DatabaseURL)
			if err != nil {
				return err
			}
			defer func() { _ = st.Close() }()
			token, err := st.Invite(*email, *ttl)
			if err != nil {
				return err
			}
			result["token"] = token
			result["state"] = "created"
		}
		if *jsonOutput {
			return json.NewEncoder(os.Stdout).Encode(map[string]any{"ok": true, "data": result})
		}
		if *dryRun {
			fmt.Println("Invitation configuration is valid; no changes made.")
			return nil
		}
		fmt.Printf("Open %s/login and select Set up or recover an account.\nEmail: %s\nInvitation code: %s\nExpires in %s. Share privately; this code can be used once.\n", cfg.PublicURL, *email, result["token"], *ttl)
		return nil
	}
	if len(args) > 0 {
		return fmt.Errorf("serve does not accept arguments; configure with SHELL_* settings")
	}
	srv, err := server.New(cfg)
	if err != nil {
		return fmt.Errorf("create server: %w", err)
	}
	defer func() {
		if err := srv.Shutdown(); err != nil {
			log.Printf("shutdown: %v", err)
		}
	}()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errCh := make(chan error, 1)
	go func() { log.Printf("ShellGate %s listening on %s", version, cfg.Listen); errCh <- srv.ListenAndServe() }()
	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		return nil
	}
}

func envOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func ptyListenAddress(raw string) (string, error) {
	host, port, err := net.SplitHostPort(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("invalid PTY listen address: %w", err)
	}
	if strings.EqualFold(host, "localhost") {
		host = "127.0.0.1"
	}
	if !net.ParseIP(host).IsLoopback() {
		return "", errors.New("PTY listen address must be loopback; use agent --ttyd builtin for remote access")
	}
	return net.JoinHostPort(host, port), nil
}

func runPTY(args []string) error {
	flags := flag.NewFlagSet("pty", flag.ContinueOnError)
	listen := flags.String("listen", envOrDefault("SHELL_PTY_LISTEN", "127.0.0.1:7681"), "loopback listen address (host:port)")
	shell := flags.String("shell", envOrDefault("SHELL_PTY_SHELL", "auto"), "shell executable (auto, pwsh, powershell, cmd, or path)")
	cwd := flags.String("cwd", os.Getenv("SHELL_PTY_CWD"), "initial working directory (defaults to user home)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected pty arguments")
	}
	addr, err := ptyListenAddress(*listen)
	if err != nil {
		return err
	}
	ptyHandler, err := winpty.NewServer(winpty.Config{Shell: *shell, WorkDir: *cwd})
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	httpSrv := ptyHTTPServer(ctx, ptyHandler)
	errCh := make(chan error, 1)
	go func() {
		log.Printf("ShellGate PTY %s listening on %s (shell=%s)", version, ln.Addr().String(), *shell)
		errCh <- httpSrv.Serve(ln)
	}()
	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
		ptyHandler.Wait()
		return nil
	}
}

func ptyHTTPServer(ctx context.Context, handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
}

func runAgent(args []string) error {
	flags := flag.NewFlagSet("agent", flag.ContinueOnError)
	name := flags.String("name", os.Getenv("SHELL_AGENT_NAME"), "agent name")
	gatewaysRaw := flags.String("gateways", os.Getenv("SHELL_AGENT_GATEWAYS"), "comma-separated gateway base URLs")
	tokenFile := flags.String("token-file", os.Getenv("SHELL_AGENT_TOKEN_FILE"), "path to file containing agent bearer token")
	ttydAddr := flags.String("ttyd", os.Getenv("SHELL_AGENT_TTYD"), "local ttyd address (host:port, http://host:port, or builtin)")
	ptyShell := flags.String("shell", envOrDefault("SHELL_AGENT_SHELL", "auto"), "shell for --ttyd builtin (auto, pwsh, powershell, cmd, or path)")
	ptyCwd := flags.String("pty-cwd", os.Getenv("SHELL_AGENT_PTY_CWD"), "working directory for --ttyd builtin")
	presenceAddr := flags.String("presence", os.Getenv("SHELL_AGENT_PRESENCE"), "optional local presence address (host:port or http://host:port)")
	wakeRaw := flags.String("wake-hooks", os.Getenv("SHELL_AGENT_WAKE_HOOKS"), "optional comma-separated machine=/abs/wake-script")
	leaseRaw := flags.String("lease-hooks", os.Getenv("SHELL_AGENT_LEASE_HOOKS"), "optional comma-separated machine=/abs/lease-script")
	allowEnvProxy := flags.Bool("allow-env-proxy", false, "use HTTP(S)_PROXY environment variables when dialing gateways")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected agent arguments")
	}
	token := strings.TrimSpace(os.Getenv("SHELL_AGENT_TOKEN"))
	if strings.TrimSpace(*tokenFile) != "" {
		raw, err := os.ReadFile(strings.TrimSpace(*tokenFile))
		if err != nil {
			return fmt.Errorf("read token file: %w", err)
		}
		token = strings.TrimSpace(string(raw))
	}
	var gateways []string
	for _, part := range strings.Split(*gatewaysRaw, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			gateways = append(gateways, part)
		}
	}
	wakeHooks, err := tunnel.ParseMapping(*wakeRaw)
	if err != nil {
		return fmt.Errorf("wake-hooks: %w", err)
	}
	leaseHooks, err := tunnel.ParseMapping(*leaseRaw)
	if err != nil {
		return fmt.Errorf("lease-hooks: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg := tunnel.AgentConfig{
		Name:          *name,
		Gateways:      gateways,
		Token:         token,
		TTYDAddr:      strings.TrimSpace(*ttydAddr),
		PresenceAddr:  *presenceAddr,
		WakeHooks:     wakeHooks,
		LeaseHooks:    leaseHooks,
		AllowEnvProxy: *allowEnvProxy,
	}
	if strings.EqualFold(cfg.TTYDAddr, "builtin") {
		ptyHandler, err := winpty.NewServer(winpty.Config{Shell: *ptyShell, WorkDir: *ptyCwd, AllowCrossOriginWS: true})
		if err != nil {
			return fmt.Errorf("builtin pty: %w", err)
		}
		ln := winpty.NewTunnelListener(ctx)
		defer func() { _ = ln.Close() }()
		cfg.TTYDAddr = ""
		cfg.DialTTYD = ln.DialContext
		builtinSrv := ptyHTTPServer(ctx, ptyHandler)
		defer func() {
			if err := builtinSrv.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				log.Printf("builtin pty close failed: %v", err)
			}
			ptyHandler.Wait()
		}()
		go func() {
			log.Printf("ShellGate builtin PTY enabled over the agent tunnel (shell=%s)", *ptyShell)
			if err := builtinSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
				log.Printf("builtin pty server stopped: %v", err)
			}
		}()
	}
	agent, err := tunnel.NewAgent(cfg)
	if err != nil {
		return err
	}
	if err := agent.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}
