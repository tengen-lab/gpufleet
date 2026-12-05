package server

import (
	"fmt"
	"net/http"
	"strings"
)

type agentEndpointDoc struct {
	Method      string `json:"method"`
	Path        string `json:"path"`
	Scope       string `json:"scope"` // "public" | "read" | "full"
	Summary     string `json:"summary"`
	RequestBody string `json:"request_body,omitempty"`
}

type agentGuidePayload struct {
	OK           bool               `json:"ok"`
	Version      string             `json:"version"`
	BaseURL      string             `json:"base_url"`
	Auth         map[string]any     `json:"auth"`
	SafetyRules  []string           `json:"safety_rules"`
	Endpoints    []agentEndpointDoc `json:"endpoints"`
	CurlExamples []string           `json:"curl_examples"`
	CLIExamples  []string           `json:"cli_examples"`
	Markdown     string             `json:"markdown"`
}

func (s *Server) requestBaseURL(r *http.Request) string {
	if r != nil && strings.TrimSpace(r.Host) != "" {
		scheme := "http"
		if isSecureRequest(r) {
			scheme = "https"
		}
		return scheme + "://" + strings.TrimSpace(r.Host)
	}
	if s.auth != nil && strings.TrimSpace(s.auth.PublicURL()) != "" {
		return strings.TrimRight(s.auth.PublicURL(), "/")
	}
	return "http://127.0.0.1:8090"
}

func (s *Server) handleAgentGuide(w http.ResponseWriter, r *http.Request) {
	baseURL := s.requestBaseURL(r)
	authEnabled := s.auth != nil && s.auth.Enabled()

	safety := []string{
		"Colab operations strictly execute through the official colab CLI subprocess (COLAB_CLI_ASSIGN_RETRIES=0, 15m grid pacing, 403/412/429 hard circuit breaker); never bypass to undocumented colab web endpoints.",
		"Never call stop aggressively on active Colab sessions; keepalive structurally lacks stop permission.",
		"Use DELETE /api/v1/nodes/{id} or POST /api/v1/nodes/{id}/action {\"action\":\"safe_release\"} instead of abrupt termination; AutoDL nodes transition power_off -> shutdown -> release -> tailscale device cleanup automatically.",
		"Two AutoDL GPU identifier systems exist: pro container provision uses gpu_spec_uuid (e.g. v-48g, pro6000-p), while stock queries return gpu_name_set (e.g. RTX 4090).",
	}

	endpoints := []agentEndpointDoc{
		{Method: "GET", Path: "/api/v1/health", Scope: "public", Summary: "Liveness, version, uptime, demo_mode"},
		{Method: "GET", Path: "/api/v1/openapi.json", Scope: "public", Summary: "OpenAPI 3.1.0 schema for tool/function discovery"},
		{Method: "GET", Path: "/api/v1/agent-guide", Scope: "public", Summary: "This guide (add ?format=markdown for raw Markdown)"},
		{Method: "GET", Path: "/api/v1/overview", Scope: "read", Summary: "Aggregated balances, burn rate, Colab window scheduler & breaker status"},
		{Method: "GET", Path: "/api/v1/nodes", Scope: "read", Summary: "List tracked/live Colab & AutoDL nodes with Tailscale & keepalive health"},
		{Method: "GET", Path: "/api/v1/nodes/{id}", Scope: "read", Summary: "Inspect one node by canonical ID (URL-encode ':' as %3A)"},
		{Method: "GET", Path: "/api/v1/pools/stock", Scope: "read", Summary: "Scan AutoDL idle stock & recent Colab probe outcomes"},
		{Method: "GET", Path: "/api/v1/slots", Scope: "read", Summary: "Read desired compute slot definitions & waterfall assignment state"},
		{Method: "GET", Path: "/api/v1/tailscale/devices", Scope: "read", Summary: "List Tailscale tailnet devices"},
		{Method: "GET", Path: "/api/v1/providers/auth", Scope: "read", Summary: "Check Colab OAuth, AutoDL token & Tailscale OAuth health"},
		{Method: "GET", Path: "/api/v1/events/recent", Scope: "read", Summary: "Recent structured fleet events (up to 500)"},
		{Method: "GET", Path: "/api/v1/events", Scope: "read", Summary: "Live SSE stream (event: fleet_event)"},
		{Method: "POST", Path: "/api/v1/nodes/provision", Scope: "full", Summary: "Provision an AutoDL or Colab node and return Tailscale bootstrap script", RequestBody: `{"provider":"autodl","name":"worker-1","role":"actor","gpu_spec":"v-48g","region":"westDC2","max_price_yuan_per_hr":2.8,"join_tailscale":true}`},
		{Method: "POST", Path: "/api/v1/nodes/{id}/action", Scope: "full", Summary: "Execute power_on, power_off, safe_release, ping_keepalive, or rejoin_tailscale", RequestBody: `{"action":"safe_release"}`},
		{Method: "DELETE", Path: "/api/v1/nodes/{id}", Scope: "full", Summary: "REST alias for safe_release on node {id}"},
		{Method: "PUT", Path: "/api/v1/slots", Scope: "full", Summary: "Replace desired compute slot specs & fallback chains", RequestBody: `{"slots":[...]}`},
		{Method: "POST", Path: "/api/v1/reconcile", Scope: "full", Summary: "Trigger immediate slot reconciliation & Colab quota check"},
		{Method: "GET", Path: "/api/v1/auth/keys", Scope: "full", Summary: "List redacted agent API keys (managed + static env)"},
		{Method: "POST", Path: "/api/v1/auth/keys", Scope: "full", Summary: "Mint a persistent gpf_ API key (returns plaintext once)", RequestBody: `{"name":"claude-code","scope":"full","ttl_days":0}`},
		{Method: "DELETE", Path: "/api/v1/auth/keys/{id}", Scope: "full", Summary: "Revoke a managed API key by ID"},
	}

	curlExamples := []string{
		fmt.Sprintf(`curl -fsSL -H "Authorization: Bearer $GPUFLEET_API_KEY" "%s/api/v1/overview"`, baseURL),
		fmt.Sprintf(`curl -fsSL -H "X-API-Key: $GPUFLEET_API_KEY" "%s/api/v1/pools/stock?regions=westDC2,westDC3"`, baseURL),
		fmt.Sprintf(`curl -fsSL -X POST -H "Authorization: Bearer $GPUFLEET_API_KEY" -H "Content-Type: application/json" -d '{"provider":"autodl","name":"agent-4090","role":"actor","gpu_spec":"v-48g","region":"westDC2","max_price_yuan_per_hr":2.8,"join_tailscale":true}' "%s/api/v1/nodes/provision"`, baseURL),
		fmt.Sprintf(`curl -fsSL -X DELETE -H "Authorization: Bearer $GPUFLEET_API_KEY" "%s/api/v1/nodes/autodl%%3Apro-demo1"`, baseURL),
	}

	cliExamples := []string{
		fmt.Sprintf(`GPUFLEET_URL="%s" GPUFLEET_API_KEY="gpf_..." gpufleet api overview`, baseURL),
		"gpufleet api stock --regions westDC2,westDC3",
		"gpufleet api provision --provider autodl --gpu v-48g --region westDC2 --name agent-node --role actor --max-price 2.8",
		"gpufleet api release --id autodl:pro-demo1",
		`gpufleet token create --name claude-code --scope full`,
	}

	var md strings.Builder
	fmt.Fprintf(&md, "# GPUFleet Agent API Guide (v%s)\n\n", Version)
	fmt.Fprintf(&md, "- Base URL: `%s/api/v1`\n", baseURL)
	fmt.Fprintf(&md, "- Auth enforced: `%v`\n", authEnabled)
	md.WriteString("- OpenAPI 3.1.0 spec: `/api/v1/openapi.json`\n\n")
	md.WriteString("## Authentication\n\n")
	md.WriteString("Pass either header on all protected endpoints:\n\n")
	md.WriteString("- `Authorization: Bearer <GPUFLEET_API_KEY>`\n")
	md.WriteString("- `X-API-Key: <GPUFLEET_API_KEY>`\n\n")
	md.WriteString("Scopes: `read` (GET endpoints + SSE stream `/events`), `full` (read + mutations + `/auth/keys`).\n")
	md.WriteString("Mutating calls with a `read` key return `HTTP 403` (`code: insufficient_scope`). Empty lists always serialize as `[]`.\n\n")
	md.WriteString("## Guardrails\n\n")
	for _, rule := range safety {
		md.WriteString("- " + rule + "\n")
	}
	md.WriteString("\n## Endpoints\n\n| Method | Path | Scope | Purpose |\n|---|---|---|---|\n")
	for _, ep := range endpoints {
		fmt.Fprintf(&md, "| `%s` | `%s` | `%s` | %s |\n", ep.Method, ep.Path, ep.Scope, ep.Summary)
	}
	md.WriteString("\n## Quick Examples\n\n```bash\n")
	for _, ex := range curlExamples {
		md.WriteString(ex + "\n")
	}
	md.WriteString("\n# Built-in remote CLI client:\n")
	for _, cli := range cliExamples {
		md.WriteString(cli + "\n")
	}
	md.WriteString("```\n")

	if strings.EqualFold(r.URL.Query().Get("format"), "markdown") ||
		strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/markdown") {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(md.String()))
		return
	}

	writeJSON(w, http.StatusOK, agentGuidePayload{
		OK:      true,
		Version: Version,
		BaseURL: baseURL + "/api/v1",
		Auth: map[string]any{
			"required":          authEnabled,
			"headers":           []string{"Authorization: Bearer <token>", "X-API-Key: <token>"},
			"scopes":            []string{"read", "full"},
			"env_vars":          []string{"GPUFLEET_API_KEY", "GPUFLEET_API_KEYS"},
			"token_prefix":      "gpf_",
			"key_management":    "/api/v1/auth/keys",
			"cli_token_command": "gpufleet token create --name my-agent --scope full",
		},
		SafetyRules:  safety,
		Endpoints:    endpoints,
		CurlExamples: curlExamples,
		CLIExamples:  cliExamples,
		Markdown:     md.String(),
	})
}

func (s *Server) handleOpenAPI(w http.ResponseWriter, r *http.Request) {
	baseURL := s.requestBaseURL(r)

	authBoth := []map[string][]string{
		{"BearerAuth": {}},
		{"ApiKeyAuth": {}},
	}

	op := func(summary, scope string, extra map[string]any) map[string]any {
		m := map[string]any{
			"summary":   summary,
			"x-scope":   scope,
			"responses": map[string]any{"200": map[string]any{"description": "OK"}},
		}
		if scope != "public" {
			m["security"] = authBoth
		} else {
			m["security"] = []any{}
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}

	jsonBody := func(refOrSchema map[string]any) map[string]any {
		return map[string]any{
			"required": true,
			"content": map[string]any{
				"application/json": map[string]any{
					"schema": refOrSchema,
				},
			},
		}
	}

	nodeIDParam := []map[string]any{
		{
			"name":        "id",
			"in":          "path",
			"required":    true,
			"description": "Fleet node ID (e.g. colab:hub-xq-l4-2 or autodl:pro-xxx)",
			"schema":      map[string]any{"type": "string"},
		},
	}

	keyIDParam := []map[string]any{
		{
			"name":        "id",
			"in":          "path",
			"required":    true,
			"description": "Managed API key ID (e.g. key_abc123...)",
			"schema":      map[string]any{"type": "string"},
		},
	}

	spec := map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":       "gpufleet Control Plane API",
			"version":     Version,
			"description": "Agent-first multi-cloud GPU resource scheduler (Google Colab official CLI + AutoDL OpenAPI + Tailscale OAuth v2 userspace networking).",
		},
		"servers": []map[string]any{
			{"url": baseURL, "description": "Active gpufleet server"},
		},
		"components": map[string]any{
			"securitySchemes": map[string]any{
				"BearerAuth": map[string]any{
					"type":        "http",
					"scheme":      "bearer",
					"description": "Agent API Key (`gpf_...` or static env key) or signed session token.",
				},
				"ApiKeyAuth": map[string]any{
					"type":        "apiKey",
					"in":          "header",
					"name":        "X-API-Key",
					"description": "Agent API Key passed directly via X-API-Key header.",
				},
			},
		},
		"paths": map[string]any{
			"/api/v1/health": map[string]any{
				"get": op("Health check, version and uptime", "public", nil),
			},
			"/api/v1/openapi.json": map[string]any{
				"get": op("OpenAPI 3.1.0 specification for tool discovery", "public", nil),
			},
			"/api/v1/agent-guide": map[string]any{
				"get": op("Structured and Markdown quickstart guide for autonomous agents", "public", map[string]any{
					"parameters": []map[string]any{
						{"name": "format", "in": "query", "required": false, "schema": map[string]any{"type": "string", "enum": []string{"json", "markdown"}}},
					},
				}),
			},
			"/api/v1/auth/session": map[string]any{
				"get": op("Inspect current session, API key scope, and auth configuration", "public", nil),
			},
			"/api/v1/auth/keys": map[string]any{
				"get": op("List redacted agent API keys (managed + static env)", "full", nil),
				"post": op("Create a persistent gpf_ agent API key", "full", map[string]any{
					"requestBody": jsonBody(map[string]any{
						"type":     "object",
						"required": []string{"name"},
						"properties": map[string]any{
							"name":     map[string]any{"type": "string"},
							"scope":    map[string]any{"type": "string", "enum": []string{"full", "read"}, "default": "full"},
							"ttl_days": map[string]any{"type": "integer", "minimum": 0, "default": 0},
						},
					}),
					"responses": map[string]any{"201": map[string]any{"description": "Created (plaintext token returned once)"}},
				}),
			},
			"/api/v1/auth/keys/{id}": map[string]any{
				"delete": op("Revoke a managed agent API key", "full", map[string]any{"parameters": keyIDParam}),
			},
			"/api/v1/overview": map[string]any{
				"get": op("Aggregated fleet summary, burn rate, balances, Colab window & circuit breaker", "read", nil),
			},
			"/api/v1/nodes": map[string]any{
				"get": op("List all Colab & AutoDL nodes in the fleet", "read", nil),
			},
			"/api/v1/nodes/{id}": map[string]any{
				"get":    op("Inspect a single fleet node by ID", "read", map[string]any{"parameters": nodeIDParam}),
				"delete": op("Safely release a fleet node (AutoDL power_off -> shutdown -> release; Tailscale cleanup)", "full", map[string]any{"parameters": nodeIDParam}),
			},
			"/api/v1/nodes/provision": map[string]any{
				"post": op("Provision a GPU node and return Tailscale userspace bootstrap script", "full", map[string]any{
					"requestBody": jsonBody(map[string]any{
						"type":     "object",
						"required": []string{"provider", "gpu_spec"},
						"properties": map[string]any{
							"provider":             map[string]any{"type": "string", "enum": []string{"autodl", "colab"}},
							"name":                 map[string]any{"type": "string"},
							"role":                 map[string]any{"type": "string"},
							"gpu_spec":             map[string]any{"type": "string"},
							"region":               map[string]any{"type": "string"},
							"image_uuid":           map[string]any{"type": "string"},
							"max_price_yuan_per_hr": map[string]any{"type": "number"},
							"high_mem":             map[string]any{"type": "boolean"},
							"join_tailscale":       map[string]any{"type": "boolean"},
							"tailscale_tags":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
							"bootstrap_cmd":        map[string]any{"type": "string"},
						},
					}),
					"responses": map[string]any{"201": map[string]any{"description": "Node provisioned"}},
				}),
			},
			"/api/v1/nodes/{id}/action": map[string]any{
				"post": op("Invoke node lifecycle action", "full", map[string]any{
					"parameters": nodeIDParam,
					"requestBody": jsonBody(map[string]any{
						"type":     "object",
						"required": []string{"action"},
						"properties": map[string]any{
							"action": map[string]any{"type": "string", "enum": []string{"power_on", "power_off", "safe_release", "ping_keepalive", "rejoin_tailscale"}},
						},
					}),
				}),
			},
			"/api/v1/pools/stock": map[string]any{
				"get": op("Query AutoDL multi-region idle stock and Colab probe history", "read", map[string]any{
					"parameters": []map[string]any{
						{"name": "regions", "in": "query", "required": false, "schema": map[string]any{"type": "string"}},
					},
				}),
			},
			"/api/v1/slots": map[string]any{
				"get": op("List desired compute slots and waterfall assignments", "read", nil),
				"put": op("Replace desired compute slots", "full", map[string]any{
					"requestBody": jsonBody(map[string]any{
						"type":     "object",
						"required": []string{"slots"},
						"properties": map[string]any{
							"slots": map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
						},
					}),
				}),
			},
			"/api/v1/reconcile": map[string]any{
				"post": op("Run one immediate waterfall slot reconciliation pass", "full", nil),
			},
			"/api/v1/tailscale/devices": map[string]any{
				"get": op("List Tailscale devices in configured tailnet", "read", nil),
			},
			"/api/v1/tailscale/bootstrap-preview": map[string]any{
				"post": op("Render placeholder-only Tailscale userspace bootstrap scripts", "full", nil),
			},
			"/api/v1/providers/auth": map[string]any{
				"get": op("Check Colab OAuth, AutoDL OpenAPI token, and Tailscale OAuth health", "read", nil),
			},
			"/api/v1/providers/colab/auth/start": map[string]any{
				"post": op("Initiate 2-step Web Google OAuth authorization for Colab CLI", "full", nil),
			},
			"/api/v1/providers/colab/auth/complete": map[string]any{
				"post": op("Complete Web Google OAuth flow with authorization code", "full", nil),
			},
			"/api/v1/providers/credentials": map[string]any{
				"put": op("Rotate AutoDL or Tailscale credentials in memory", "full", nil),
			},
			"/api/v1/events/recent": map[string]any{
				"get": op("Fetch recent fleet events", "read", nil),
			},
			"/api/v1/events": map[string]any{
				"get": op("Subscribe to real-time SSE fleet_event stream", "read", nil),
			},
		},
	}

	writeJSON(w, http.StatusOK, spec)
}
