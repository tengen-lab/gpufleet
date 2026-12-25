package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/tengen-lab/gpufleet/internal/auth"
	"github.com/tengen-lab/gpufleet/internal/autodl"
	"github.com/tengen-lab/gpufleet/internal/colab"
	"github.com/tengen-lab/gpufleet/internal/config"
	"github.com/tengen-lab/gpufleet/internal/fleet"
	"github.com/tengen-lab/gpufleet/internal/server"
	"github.com/tengen-lab/gpufleet/internal/tailscale"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printUsage()
		return nil
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	switch args[0] {
	case "serve":
		return cmdServe(ctx, args[1:])
	case "status":
		return cmdStatus(ctx, args[1:])
	case "reconcile":
		return cmdReconcile(ctx, args[1:])
	case "colab":
		return cmdColab(ctx, args[1:])
	case "autodl":
		return cmdAutoDL(ctx, args[1:])
	case "tailscale":
		return cmdTailscale(ctx, args[1:])
	case "token":
		return cmdToken(ctx, args[1:])
	case "api":
		return cmdAPI(ctx, args[1:])
	default:
		printUsage()
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func printUsage() {
	fmt.Println(`gpufleet - Multi-cloud GPU resource, Colab CLI keepalive, AutoDL OpenAPI & Tailscale control plane

Commands:
  serve       Start HTTP/SSE API server & optional Web Console (--demo, --addr, --web-dir)
  status      Print aggregated provider balances, slots, and nodes JSON
  reconcile   Run one or continuous waterfall slot reconciliation pass
  token       Manage persistent agent API keys (create | list | revoke)
  api         Remote Agent HTTP CLI against a running server (guide | overview | nodes | provision | release ...)
  colab       Official colab CLI + MCP wrapper commands: usage | sessions | specs | keepalive
  autodl      AutoDL OpenAPI commands: balance | stock | instances | inspect | create | power-on | power-off | safe-release
  tailscale   Tailscale OAuth v2 commands: devices | mint-key | render-bootstrap`)
}

func newColabClient(cfg config.ColabConfig) *colab.CLIClient {
	opts := []colab.CLIOption{
		colab.WithMinProbeGap(time.Duration(cfg.MinProbeGapSec) * time.Second),
		colab.WithProvisionMode(cfg.ProvisionMode),
	}
	if strings.TrimSpace(cfg.MCPQuotaProject) != "" {
		opts = append(opts, colab.WithMCPQuotaProject(cfg.MCPQuotaProject, cfg.MCPEndpoint))
	}
	return colab.NewCLIClient(cfg.Bin, cfg.Auth, cfg.SessionsConfig, opts...)
}

func buildService(cfg config.Config, demo bool) (*fleet.Service, error) {
	var adClient *autodl.Client
	if tok, err := config.ResolveSecret(cfg.AutoDL.Token, cfg.AutoDL.TokenRef, nil); err == nil && tok != "" {
		adClient = autodl.NewClient(tok, autodl.WithBaseURL(cfg.AutoDL.BaseURL))
	} else {
		adClient = autodl.NewClient("", autodl.WithBaseURL(cfg.AutoDL.BaseURL))
	}

	var tsClient *tailscale.Client
	cid, _ := config.ResolveSecret(cfg.Tailscale.OAuthClientID, cfg.Tailscale.OAuthClientIDRef, nil)
	csec, _ := config.ResolveSecret(cfg.Tailscale.OAuthSecret, cfg.Tailscale.OAuthSecretRef, nil)
	tsClient = tailscale.NewClient(cfg.Tailscale.Tailnet, cid, csec, tailscale.WithBaseURL(cfg.Tailscale.BaseURL))

	colabCLI := newColabClient(cfg.Colab)

	return fleet.NewService(fleet.ServiceDeps{
		Config:    cfg,
		DemoMode:  demo,
		Colab:     colabCLI,
		AutoDL:    adClient,
		Tailscale: tsClient,
	}), nil
}

func cmdServe(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "Path to JSON config")
	addr := fs.String("addr", "", "HTTP listen address (default 127.0.0.1:8090)")
	webDir := fs.String("web-dir", "", "Optional built SPA directory (default web/dist)")
	demo := fs.Bool("demo", false, "Serve realistic interactive demo state without cloud credentials")
	requireAuth := fs.Bool("require-auth", false, "Enforce Resend email OTP authentication even in --demo mode")
	reconcileEvery := fs.Duration("reconcile-interval", 60*time.Second, "Background reconciliation interval (0 to disable)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	if *addr != "" {
		cfg.ListenAddr = *addr
		if strings.TrimSpace(os.Getenv("GPUFLEET_PUBLIC_URL")) == "" && cfg.Auth.PublicURL == "http://127.0.0.1:8090" {
			if strings.HasPrefix(*addr, ":") {
				cfg.Auth.PublicURL = "http://127.0.0.1" + *addr
			} else {
				cfg.Auth.PublicURL = "http://" + *addr
			}
		}
	}
	if *webDir != "" {
		cfg.WebDir = *webDir
	}

	svc, err := buildService(cfg, *demo)
	if err != nil {
		return err
	}

	authSecret, _ := config.ResolveSecret(cfg.Auth.Secret, cfg.Auth.SecretRef, nil)
	resendKey, _ := config.ResolveSecret(cfg.Auth.ResendAPIKey, cfg.Auth.ResendAPIKeyRef, nil)
	staticKeys, err := config.ResolveStaticAPIKeys(cfg.Auth, nil)
	if err != nil {
		return fmt.Errorf("resolve api keys: %w", err)
	}
	staticSpecs := make([]auth.StaticKeySpec, 0, len(staticKeys))
	for _, k := range staticKeys {
		staticSpecs = append(staticSpecs, auth.StaticKeySpec{Name: k.Name, Token: k.Token, Scope: k.Scope})
	}
	var authStatePath string
	if strings.TrimSpace(cfg.StateFile) != "" {
		authStatePath = filepath.Join(filepath.Dir(cfg.StateFile), "auth.state.json")
	}
	authEnabled := cfg.Auth.Enabled || *requireAuth || len(staticSpecs) > 0
	mailer := auth.NewResendMailer(resendKey, cfg.Auth.ResendFromEmail)
	authMgr, err := auth.NewManager(auth.ManagerConfig{
		Enabled:       authEnabled,
		DemoMode:      *demo,
		StatePath:     authStatePath,
		Secret:        authSecret,
		PublicURL:     cfg.Auth.PublicURL,
		AllowedEmails: cfg.Auth.AllowedEmails,
		StaticAPIKeys: staticSpecs,
		SessionTTL:    time.Duration(max(1, cfg.Auth.SessionTTLHours)) * time.Hour,
		Mailer:        mailer,
	})
	if err != nil {
		return fmt.Errorf("init auth manager: %w", err)
	}

	if *reconcileEvery > 0 && !*demo {
		go func() {
			ticker := time.NewTicker(*reconcileEvery)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					_ = svc.Reconcile(ctx)
				}
			}
		}()
	}

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           server.NewWithAuth(svc, cfg.WebDir, cfg.Tailscale.DefaultTags, authMgr).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		fmt.Printf("gpufleet control plane listening on http://%s (demo=%v auth=%v resend=%v)\n", cfg.ListenAddr, *demo, authEnabled, mailer.Configured())
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return httpSrv.Shutdown(shutCtx)
	case err := <-errCh:
		return err
	}
}

func cmdStatus(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "Path to JSON config")
	demo := fs.Bool("demo", false, "Use demo state")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	svc, err := buildService(cfg, *demo)
	if err != nil {
		return err
	}
	return dumpJSON(map[string]any{
		"overview": svc.Overview(ctx),
		"nodes":    svc.Nodes(ctx),
		"slots":    svc.Slots(),
	})
}

func cmdReconcile(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("reconcile", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "Path to JSON config")
	demo := fs.Bool("demo", false, "Use demo mode")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	svc, err := buildService(cfg, *demo)
	if err != nil {
		return err
	}
	return dumpJSON(svc.Reconcile(ctx))
}

func cmdColab(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: gpufleet colab <usage|sessions|specs|keepalive>")
	}
	fs := flag.NewFlagSet("colab", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "Path to gpufleet JSON config")
	colabCfg := fs.String("sessions-config", "", "Path to colab sessions.json")
	mcpProject := fs.String("mcp-project", "", "Optional GCP quota project ID for official Colab MCP")
	session := fs.String("session", "", "Session name (for keepalive)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	if *colabCfg != "" {
		cfg.Colab.SessionsConfig = *colabCfg
	}
	if *mcpProject != "" {
		cfg.Colab.MCPQuotaProject = *mcpProject
	}
	cli := newColabClient(cfg.Colab)

	switch args[0] {
	case "usage":
		u, err := cli.Usage(ctx)
		if err != nil {
			return err
		}
		return dumpJSON(u)
	case "sessions":
		s, err := cli.Sessions(ctx)
		if err != nil {
			return err
		}
		return dumpJSON(s)
	case "specs":
		sp, err := cli.ListRuntimeSpecs(ctx)
		if err != nil {
			return err
		}
		return dumpJSON(sp)
	case "keepalive":
		if *session == "" {
			return fmt.Errorf("--session is required for colab keepalive")
		}
		sup := colab.NewKeepaliveSupervisor(cli, colab.KeepaliveConfig{})
		return dumpJSON(sup.Tick(ctx, *session, true))
	default:
		return fmt.Errorf("unknown colab subcommand %q", args[0])
	}
}

func cmdAutoDL(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: gpufleet autodl <balance|stock|instances|inspect|create|power-on|power-off|safe-release>")
	}
	fs := flag.NewFlagSet("autodl", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "Path to gpufleet JSON config")
	regions := fs.String("regions", "", "Comma-separated region signs")
	uuid := fs.String("uuid", "", "Instance Pro UUID")
	gpu := fs.String("gpu", "v-48g", "AutoDL gpu_spec_uuid for create")
	image := fs.String("image", "", "AutoDL image_uuid")
	name := fs.String("name", "gpufleet-node", "Instance name")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	tok, err := config.ResolveSecret(cfg.AutoDL.Token, cfg.AutoDL.TokenRef, nil)
	if err != nil {
		return err
	}
	client := autodl.NewClient(tok, autodl.WithBaseURL(cfg.AutoDL.BaseURL))

	switch args[0] {
	case "balance":
		bal, err := client.GetWalletBalance(ctx)
		if err != nil {
			return err
		}
		return dumpJSON(map[string]any{
			"available_yuan": bal.AvailableYuan(),
			"voucher_yuan":   bal.VoucherYuan(),
			"raw":            bal,
		})
	case "stock":
		regList := cfg.AutoDL.DefaultRegions
		if strings.TrimSpace(*regions) != "" {
			regList = strings.Split(*regions, ",")
		}
		items, err := client.ScanRegionsStock(ctx, regList, autodl.RegionGPUStockRequest{})
		if err != nil {
			return err
		}
		return dumpJSON(items)
	case "instances":
		items, err := client.ListAllInstancesPro(ctx)
		if err != nil {
			return err
		}
		return dumpJSON(items)
	case "inspect":
		snap, err := client.GetInstanceProSnapshot(ctx, *uuid)
		if err != nil {
			return err
		}
		return dumpJSON(snap)
	case "create":
		regList := cfg.AutoDL.DefaultRegions
		if strings.TrimSpace(*regions) != "" {
			regList = strings.Split(*regions, ",")
		}
		img := *image
		if img == "" {
			img = cfg.AutoDL.DefaultImage
		}
		id, err := client.CreateInstancePro(ctx, autodl.CreateInstanceProRequest{
			DataCenterList:  regList,
			ReqGPUAmount:    1,
			GPUSpecUUID:     *gpu,
			ImageUUID:       img,
			CUDAVersionFrom: 118,
			InstanceName:    *name,
		})
		if err != nil {
			return err
		}
		return dumpJSON(map[string]string{"instance_uuid": id})
	case "power-on":
		res, err := client.PowerOnInstancePro(ctx, *uuid, "")
		if err != nil {
			return err
		}
		return dumpJSON(res)
	case "power-off":
		if err := client.PowerOffInstancePro(ctx, *uuid); err != nil {
			return err
		}
		return dumpJSON(map[string]any{"ok": true})
	case "safe-release":
		steps, err := client.SafeReleaseInstancePro(ctx, *uuid, 3*time.Second, nil)
		if err != nil {
			return err
		}
		return dumpJSON(map[string]any{"ok": true, "steps": steps})
	default:
		return fmt.Errorf("unknown autodl subcommand %q", args[0])
	}
}

func cmdTailscale(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: gpufleet tailscale <devices|mint-key|render-bootstrap>")
	}
	fs := flag.NewFlagSet("tailscale", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "Path to gpufleet JSON config")
	hostname := fs.String("hostname", "gpufleet-worker", "Node hostname on tailnet")
	tags := fs.String("tags", "tag:homelab", "Comma-separated ACL tags")
	preview := fs.Bool("preview", true, "Render placeholder authkey in script")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	var tagList []string
	for _, t := range strings.Split(*tags, ",") {
		if s := strings.TrimSpace(t); s != "" {
			tagList = append(tagList, s)
		}
	}

	if args[0] == "render-bootstrap" {
		script := tailscale.RenderBootstrapScript(tailscale.BootstrapParams{
			Hostname:        *hostname,
			Tags:            tagList,
			SOCKS5Port:      cfg.Tailscale.SOCKS5Port,
			HTTPProxyPort:   cfg.Tailscale.HTTPProxyPort,
			PreferUserspace: true,
		}, *preview)
		fmt.Print(script)
		return nil
	}

	cid, err := config.ResolveSecret(cfg.Tailscale.OAuthClientID, cfg.Tailscale.OAuthClientIDRef, nil)
	if err != nil {
		return err
	}
	csec, err := config.ResolveSecret(cfg.Tailscale.OAuthSecret, cfg.Tailscale.OAuthSecretRef, nil)
	if err != nil {
		return err
	}
	ts := tailscale.NewClient(cfg.Tailscale.Tailnet, cid, csec, tailscale.WithBaseURL(cfg.Tailscale.BaseURL))

	switch args[0] {
	case "devices":
		devs, err := ts.ListDevices(ctx)
		if err != nil {
			return err
		}
		return dumpJSON(devs)
	case "mint-key":
		mk, err := ts.MintAuthKey(ctx, tailscale.MintKeyRequest{
			Description:   "gpufleet cli " + *hostname,
			Tags:          tagList,
			ExpirySeconds: cfg.Tailscale.AuthKeyExpirySec,
			Ephemeral:     true,
			Preauthorized: true,
		})
		if err != nil {
			return err
		}
		return dumpJSON(map[string]any{"id": mk.ID, "created": mk.Created, "expires": mk.Expires, "ephemeral": mk.Ephemeral})
	default:
		return fmt.Errorf("unknown tailscale subcommand %q", args[0])
	}
}

func dumpJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
