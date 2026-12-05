package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tengen-lab/gpufleet/internal/auth"
	"github.com/tengen-lab/gpufleet/internal/config"
)

func cmdToken(_ context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: gpufleet token <create|list|revoke> [flags]")
	}
	sub := args[0]
	fs := flag.NewFlagSet("token "+sub, flag.ContinueOnError)
	cfgPath := fs.String("config", "", "Path to gpufleet JSON config")
	stateFile := fs.String("state-file", "", "Override state.json path (derives auth.state.json next to it)")
	name := fs.String("name", "", "Human-readable name for the API key (for create)")
	scope := fs.String("scope", auth.ScopeFull, "Key scope: full or read (for create)")
	ttlDays := fs.Int("ttl-days", 0, "Expiration in days; 0 means non-expiring (for create)")
	id := fs.String("id", "", "Key ID to revoke (for revoke)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	if strings.TrimSpace(*stateFile) != "" {
		cfg.StateFile = strings.TrimSpace(*stateFile)
	}
	if strings.TrimSpace(cfg.StateFile) == "" {
		home, _ := os.UserHomeDir()
		if home != "" {
			cfg.StateFile = filepath.Join(home, ".config", "gpufleet", "state.json")
		} else {
			cfg.StateFile = "gpufleet.state.json"
		}
	}
	authStatePath := filepath.Join(filepath.Dir(cfg.StateFile), "auth.state.json")

	staticKeys, err := config.ResolveStaticAPIKeys(cfg.Auth, nil)
	if err != nil {
		return err
	}
	staticSpecs := make([]auth.StaticKeySpec, 0, len(staticKeys))
	for _, k := range staticKeys {
		staticSpecs = append(staticSpecs, auth.StaticKeySpec{Name: k.Name, Token: k.Token, Scope: k.Scope})
	}
	authSecret, _ := config.ResolveSecret(cfg.Auth.Secret, cfg.Auth.SecretRef, nil)

	mgr, err := auth.NewManager(auth.ManagerConfig{
		Enabled:       true,
		StatePath:     authStatePath,
		Secret:        authSecret,
		PublicURL:     cfg.Auth.PublicURL,
		AllowedEmails: cfg.Auth.AllowedEmails,
		StaticAPIKeys: staticSpecs,
	})
	if err != nil {
		return fmt.Errorf("init auth manager: %w", err)
	}

	switch sub {
	case "create":
		res, err := mgr.CreateAPIKey(auth.CreateAPIKeyRequest{
			Name:    *name,
			Scope:   *scope,
			TTLDays: *ttlDays,
		}, "cli")
		if err != nil {
			return err
		}
		return dumpJSON(res)
	case "list":
		return dumpJSON(map[string]any{"keys": mgr.ListAPIKeys()})
	case "revoke":
		if strings.TrimSpace(*id) == "" {
			return fmt.Errorf("--id is required for token revoke")
		}
		if err := mgr.RevokeAPIKey(*id); err != nil {
			return err
		}
		return dumpJSON(map[string]any{"ok": true, "revoked_id": strings.TrimSpace(*id)})
	default:
		return fmt.Errorf("unknown token subcommand %q (want create | list | revoke)", sub)
	}
}

func cmdAPI(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printAPIUsage()
		return nil
	}
	sub := args[0]
	fs := flag.NewFlagSet("api "+sub, flag.ContinueOnError)
	baseURLFlag := fs.String("url", "", "Control plane base URL (default $GPUFLEET_URL or http://127.0.0.1:8090)")
	apiKeyFlag := fs.String("api-key", "", "Agent API key (default $GPUFLEET_API_KEY)")
	timeout := fs.Duration("timeout", 60*time.Second, "HTTP request timeout")

	// Subcommand-specific flags registered cleanly before Parse.
	markdown := fs.Bool("markdown", false, "Print raw Markdown guide (for guide)")
	regions := fs.String("regions", "", "Comma-separated region list (for stock)")
	id := fs.String("id", "", "Node ID or API key ID (for node/action/release)")
	action := fs.String("action", "", "Node lifecycle action (for action)")
	provider := fs.String("provider", "autodl", "Provider: colab | autodl (for provision)")
	name := fs.String("name", "", "Node name (for provision)")
	role := fs.String("role", "actor", "Node role (for provision)")
	gpu := fs.String("gpu", "", "GPU spec or Colab GPU tier (for provision)")
	region := fs.String("region", "westDC2", "AutoDL region sign (for provision)")
	image := fs.String("image", "", "AutoDL image_uuid (for provision)")
	maxPrice := fs.Float64("max-price", 0, "Max CNY/hr price cap (for provision)")
	highMem := fs.Bool("high-mem", false, "Request Colab high-mem runtime (for provision)")
	joinTS := fs.Bool("join-tailscale", true, "Bootstrap node onto Tailscale (for provision)")
	tsTags := fs.String("tags", "", "Comma-separated Tailscale tags (for provision)")
	bootstrapCmd := fs.String("bootstrap-cmd", "", "Optional startup shell command (for provision)")
	filePath := fs.String("file", "", "Path to JSON payload file (for set-slots)")
	jsonRaw := fs.String("json", "", "Inline JSON payload (for set-slots)")

	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	baseURL := strings.TrimSpace(*baseURLFlag)
	if baseURL == "" {
		baseURL = strings.TrimSpace(os.Getenv("GPUFLEET_URL"))
	}
	if baseURL == "" {
		baseURL = "http://127.0.0.1:8090"
	}
	baseURL = strings.TrimRight(baseURL, "/")

	apiKey := strings.TrimSpace(*apiKeyFlag)
	if apiKey == "" {
		apiKey = strings.TrimSpace(os.Getenv("GPUFLEET_API_KEY"))
	}

	reqCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	client := &http.Client{Timeout: *timeout}
	doCall := func(method, apiPath string, body any, wantRaw bool) error {
		var bodyReader io.Reader
		if body != nil {
			raw, err := json.Marshal(body)
			if err != nil {
				return err
			}
			bodyReader = bytes.NewReader(raw)
		}
		req, err := http.NewRequestWithContext(reqCtx, method, baseURL+apiPath, bodyReader)
		if err != nil {
			return err
		}
		if wantRaw {
			req.Header.Set("Accept", "text/markdown, application/json")
		} else {
			req.Header.Set("Accept", "application/json")
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		respBytes, err := io.ReadAll(resp.Body)
		if err != nil {
			return err
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			var errObj struct {
				Error string `json:"error"`
				Code  string `json:"code"`
			}
			if json.Unmarshal(respBytes, &errObj) == nil && errObj.Error != "" {
				if errObj.Code != "" {
					return fmt.Errorf("HTTP %d (%s): %s", resp.StatusCode, errObj.Code, errObj.Error)
				}
				return fmt.Errorf("HTTP %d: %s", resp.StatusCode, errObj.Error)
			}
			return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
		}
		if wantRaw || !json.Valid(respBytes) {
			fmt.Print(string(respBytes))
			if len(respBytes) > 0 && respBytes[len(respBytes)-1] != '\n' {
				fmt.Println()
			}
			return nil
		}
		var pretty bytes.Buffer
		if err := json.Indent(&pretty, respBytes, "", "  "); err != nil {
			fmt.Println(string(respBytes))
			return nil
		}
		fmt.Println(pretty.String())
		return nil
	}

	switch sub {
	case "guide":
		path := "/api/v1/agent-guide"
		if *markdown {
			path += "?format=markdown"
		}
		return doCall(http.MethodGet, path, nil, *markdown)
	case "overview":
		return doCall(http.MethodGet, "/api/v1/overview", nil, false)
	case "nodes":
		return doCall(http.MethodGet, "/api/v1/nodes", nil, false)
	case "node":
		if strings.TrimSpace(*id) == "" {
			return fmt.Errorf("--id is required for api node")
		}
		return doCall(http.MethodGet, "/api/v1/nodes/"+url.PathEscape(strings.TrimSpace(*id)), nil, false)
	case "stock":
		path := "/api/v1/pools/stock"
		if strings.TrimSpace(*regions) != "" {
			path += "?regions=" + url.QueryEscape(strings.TrimSpace(*regions))
		}
		return doCall(http.MethodGet, path, nil, false)
	case "slots":
		return doCall(http.MethodGet, "/api/v1/slots", nil, false)
	case "set-slots":
		raw := strings.TrimSpace(*jsonRaw)
		if raw == "" && strings.TrimSpace(*filePath) != "" {
			b, err := os.ReadFile(strings.TrimSpace(*filePath))
			if err != nil {
				return err
			}
			raw = strings.TrimSpace(string(b))
		}
		if raw == "" {
			return fmt.Errorf("either --file or --json is required for api set-slots")
		}
		var payload any
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			return fmt.Errorf("invalid slots JSON: %w", err)
		}
		if arr, isArr := payload.([]any); isArr {
			payload = map[string]any{"slots": arr}
		}
		return doCall(http.MethodPut, "/api/v1/slots", payload, false)
	case "provision":
		if strings.TrimSpace(*gpu) == "" {
			return fmt.Errorf("--gpu is required for api provision (e.g. v-48g or T4)")
		}
		var tags []string
		for _, t := range strings.Split(*tsTags, ",") {
			if s := strings.TrimSpace(t); s != "" {
				tags = append(tags, s)
			}
		}
		payload := map[string]any{
			"provider":              strings.TrimSpace(*provider),
			"name":                  strings.TrimSpace(*name),
			"role":                  strings.TrimSpace(*role),
			"gpu_spec":              strings.TrimSpace(*gpu),
			"region":                strings.TrimSpace(*region),
			"image_uuid":            strings.TrimSpace(*image),
			"max_price_yuan_per_hr": *maxPrice,
			"high_mem":              *highMem,
			"join_tailscale":        *joinTS,
			"tailscale_tags":        tags,
			"bootstrap_cmd":         *bootstrapCmd,
		}
		return doCall(http.MethodPost, "/api/v1/nodes/provision", payload, false)
	case "action":
		if strings.TrimSpace(*id) == "" || strings.TrimSpace(*action) == "" {
			return fmt.Errorf("--id and --action are required for api action")
		}
		return doCall(http.MethodPost, "/api/v1/nodes/"+url.PathEscape(strings.TrimSpace(*id))+"/action", map[string]string{
			"action": strings.TrimSpace(*action),
		}, false)
	case "release":
		if strings.TrimSpace(*id) == "" {
			return fmt.Errorf("--id is required for api release")
		}
		return doCall(http.MethodDelete, "/api/v1/nodes/"+url.PathEscape(strings.TrimSpace(*id)), nil, false)
	case "reconcile":
		return doCall(http.MethodPost, "/api/v1/reconcile", nil, false)
	case "events":
		return doCall(http.MethodGet, "/api/v1/events/recent", nil, false)
	default:
		printAPIUsage()
		return fmt.Errorf("unknown api subcommand %q", sub)
	}
}

func printAPIUsage() {
	fmt.Println(`gpufleet api - Agent/automation HTTP client against a running gpufleet server

Environment:
  GPUFLEET_URL       Target server base URL (default http://127.0.0.1:8090)
  GPUFLEET_API_KEY   Bearer token (gpf_... or static key)

Subcommands:
  guide [--markdown]                  Fetch /api/v1/agent-guide
  overview                            GET  /api/v1/overview
  nodes                               GET  /api/v1/nodes
  node --id <node-id>                 GET  /api/v1/nodes/{id}
  stock [--regions r1,r2]             GET  /api/v1/pools/stock
  slots                               GET  /api/v1/slots
  set-slots --file p | --json '{...}' PUT  /api/v1/slots
  provision --provider p --gpu g      POST /api/v1/nodes/provision
  action --id id --action act         POST /api/v1/nodes/{id}/action
  release --id <node-id>              DELETE /api/v1/nodes/{id}
  reconcile                           POST /api/v1/reconcile
  events                              GET  /api/v1/events/recent`)
}
