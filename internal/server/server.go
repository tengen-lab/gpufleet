package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tengen-lab/gpufleet/internal/auth"
	"github.com/tengen-lab/gpufleet/internal/fleet"
	"github.com/tengen-lab/gpufleet/internal/tailscale"
)

const Version = "0.2.0"

// Server exposes the v1 REST + SSE control-plane API, email auth, provider re-auth, and optional built SPA assets.
type Server struct {
	svc       *fleet.Service
	auth      *auth.Manager
	webDir    string
	tailnet   string
	defaultTS []string
	mux       *http.ServeMux
}

// New constructs an HTTP handler implementing docs/architecture-and-api.md without authentication middleware.
func New(svc *fleet.Service, webDir string, defaultTags []string) *Server {
	return NewWithAuth(svc, webDir, defaultTags, nil)
}

// NewWithAuth constructs an HTTP handler with optional Resend email OTP authentication enabled.
func NewWithAuth(svc *fleet.Service, webDir string, defaultTags []string, authMgr *auth.Manager) *Server {
	s := &Server{
		svc:       svc,
		auth:      authMgr,
		webDir:    strings.TrimSpace(webDir),
		defaultTS: defaultTags,
		mux:       http.NewServeMux(),
	}
	s.routes()
	return s
}

// Handler returns the CORS-wrapped HTTP handler.
func (s *Server) Handler() http.Handler {
	return withCORS(s.mux)
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/v1/openapi.json", s.handleOpenAPI)
	s.mux.HandleFunc("GET /api/v1/agent-guide", s.handleAgentGuide)
	s.mux.HandleFunc("GET /api/v1/auth/session", s.handleAuthSession)
	s.mux.HandleFunc("POST /api/v1/auth/send-code", s.handleAuthSendCode)
	s.mux.HandleFunc("POST /api/v1/auth/verify-code", s.handleAuthVerifyCode)
	s.mux.HandleFunc("GET /api/v1/auth/verify", s.handleAuthVerifyMagic)
	s.mux.HandleFunc("POST /api/v1/auth/logout", s.handleAuthLogout)
	s.mux.HandleFunc("POST /api/v1/auth/refresh", s.handleAuthRefresh)
	s.mux.HandleFunc("GET /api/v1/auth/keys", s.requireWrite(s.handleListAPIKeys))
	s.mux.HandleFunc("POST /api/v1/auth/keys", s.requireWriteCtx(s.handleCreateAPIKey))
	s.mux.HandleFunc("DELETE /api/v1/auth/keys/{id}", s.requireWrite(s.handleRevokeAPIKey))

	s.mux.HandleFunc("GET /api/v1/overview", s.requireRead(s.handleOverview))
	s.mux.HandleFunc("GET /api/v1/nodes", s.requireRead(s.handleNodes))
	s.mux.HandleFunc("GET /api/v1/nodes/{id}", s.requireRead(s.handleNodeGet))
	s.mux.HandleFunc("POST /api/v1/nodes/provision", s.requireWrite(s.handleProvision))
	s.mux.HandleFunc("POST /api/v1/nodes/{id}/action", s.requireWrite(s.handleNodeAction))
	s.mux.HandleFunc("DELETE /api/v1/nodes/{id}", s.requireWrite(s.handleNodeDelete))
	s.mux.HandleFunc("GET /api/v1/pools/stock", s.requireRead(s.handlePoolsStock))
	s.mux.HandleFunc("GET /api/v1/slots", s.requireRead(s.handleGetSlots))
	s.mux.HandleFunc("PUT /api/v1/slots", s.requireWrite(s.handlePutSlots))
	s.mux.HandleFunc("POST /api/v1/reconcile", s.requireWrite(s.handleReconcile))
	s.mux.HandleFunc("GET /api/v1/tailscale/devices", s.requireRead(s.handleTailscaleDevices))
	s.mux.HandleFunc("POST /api/v1/tailscale/bootstrap-preview", s.requireWrite(s.handleBootstrapPreview))
	s.mux.HandleFunc("GET /api/v1/providers/auth", s.requireRead(s.handleProvidersAuth))
	s.mux.HandleFunc("POST /api/v1/providers/colab/auth/start", s.requireWrite(s.handleColabAuthStart))
	s.mux.HandleFunc("POST /api/v1/providers/colab/auth/complete", s.requireWrite(s.handleColabAuthComplete))
	s.mux.HandleFunc("PUT /api/v1/providers/credentials", s.requireWrite(s.handleUpdateCredentials))
	s.mux.HandleFunc("GET /api/v1/events/recent", s.requireRead(s.handleRecentEvents))
	s.mux.HandleFunc("GET /api/v1/events", s.requireRead(s.handleSSEEvents))

	if s.webDir != "" {
		s.mux.HandleFunc("GET /", s.handleStaticSPA)
	}
}

func isSecureRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

func (s *Server) requireRead(next http.HandlerFunc) http.HandlerFunc {
	return s.requireAuthCtx(false, func(w http.ResponseWriter, r *http.Request, _ auth.SessionStatus) {
		next(w, r)
	})
}

func (s *Server) requireWrite(next http.HandlerFunc) http.HandlerFunc {
	return s.requireAuthCtx(true, func(w http.ResponseWriter, r *http.Request, _ auth.SessionStatus) {
		next(w, r)
	})
}

func (s *Server) requireWriteCtx(next func(http.ResponseWriter, *http.Request, auth.SessionStatus)) http.HandlerFunc {
	return s.requireAuthCtx(true, next)
}

func (s *Server) requireAuthCtx(requireWrite bool, next func(http.ResponseWriter, *http.Request, auth.SessionStatus)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.auth == nil {
			next(w, r, auth.SessionStatus{Authenticated: true, AuthMethod: "none", Scope: auth.ScopeFull})
			return
		}
		st := s.auth.CheckRequest(r)
		if !s.auth.Enabled() && st.AuthMethod == "" {
			next(w, r, auth.SessionStatus{Authenticated: true, AuthMethod: "none", Scope: auth.ScopeFull})
			return
		}
		if !st.Authenticated {
			code := "unauthenticated"
			if st.SessionExpired {
				code = "session_expired"
			}
			writeJSON(w, http.StatusUnauthorized, map[string]any{
				"ok":              false,
				"error":           "authentication required",
				"code":            code,
				"session_expired": st.SessionExpired,
				"expired_email":   st.ExpiredEmail,
			})
			return
		}
		if requireWrite && st.Scope == auth.ScopeRead {
			writeJSON(w, http.StatusForbidden, map[string]any{
				"ok":    false,
				"error": "insufficient scope: full access required",
				"code":  "insufficient_scope",
			})
			return
		}
		if st.RefreshedToken != "" {
			http.SetCookie(w, s.auth.SessionCookie(st.RefreshedToken, isSecureRequest(r)))
		}
		next(w, r, st)
	}
}

func (s *Server) handleAuthSession(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil {
		writeJSON(w, http.StatusOK, auth.SessionStatus{
			Authenticated: true,
			AuthRequired:  false,
			DemoMode:      s.svc.DemoMode(),
		})
		return
	}
	st := s.auth.CheckRequest(r)
	if st.RefreshedToken != "" {
		http.SetCookie(w, s.auth.SessionCookie(st.RefreshedToken, isSecureRequest(r)))
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleAuthSendCode(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil {
		writeError(w, http.StatusBadRequest, "authentication manager not initialized")
		return
	}
	var body struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	res, err := s.auth.SendCode(r.Context(), body.Email)
	if err != nil {
		status := http.StatusBadRequest
		switch {
		case errors.Is(err, auth.ErrEmailNotAllowed):
			status = http.StatusForbidden
		case errors.Is(err, auth.ErrRateLimited):
			status = http.StatusTooManyRequests
		case errors.Is(err, auth.ErrMailerUnavail):
			status = http.StatusServiceUnavailable
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAuthVerifyCode(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil {
		writeError(w, http.StatusBadRequest, "authentication manager not initialized")
		return
	}
	var body struct {
		Email string `json:"email"`
		Code  string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	st, tok, err := s.auth.VerifyCode(body.Email, body.Code)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}
	http.SetCookie(w, s.auth.SessionCookie(tok, isSecureRequest(r)))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"user":       st.User,
		"expires_at": st.ExpiresAt,
	})
}

func (s *Server) handleAuthVerifyMagic(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil {
		writeError(w, http.StatusBadRequest, "authentication manager not initialized")
		return
	}
	tokParam := strings.TrimSpace(r.URL.Query().Get("token"))
	_, sessTok, err := s.auth.VerifyMagicToken(tokParam)
	if err != nil {
		http.Redirect(w, r, "/?auth_error="+url.QueryEscape(err.Error()), http.StatusFound)
		return
	}
	http.SetCookie(w, s.auth.SessionCookie(sessTok, isSecureRequest(r)))
	http.Redirect(w, r, "/", http.StatusFound)
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if s.auth != nil {
		s.auth.Logout(r)
	}
	http.SetCookie(w, auth.ClearSessionCookie())
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleAuthRefresh(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil || !s.auth.Enabled() {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "auth_required": false})
		return
	}
	st := s.auth.CheckRequest(r)
	if !st.Authenticated {
		code := "unauthenticated"
		if st.SessionExpired {
			code = "session_expired"
		}
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"ok":              false,
			"error":           "authentication required",
			"code":            code,
			"session_expired": st.SessionExpired,
			"expired_email":   st.ExpiredEmail,
		})
		return
	}
	if st.RefreshedToken != "" {
		http.SetCookie(w, s.auth.SessionCookie(st.RefreshedToken, isSecureRequest(r)))
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleListAPIKeys(w http.ResponseWriter, _ *http.Request) {
	if s.auth == nil {
		writeJSON(w, http.StatusOK, map[string]any{"keys": []auth.APIKey{}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": s.auth.ListAPIKeys()})
}

func (s *Server) handleCreateAPIKey(w http.ResponseWriter, r *http.Request, st auth.SessionStatus) {
	if s.auth == nil {
		writeError(w, http.StatusBadRequest, "authentication manager not initialized")
		return
	}
	var req auth.CreateAPIKeyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	createdBy := "local"
	if st.User != nil && st.User.Email != "" {
		createdBy = st.User.Email
	}
	res, err := s.auth.CreateAPIKey(req, createdBy)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func (s *Server) handleRevokeAPIKey(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil {
		writeError(w, http.StatusBadRequest, "authentication manager not initialized")
		return
	}
	id := r.PathValue("id")
	if err := s.auth.RevokeAPIKey(id); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, auth.ErrAPIKeyNotFound) {
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleProvidersAuth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.svc.ProvidersAuthStatus(r.Context()))
}

func (s *Server) handleColabAuthStart(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Force bool `json:"force"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	st, err := s.svc.StartColabReauth(r.Context(), body.Force)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"status":     st.Status,
		"auth_mode":  st.AuthMode,
		"auth_url":   st.AuthURL,
		"message":    st.Message,
		"expires_at": st.ExpiresAt,
	})
}

func (s *Server) handleColabAuthComplete(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	usage, err := s.svc.CompleteColabReauth(r.Context(), body.Code)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                 true,
		"balance_cu":         usage.BalanceCU,
		"rate_cu_per_hr":     usage.RateCUPerHr,
		"active_assignments": usage.ActiveAssignments,
	})
}

func (s *Server) handleUpdateCredentials(w http.ResponseWriter, r *http.Request) {
	var req fleet.UpdateCredentialsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if err := s.svc.UpdateCredentials(req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"version":    Version,
		"uptime_sec": s.svc.UptimeSeconds(),
		"demo_mode":  s.svc.DemoMode(),
	})
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.svc.Overview(r.Context()))
}

func (s *Server) handleNodes(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"nodes": s.svc.Nodes(r.Context()),
	})
}

func (s *Server) handleNodeGet(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	n, ok := s.svc.NodeByID(r.Context(), id)
	if !ok {
		writeError(w, http.StatusNotFound, fmt.Sprintf("node %q not found", id))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"node": n,
	})
}

func (s *Server) handleNodeDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	res, err := s.svc.NodeAction(r.Context(), id, "safe_release")
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleProvision(w http.ResponseWriter, r *http.Request) {
	var req fleet.ProvisionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	res, err := s.svc.Provision(r.Context(), req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func (s *Server) handleNodeAction(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req fleet.ActionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	res, err := s.svc.NodeAction(r.Context(), id, req.Action)
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handlePoolsStock(w http.ResponseWriter, r *http.Request) {
	var regions []string
	if q := strings.TrimSpace(r.URL.Query().Get("regions")); q != "" {
		for _, part := range strings.Split(q, ",") {
			if p := strings.TrimSpace(part); p != "" {
				regions = append(regions, p)
			}
		}
	}
	res, err := s.svc.PoolsStock(r.Context(), regions)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGetSlots(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"slots": s.svc.Slots()})
}

func (s *Server) handlePutSlots(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Slots []fleet.SlotSpec `json:"slots"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	updated := s.svc.PutSlots(body.Slots)
	writeJSON(w, http.StatusOK, map[string]any{"slots": updated})
}

func (s *Server) handleReconcile(w http.ResponseWriter, r *http.Request) {
	res := s.svc.Reconcile(r.Context())
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleTailscaleDevices(w http.ResponseWriter, r *http.Request) {
	devs, err := s.svc.TailscaleDevices(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": devs})
}

func (s *Server) handleBootstrapPreview(w http.ResponseWriter, r *http.Request) {
	var p tailscale.BootstrapParams
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if len(p.Tags) == 0 && len(s.defaultTS) > 0 {
		p.Tags = append([]string(nil), s.defaultTS...)
	}
	p.AuthKey = ""
	writeJSON(w, http.StatusOK, map[string]any{
		"shell_script": tailscale.RenderBootstrapScript(p, true),
		"colab_python": tailscale.RenderColabPythonBootstrap(p, true),
		"params":       p,
	})
}

func (s *Server) handleRecentEvents(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"events": s.svc.Events().Recent()})
}

func (s *Server) handleSSEEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	subID, ch := s.svc.Events().Subscribe()
	defer s.svc.Events().Unsubscribe(subID)

	for _, ev := range s.svc.Events().Recent() {
		if err := writeSSEEvent(w, ev); err != nil {
			return
		}
	}
	flusher.Flush()

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			_, _ = fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		case ev, open := <-ch:
			if !open {
				return
			}
			if err := writeSSEEvent(w, ev); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func writeSSEEvent(w http.ResponseWriter, ev fleet.FleetEvent) error {
	raw, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "event: fleet_event\ndata: %s\n\n", raw)
	return err
}

func (s *Server) handleStaticSPA(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeError(w, http.StatusNotFound, "api endpoint not found")
		return
	}
	clean := filepath.Clean(strings.TrimPrefix(r.URL.Path, "/"))
	if clean == "." {
		clean = "index.html"
	}
	target := filepath.Join(s.webDir, clean)
	info, err := os.Stat(target)
	if err == nil && !info.IsDir() {
		http.ServeFile(w, r, target)
		return
	}
	index := filepath.Join(s.webDir, "index.html")
	if _, err := os.Stat(index); errors.Is(err, os.ErrNotExist) {
		writeError(w, http.StatusNotFound, "web/dist not built yet")
		return
	}
	http.ServeFile(w, r, index)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{
		"ok":    false,
		"error": msg,
	})
}

func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
		} else {
			w.Header().Set("Access-Control-Allow-Origin", "*")
		}
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-API-Key")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}
