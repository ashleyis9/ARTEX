package server

// server_status.go wires the ported Tigga enhanced/serverstatus module: a
// multi-server status sampler (Glances REST + local vnstat) exposed under
// /api/server-status/*, with its YAML config at <data-dir>/enhanced/config/server_status.yaml
// (the same path layout Tigga used, so the file can be copied over as-is).

import (
	"context"
	"log"
	"net/http"
	"path/filepath"
	"time"

	"github.com/Autumn-27/artex/sandbox"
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
	s.handle(mux, "GET /api/server-status/tasks", perm.Authenticated, s.serverStatusTasks)
}


// taskResourceDTO is one task's row in GET /api/server-status/tasks: the task
// state the widget shows next to the host metrics, its aggregate LLM/tool
// consumption (from the same metrics the tasks list uses), and the sandbox
// container resources reported by artex-runner when the task has one.
type taskResourceDTO struct {
	ID            string             `json:"id"`
	Name          string             `json:"name"`
	Status        string             `json:"status"` // created | running | paused | queued | done | failed | timeout
	Paused        bool               `json:"paused"`
	TaskMode      string             `json:"task_mode,omitempty"`
	CreatedUnix   int64              `json:"created_unix"`
	FirstRunUnix  int64              `json:"first_run_unix,omitempty"`
	LastActivity  int64              `json:"last_activity_unix,omitempty"`
	RunSeconds    int64              `json:"run_seconds,omitempty"`
	GoalsTotal    int                `json:"goals_total"`
	GoalsMet      int                `json:"goals_met"`
	InFlight      int                `json:"in_flight"`
	Findings      FindingSeverityDTO `json:"findings"`
	Tokens        TokenTotalDTO      `json:"tokens"`
	// Container resources from artex-runner /v1/tasks/stats (sandbox mode only;
	// zero when the task has no container or the runner cannot report).
	Containers   []sandbox.TaskContainerStats `json:"containers,omitempty"`
	ContainerCPU float64                      `json:"container_cpu_percent,omitempty"`
	ContainerMem uint64                       `json:"container_mem_usage,omitempty"`
}

// serverStatusTasks aggregates every live task with its resource usage for the
// floating server-status widget: status/elapsed, LLM token totals, goal/finding
// counters and, when the sandbox runner reports it, the task's container
// CPU/memory. Always answers 200 with {tasks: []}; runner or metric failures
// degrade fields, never the whole response.
func (s *Server) serverStatusTasks(w http.ResponseWriter, r *http.Request) {
	list := s.m.List()
	metrics, err := s.m.PG().TaskListMetricsAll()
	if err != nil {
		log.Printf("[serverstatus] task metrics query failed — zeroed: %v", err)
	}
	// Runner container stats are optional (sandbox required mode only) and
	// queried with a short timeout so the widget poll never blocks on it.
	byTask := map[string]sandbox.TaskStats{}
	if provider, ok := s.sandboxClient.(TaskStatsProvider); ok {
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		if resp, terr := provider.TaskStats(ctx); terr == nil {
			for _, ts := range resp.Tasks {
				byTask[ts.TaskID] = ts
			}
		}
		cancel()
	}
	now := time.Now().Unix()
	dtos := make([]taskResourceDTO, 0, len(list))
	for _, t := range list {
		if isTerminalStatus(t.lifecycleSnapshot().Status) {
			continue // the widget lists live/active tasks; terminal ones are in the tasks page
		}
		m := metrics[t.ExpID]
		dto := taskResourceDTO{
			ID:           t.ID,
			Name:         t.lifecycleSnapshot().Name,
			Status:       s.resolvedTaskStatus(t),
			Paused:       t.lifecycleSnapshot().Paused,
			TaskMode:     t.TaskMode,
			CreatedUnix:  t.CreatedAt,
			GoalsTotal:   m.Goals.Total,
			GoalsMet:     m.Goals.Met,
			InFlight:     m.RunningIntents,
			Findings:     FindingSeverityDTO{Critical: m.Findings.Critical, High: m.Findings.High, Medium: m.Findings.Medium, Low: m.Findings.Low},
			Tokens:       tokenTotalDTO(m.Tokens),
			LastActivity: m.LastActivity,
		}
		if t.FirstRunAt > 0 {
			dto.FirstRunUnix = t.FirstRunAt
			dto.RunSeconds = now - t.FirstRunAt
			if dto.RunSeconds < 0 {
				dto.RunSeconds = 0
			}
		}
		if live := s.engine.LastActivity(t.ID); live > dto.LastActivity {
			dto.LastActivity = live
		}
		if ts, ok := byTask[t.ID]; ok {
			dto.Containers = ts.Containers
			dto.ContainerCPU = ts.CPUPercent
			dto.ContainerMem = ts.MemUsage
		}
		dtos = append(dtos, dto)
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": dtos})
}
