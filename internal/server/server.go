package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zhiyue/gpufleet/internal/fleet"
	"github.com/zhiyue/gpufleet/internal/tailscale"
)

const Version = "0.1.0"

// Server exposes the frozen v1 REST + SSE control-plane API and optional built SPA assets.
type Server struct {
	svc       *fleet.Service
	webDir    string
	tailnet   string
	defaultTS []string
	mux       *http.ServeMux
}

// New constructs an HTTP handler implementing docs/architecture-and-api.md.
func New(svc *fleet.Service, webDir string, defaultTags []string) *Server {
	s := &Server{
		svc:       svc,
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
	s.mux.HandleFunc("GET /api/v1/overview", s.handleOverview)
	s.mux.HandleFunc("GET /api/v1/nodes", s.handleNodes)
	s.mux.HandleFunc("POST /api/v1/nodes/provision", s.handleProvision)
	s.mux.HandleFunc("POST /api/v1/nodes/{id}/action", s.handleNodeAction)
	s.mux.HandleFunc("GET /api/v1/pools/stock", s.handlePoolsStock)
	s.mux.HandleFunc("GET /api/v1/slots", s.handleGetSlots)
	s.mux.HandleFunc("PUT /api/v1/slots", s.handlePutSlots)
	s.mux.HandleFunc("POST /api/v1/reconcile", s.handleReconcile)
	s.mux.HandleFunc("GET /api/v1/tailscale/devices", s.handleTailscaleDevices)
	s.mux.HandleFunc("POST /api/v1/tailscale/bootstrap-preview", s.handleBootstrapPreview)
	s.mux.HandleFunc("GET /api/v1/events/recent", s.handleRecentEvents)
	s.mux.HandleFunc("GET /api/v1/events", s.handleSSEEvents)

	if s.webDir != "" {
		s.mux.HandleFunc("GET /", s.handleStaticSPA)
	}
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
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}
