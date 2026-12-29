package serverstatus

// handler.go HTTP endpoints for the server-status page (ported from Tigga
// enhanced/serverstatus/handler.go, gin → net/http):
//
//	GET    /api/server-status/servers              server list + online state
//	GET    /api/server-status/overview?server=<id>  one normalized snapshot (cpu/mem/load/fs/net/traffic)
//	GET    /api/server-status/overview-all          all servers
//	GET    /api/server-status/history?server=<id>   30-minute trend points
//	POST   /api/server-status/servers               add/update a server {id,name,glances,auth?,vnstat?}
//	DELETE /api/server-status/servers/{id}          delete a server
//	POST   /api/server-status/test                  connectivity test (not saved)
//	POST   /api/server-status/register              auto-register (X-Register-Token or body token)

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// RegisterToken value (env CS2K_SERVER_STATUS_TOKEN; empty = loopback only).
func RegisterToken() string { return strings.TrimSpace(os.Getenv("CS2K_SERVER_STATUS_TOKEN")) }

func writeSSJSON(w http.ResponseWriter, code int, v any) {
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func decodeSSBody(r *http.Request, v any) error {
	b, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func (s *Sampler) enabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg != nil && s.cfg.Enabled
}

// List returns the registered servers with their last cached state.
type serverListEntry struct {
	Server  Server    `json:"server"`
	Online  bool      `json:"online"`
	LastAt  time.Time `json:"lastAt"`
	LastErr string    `json:"lastError,omitempty"`
}

func (s *Sampler) serveListServers(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	cfg := s.cfg
	out := make([]serverListEntry, 0)
	if cfg != nil {
		for _, srv := range cfg.Servers {
			srv.Auth.Password = "" // never expose credentials
			it := serverListEntry{Server: srv, LastAt: s.lastAt[srv.ID]}
			if ov, ok := s.last[srv.ID]; ok {
				it.Online = ov.Server.Online
				it.LastErr = ov.Error
			}
			out = append(out, it)
		}
	}
	en := cfg != nil && cfg.Enabled
	s.mu.RUnlock()
	writeSSJSON(w, http.StatusOK, map[string]any{"enabled": en, "servers": out})
}

func (s *Sampler) findServer(id string) (Server, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg == nil {
		return Server{}, false
	}
	return s.cfg.Find(id)
}

func (s *Sampler) serveOverview(w http.ResponseWriter, r *http.Request) {
	if !s.enabled() {
		writeSSJSON(w, http.StatusOK, map[string]any{"enabled": false})
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("server"))
	srv, ok := s.findServer(id)
	if !ok {
		writeSSJSON(w, http.StatusNotFound, map[string]any{"error": "unknown server: " + id})
		return
	}
	ov := s.OverviewCached(r.Context(), srv, 2*time.Second)
	writeSSJSON(w, http.StatusOK, map[string]any{"enabled": true, "overview": ov})
}

func (s *Sampler) serveOverviewAll(w http.ResponseWriter, r *http.Request) {
	if !s.enabled() {
		writeSSJSON(w, http.StatusOK, map[string]any{"enabled": false, "overviews": []Overview{}})
		return
	}
	s.mu.RLock()
	servers := append([]Server(nil), s.cfg.Servers...)
	s.mu.RUnlock()
	out := make([]Overview, 0, len(servers))
	for _, srv := range servers {
		out = append(out, s.OverviewCached(r.Context(), srv, 2*time.Second))
	}
	writeSSJSON(w, http.StatusOK, map[string]any{"enabled": true, "overviews": out})
}

func (s *Sampler) serveHistory(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("server"))
	if _, ok := s.findServer(id); !ok {
		writeSSJSON(w, http.StatusNotFound, map[string]any{"error": "unknown server: " + id})
		return
	}
	writeSSJSON(w, http.StatusOK, map[string]any{"server": id, "points": s.history.List(id)})
}

type upsertBody struct {
	Server
	Password string `json:"password,omitempty"`
}

func (s *Sampler) serveUpsertServer(w http.ResponseWriter, r *http.Request) {
	var body upsertBody
	if err := decodeSSBody(r, &body); err != nil {
		writeSSJSON(w, http.StatusBadRequest, map[string]any{"error": "body must be JSON"})
		return
	}
	srv := body.Server
	if body.Password != "" {
		srv.Auth.Password = body.Password
	}
	if err := validateServer(srv); err != nil {
		writeSSJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	s.mu.Lock()
	if s.cfg == nil {
		s.cfg = &Config{Enabled: true}
	}
	created := s.cfg.Upsert(srv)
	s.cfg.Enabled = true // adding a server through the UI enables the page
	cfg := s.cfg
	s.mu.Unlock()
	if err := Save(s.baseDir, cfg); err != nil {
		writeSSJSON(w, http.StatusInternalServerError, map[string]any{"error": "save config: " + err.Error()})
		return
	}
	s.Reset(srv.ID)
	show := srv
	show.Auth.Password = ""
	writeSSJSON(w, http.StatusOK, map[string]any{"ok": true, "created": created, "server": show})
}

func (s *Sampler) serveDeleteServer(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	s.mu.Lock()
	if s.cfg == nil || !s.cfg.Delete(id) {
		s.mu.Unlock()
		writeSSJSON(w, http.StatusNotFound, map[string]any{"error": "unknown server: " + id})
		return
	}
	cfg := s.cfg
	s.mu.Unlock()
	if err := Save(s.baseDir, cfg); err != nil {
		writeSSJSON(w, http.StatusInternalServerError, map[string]any{"error": "save config: " + err.Error()})
		return
	}
	s.Reset(id)
	writeSSJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Sampler) serveTest(w http.ResponseWriter, r *http.Request) {
	var body upsertBody
	if err := decodeSSBody(r, &body); err != nil {
		writeSSJSON(w, http.StatusBadRequest, map[string]any{"error": "body must be JSON"})
		return
	}
	srv := body.Server
	if body.Password != "" {
		srv.Auth.Password = body.Password
	}
	if srv.Glances == "" {
		writeSSJSON(w, http.StatusBadRequest, map[string]any{"error": "glances address is empty"})
		return
	}
	if srv.Vnstat == "" {
		srv.Vnstat = "local"
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	ov := s.client.Fetch(ctx, srv)
	writeSSJSON(w, http.StatusOK, map[string]any{"ok": ov.Server.Online, "error": ov.Error, "overview": ov})
}

func (s *Sampler) serveRegister(w http.ResponseWriter, r *http.Request) {
	want := RegisterToken()
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	var flat struct {
		upsertBody
		Token string `json:"token,omitempty"`
	}
	var nested struct {
		Server Server `json:"server"`
		Token  string `json:"token,omitempty"`
	}
	_ = json.Unmarshal(raw, &flat)
	_ = json.Unmarshal(raw, &nested)
	got := strings.TrimSpace(r.Header.Get("X-Register-Token"))
	if got == "" {
		got = strings.TrimSpace(flat.Token)
		if got == "" {
			got = strings.TrimSpace(nested.Token)
		}
	}
	if want != "" {
		if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
			writeSSJSON(w, http.StatusUnauthorized, map[string]any{"error": "bad register token"})
			return
		}
	} else if !isLoopback(r.RemoteAddr) {
		writeSSJSON(w, http.StatusUnauthorized, map[string]any{"error": "CS2K_SERVER_STATUS_TOKEN unset: loopback only"})
		return
	}
	srv := flat.Server
	if srv.ID == "" && srv.Glances == "" {
		srv = nested.Server
	}
	if flat.Password != "" {
		srv.Auth.Password = flat.Password
	}
	if srv.ID == "" {
		srv.ID = "server-" + sanitizeID(srv.Name)
	}
	if srv.ID == "" || srv.Glances == "" {
		writeSSJSON(w, http.StatusBadRequest, map[string]any{"error": "id and glances address are required"})
		return
	}
	if err := validateServer(srv); err != nil {
		writeSSJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	s.mu.Lock()
	if s.cfg == nil {
		s.cfg = &Config{Enabled: true}
	}
	created := s.cfg.Upsert(srv)
	s.cfg.Enabled = true
	cfg := s.cfg
	s.mu.Unlock()
	if err := Save(s.baseDir, cfg); err != nil {
		writeSSJSON(w, http.StatusInternalServerError, map[string]any{"error": "save config: " + err.Error()})
		return
	}
	writeSSJSON(w, http.StatusOK, map[string]any{"ok": true, "created": created, "id": srv.ID})
}

func isLoopback(remote string) bool {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func sanitizeID(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			b.WriteRune(r)
		} else if r == ' ' || r == '.' {
			b.WriteRune('-')
		}
	}
	return b.String()
}

// HTTPHandlers exposes the endpoint functions for the server's route table.
type HTTPHandlers struct {
	ListServers   http.HandlerFunc
	Overview      http.HandlerFunc
	OverviewAll   http.HandlerFunc
	History       http.HandlerFunc
	UpsertServer  http.HandlerFunc
	DeleteServer  http.HandlerFunc
	Test          http.HandlerFunc
	Register      http.HandlerFunc
}

// Handlers returns the endpoint set bound to this Sampler.
func (s *Sampler) Handlers() HTTPHandlers {
	return HTTPHandlers{
		ListServers:  s.serveListServers,
		Overview:     s.serveOverview,
		OverviewAll:  s.serveOverviewAll,
		History:      s.serveHistory,
		UpsertServer: s.serveUpsertServer,
		DeleteServer: s.serveDeleteServer,
		Test:         s.serveTest,
		Register:     s.serveRegister,
	}
}
