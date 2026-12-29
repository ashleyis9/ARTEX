package serverstatus

// history.go 内存趋势采样：后台每 SampleInterval（10s）采一次每台服务器的 cpu%/mem%，
// 保留 HistoryWindow（30 分钟）的环形点，供前端画趋势图。进程重启即清空（轻量，不落盘）。

import (
	"context"
	"encoding/json"
	"os/exec"
	"sync"
	"time"
)

// SamplePoint 趋势图上的一个点（前端直接画）。
type SamplePoint struct {
	T   int64   `json:"t"`   // unix 秒
	CPU float64 `json:"cpu"` // 0-100
	Mem float64 `json:"mem"` // 0-100
}

type serverHistory struct {
	points []SamplePoint
}

// History 所有服务器的环形采样。
type History struct {
	mu       sync.Mutex
	per      map[string]*serverHistory
	window   time.Duration
	interval time.Duration
}

func NewHistory(window time.Duration) *History {
	if window <= 0 {
		window = 30 * time.Minute
	}
	return &History{per: map[string]*serverHistory{}, window: window, interval: 10 * time.Second}
}

// Add 记录一个点并裁剪过期点。
func (h *History) Add(serverID string, p SamplePoint) {
	if serverID == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	sh := h.per[serverID]
	if sh == nil {
		sh = &serverHistory{}
		h.per[serverID] = sh
	}
	sh.points = append(sh.points, p)
	cutoff := time.Now().Add(-h.window).Unix()
	drop := 0
	for drop < len(sh.points) && sh.points[drop].T < cutoff {
		drop++
	}
	if drop > 0 {
		sh.points = sh.points[drop:]
	}
}

// List 返回某台服务器最近 window 内的点。
func (h *History) List(serverID string) []SamplePoint {
	h.mu.Lock()
	defer h.mu.Unlock()
	sh := h.per[serverID]
	if sh == nil {
		return []SamplePoint{}
	}
	out := make([]SamplePoint, len(sh.points))
	copy(out, sh.points)
	return out
}

// Clear 移除一台服务器的历史（删除服务器时）。
func (h *History) Clear(serverID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.per, serverID)
}

// Sampler 后台采样器：持有 config（可变：增删服务器）+ client + history。
type Sampler struct {
	mu      sync.RWMutex
	cfg     *Config
	baseDir string
	client  *Client
	history *History
	last    map[string]Overview // 最近一次结果（3s 缓存 + 页面快速首屏）
	lastAt  map[string]time.Time
	logf    func(string, ...interface{})
}

func NewSampler(baseDir string, cfg *Config, client *Client, history *History) *Sampler {
	return &Sampler{baseDir: baseDir, cfg: cfg, client: client, history: history, last: map[string]Overview{}, lastAt: map[string]time.Time{}}
}

// Start 每 10s 采一次所有登记服务器（无服务器时也跑定时器，配置变了自动纳入）。
func (s *Sampler) Start(ctx context.Context) {
	go func() {
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.sampleAll(ctx)
			}
		}
	}()
}

func (s *Sampler) sampleAll(ctx context.Context) {
	s.mu.RLock()
	if s.cfg == nil || !s.cfg.Enabled {
		s.mu.RUnlock()
		return
	}
	servers := append([]Server(nil), s.cfg.Servers...)
	s.mu.RUnlock()
	for _, srv := range servers {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		ov := s.client.Fetch(cctx, srv)
		cancel()
		s.mu.Lock()
		s.last[srv.ID] = ov
		s.lastAt[srv.ID] = time.Now()
		s.mu.Unlock()
		if ov.Server.Online {
			s.history.Add(srv.ID, SamplePoint{T: time.Now().Unix(), CPU: ov.CPU.Total, Mem: ov.Mem.Percent})
		}
	}
}

// OverviewCached 返回最近采样（若太旧或没有则现抓一次）+ 写回缓存。
func (s *Sampler) OverviewCached(ctx context.Context, srv Server, maxAge time.Duration) Overview {
	s.mu.RLock()
	ov, ok := s.last[srv.ID]
	at := s.lastAt[srv.ID]
	s.mu.RUnlock()
	if ok && time.Since(at) < maxAge {
		return ov
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	ov = s.client.Fetch(cctx, srv)
	cancel()
	s.mu.Lock()
	s.last[srv.ID] = ov
	s.lastAt[srv.ID] = time.Now()
	s.mu.Unlock()
	if ov.Server.Online {
		s.history.Add(srv.ID, SamplePoint{T: time.Now().Unix(), CPU: ov.CPU.Total, Mem: ov.Mem.Percent})
	}
	return ov
}

// Config 当前配置的副本（给 handler 读）。
func (s *Sampler) Config() *Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

// UpdateConfig 替换配置（增删服务器后调用），并写回 yaml。
func (s *Sampler) UpdateConfig(cfg *Config) error {
	if err := Save(s.baseDir, cfg); err != nil {
		return err
	}
	s.mu.Lock()
	s.cfg = cfg
	s.mu.Unlock()
	return nil
}

// Reset 清空某台缓存（删服务器时）。
func (s *Sampler) Reset(id string) {
	s.mu.Lock()
	delete(s.last, id)
	delete(s.lastAt, id)
	s.mu.Unlock()
	s.history.Clear(id)
}

// LocalVnstat 默认 vnstat runner：本机执行 `vnstat --json`。
func LocalVnstat(ctx context.Context) ([]byte, error) {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return exec.CommandContext(cctx, "vnstat", "--json").Output()
}

func marshalHistoryJSON(points []SamplePoint) []byte {
	b, _ := json.Marshal(points)
	return b
}
