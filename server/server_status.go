package server

// server_status.go wires the ported Tigga enhanced/serverstatus module: a
// multi-server status sampler (Glances REST + local vnstat) exposed under
// /api/server-status/*, with its YAML config at <data-dir>/enhanced/config/server_status.yaml
// (the same path layout Tigga used, so the file can be copied over as-is).

import (
	"log"
	"path/filepath"

	"github.com/Autumn-27/artex/server/perm"
	"github.com/Autumn-27/artex/serverstatus"
)

// initServerStatus loads the server-status config (if any) and starts the
// background sampler. Always wired (like Tigga): disabled until configured.
func (s *Server) initServerStatus() {
	baseDir := s.m.dir // <data>/enhanced/config/server_status.yaml
	cfg, found, err := serverstatus.Load(baseDir)
	if err != nil {
		log.Printf("[serverstatus] load config failed: %v", err)
		cfg = &serverstatus.Config{}
	} else if !found {
		log.Printf("[serverstatus] no enhanced/config/server_status.yaml — disabled until a server is added")
	}
	client := serverstatus.NewClient()
	client.VnstatRunner = serverstatus.LocalVnstat
	history := serverstatus.NewHistory(30 * 60 * 1e9) // 30 minutes
	sampler := serverstatus.NewSampler(baseDir, cfg, client, history)
	sampler.Start(s.ctx)
	s.serverStatus = sampler
	log.Printf("[serverstatus] ready: enabled=%v servers=%d config=%s", cfg.Enabled, len(cfg.Servers), filepath.Join(baseDir, "enhanced", "config", "server_status.yaml"))
}

// registerServerStatusRoutes mounts /api/server-status/* on the API mux.
func (s *Server) registerServerStatusRoutes(mux *apiMux) {
	if s.serverStatus == nil {
		return
	}
	h := s.serverStatus.Handlers()
	s.handle(mux, "GET /api/server-status/servers", perm.Authenticated, h.ListServers)
	s.handle(mux, "GET /api/server-status/overview", perm.Authenticated, h.Overview)
	s.handle(mux, "GET /api/server-status/overview-all", perm.Authenticated, h.OverviewAll)
	s.handle(mux, "GET /api/server-status/history", perm.Authenticated, h.History)
	s.handle(mux, "POST /api/server-status/servers", perm.Authenticated, h.UpsertServer)
	s.handle(mux, "DELETE /api/server-status/servers/{id}", perm.Authenticated, h.DeleteServer)
	s.handle(mux, "POST /api/server-status/test", perm.Authenticated, h.Test)
	s.handle(mux, "POST /api/server-status/register", perm.Authenticated, h.Register)
}

