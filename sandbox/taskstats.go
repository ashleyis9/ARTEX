package sandbox

// taskstats.go — per-task sandbox container resource snapshot for artex-runner's
// GET /v1/tasks/stats endpoint (the web panel's server-status widget uses it to
// show which tasks are running and how much CPU/memory their containers use).
//
// The Docker backend reads each tracked task's worker container (and its egress
// proxy when present) via the Docker Engine API's one-shot /stats endpoint.
// A one-shot stats call blocks ~1s while Docker takes two samples, so the whole
// snapshot is bounded by a short context; an unreachable Docker just yields an
// empty list, never an error.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"
)

// TaskContainerStats is one container's current resource usage.
type TaskContainerStats struct {
	Component  string  `json:"component"` // "worker" | "egress-proxy"
	Container  string  `json:"container"`
	Running    bool    `json:"running"`
	CPUPercent float64 `json:"cpu_percent"`
	MemUsage   uint64  `json:"mem_usage"`
	MemLimit   uint64  `json:"mem_limit"`
	MemPercent float64 `json:"mem_percent"`
	PIDs       uint64  `json:"pids"`
}

// TaskStats is one tracked task's container resources.
type TaskStats struct {
	TaskID     string              `json:"task_id"`
	Containers []TaskContainerStats `json:"containers"`
	CPUPercent float64             `json:"cpu_percent"`
	MemUsage   uint64              `json:"mem_usage"`
}

// TaskStatsProvider is the optional backend capability behind GET /v1/tasks/stats.
type TaskStatsProvider interface {
	TaskStats(ctx context.Context) []TaskStats
}

// dockerStatsJSON is the subset of GET /containers/{id}/stats?stream=false that
// the panel needs. system_cpu_usage is only in cpu_stats on one-shot calls (the
// precpu sample carries cpu_usage.total_usage only), which is why CPU% is
// derived from the last second's system delta against the container's own delta.
type dockerStatsJSON struct {
	CPUStats struct {
		CPUUsage struct {
			TotalUsage uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
		SystemCPUUsage uint64 `json:"system_cpu_usage"`
		OnlineCPUs     uint32 `json:"online_cpus"`
	} `json:"cpu_stats"`
	PreCPUStats struct {
		CPUUsage struct {
			TotalUsage uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
		SystemCPUUsage uint64 `json:"system_cpu_usage"`
	} `json:"precpu_stats"`
	MemoryStats struct {
		Usage uint64 `json:"usage"`
		Limit uint64 `json:"limit"`
	} `json:"memory_stats"`
	PidsStats struct {
		Current uint64 `json:"current"`
	} `json:"pids_stats"`
}

// fetchContainerStats reads one container's one-shot stats from the Docker API.
// Stream=false samples over ~1s; the caller's context bounds the wait.
func (b *DockerBackend) fetchContainerStats(ctx context.Context, idOrName string) (TaskContainerStats, bool) {
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	resp, err := b.dockerDo(cctx, http.MethodGet, "/containers/"+url.PathEscape(idOrName)+"/stats?stream=false", nil)
	if err != nil {
		return TaskContainerStats{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return TaskContainerStats{}, false
	}
	var raw dockerStatsJSON
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&raw); err != nil {
		return TaskContainerStats{}, false
	}
	out := TaskContainerStats{
		Container: idOrName,
		Running:   true,
		MemUsage:  raw.MemoryStats.Usage,
		MemLimit:  raw.MemoryStats.Limit,
		PIDs:      raw.PidsStats.Current,
	}
	if out.MemLimit > 0 {
		out.MemPercent = float64(out.MemUsage) / float64(out.MemLimit) * 100
	}
	cpuDelta := float64(raw.CPUStats.CPUUsage.TotalUsage) - float64(raw.PreCPUStats.CPUUsage.TotalUsage)
	sysDelta := float64(raw.CPUStats.SystemCPUUsage) - float64(raw.PreCPUStats.SystemCPUUsage)
	cpus := float64(raw.CPUStats.OnlineCPUs)
	if cpus <= 0 {
		cpus = 1
	}
	if cpuDelta > 0 && sysDelta > 0 {
		out.CPUPercent = cpuDelta / sysDelta * cpus * 100
	}
	return out, true
}

// TaskStats returns the resource snapshot of every tracked task's containers.
// It is a DockerBackend capability (optional interface satisfied by the runner's
// Docker backend); the Kubernetes backend does not implement it yet.
func (b *DockerBackend) TaskStats(ctx context.Context) []TaskStats {
	b.mu.Lock()
	type entry struct {
		taskID  string
		worker  string
		proxy   string
	}
	entries := make([]entry, 0, len(b.tasks))
	for id, tc := range b.tasks {
		if tc == nil {
			continue
		}
		entries = append(entries, entry{taskID: id, worker: tc.workerID, proxy: tc.proxyID})
	}
	b.mu.Unlock()
	// One-shot Docker stats blocks ~1s per container while the daemon takes two
	// samples, so fetch every container concurrently and keep the overall wait
	// bounded by the caller's context.
	type result struct {
		taskID string
		com    string
		name   string
		st     TaskContainerStats
		ok     bool
	}
	var wg sync.WaitGroup
	results := make([]result, len(entries)*2)
	i := 0
	for _, e := range entries {
		if e.worker != "" {
			wg.Add(1)
			go func(idx int, taskID, id string) {
				defer wg.Done()
				st, ok := b.fetchContainerStats(ctx, id)
				results[idx] = result{taskID: taskID, com: ComponentWorker, name: id, st: st, ok: ok}
			}(i, e.taskID, e.worker)
			i++
		}
		if e.proxy != "" {
			wg.Add(1)
			go func(idx int, taskID, id string) {
				defer wg.Done()
				st, ok := b.fetchContainerStats(ctx, id)
				results[idx] = result{taskID: taskID, com: ComponentProxy, name: ProxyName(taskID), st: st, ok: ok}
			}(i, e.taskID, e.proxy)
			i++
		}
	}
	wg.Wait()
	results = results[:i]
	byTask := make(map[string]*TaskStats, len(entries))
	order := make([]string, 0, len(entries))
	for _, e := range entries {
		if _, ok := byTask[e.taskID]; !ok {
			byTask[e.taskID] = &TaskStats{TaskID: e.taskID}
			order = append(order, e.taskID)
		}
	}
	for _, r := range results {
		if r.taskID == "" || !r.ok {
			continue
		}
		ts := byTask[r.taskID]
		if ts == nil {
			continue
		}
		st := r.st
		st.Component = r.com
		st.Container = r.name
		ts.Containers = append(ts.Containers, st)
		ts.CPUPercent += st.CPUPercent
		ts.MemUsage += st.MemUsage
	}
	out := make([]TaskStats, 0, len(order))
	for _, id := range order {
		out = append(out, *byTask[id])
	}
	return out
}

// TaskStatsResponse is the body of GET /v1/tasks/stats.
type TaskStatsResponse struct {
	Tasks []TaskStats `json:"tasks"`
}
