package selfimprove

// replay.go 2a-4: 缺口回放素材存档（prover/策略层 A/B 的输入）。
// 存触发缺口那段「最后一次 Continue → last」的卡死 streak 动作序列；
// 落 data/selfimprove/replays/<gapID>.json（仅本地）；有数量上限。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// ReplayAct 一个动作（tool_call 名+参数 + tool_result 摘要）。
type ReplayAct struct {
	Tool    string `json:"tool"`
	Args    string `json:"args"`    // 已脱敏、截断
	Success bool   `json:"success"`
	Result  string `json:"result"`  // 摘要，截断
	At      string `json:"at"`
}

// ReplayFile 一个缺口的回放素材。
type ReplayFile struct {
	GapID   string      `json:"gap_id"`
	TaskID  string      `json:"task_id"`
	Signal  string      `json:"signal"`
	Reason  string      `json:"reason"`
	At      time.Time   `json:"at"`
	Actions []ReplayAct `json:"actions"`
}

const (
	replayArgsMax   = 2000
	replayResultMax = 1000
	replayMaxFiles  = 500
)

// ReplayStore 管理 replays 目录。并发安全。
type ReplayStore struct {
	mu   sync.Mutex
	dir  string
	max  int
	Sanitize func(string) string // 可选脱敏（app.go 注入 logsan）
}

func NewReplayStore(dir string, san func(string) string) *ReplayStore {
	if san == nil {
		san = func(s string) string { return s }
	}
	return &ReplayStore{dir: dir, max: replayMaxFiles, Sanitize: san}
}

func truncateRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// Save 脱敏+截断后写 <dir>/<gapID>.json；同时按数量上限丢最旧（按 mtime）。
func (s *ReplayStore) Save(rf ReplayFile) error {
	if s == nil || s.dir == "" || rf.GapID == "" {
		return nil
	}
	// 脱敏 + 截断
	if len(rf.Actions) > 0 {
		acts := make([]ReplayAct, len(rf.Actions))
		for i, a := range rf.Actions {
			acts[i] = ReplayAct{
				Tool:    a.Tool,
				Args:    truncateRunes(s.Sanitize(a.Args), replayArgsMax),
				Success: a.Success,
				Result:  truncateRunes(s.Sanitize(a.Result), replayResultMax),
				At:      a.At,
			}
		}
		rf.Actions = acts
	}
	rf.Reason = truncateRunes(s.Sanitize(rf.Reason), replayArgsMax)

	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(rf, "", "  ")
	if err != nil {
		return err
	}
	p := filepath.Join(s.dir, rf.GapID+".json")
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	s.pruneLocked()
	return nil
}

// Load 读一个缺口的回放素材。
func (s *ReplayStore) Load(gapID string) (*ReplayFile, error) {
	if s == nil || s.dir == "" || gapID == "" {
		return nil, os.ErrNotExist
	}
	b, err := os.ReadFile(filepath.Join(s.dir, gapID+".json"))
	if err != nil {
		return nil, err
	}
	var rf ReplayFile
	if err := json.Unmarshal(b, &rf); err != nil {
		return nil, err
	}
	return &rf, nil
}

// Remove 删一个缺口的回放素材（候选 discard / gap 拉黑时调）。
func (s *ReplayStore) Remove(gapID string) {
	if s == nil || s.dir == "" || gapID == "" {
		return
	}
	_ = os.Remove(filepath.Join(s.dir, gapID+".json"))
}

// pruneLocked 文件数超过 max 时按 mtime 丢最旧。调用方不加锁则自己拿锁。
func (s *ReplayStore) pruneLocked() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneInner()
}

func (s *ReplayStore) pruneInner() {
	ents, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	type fi struct {
		name string
		mod  time.Time
	}
	var files []fi
	for _, e := range ents {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		if info, err := e.Info(); err == nil {
			files = append(files, fi{e.Name(), info.ModTime()})
		}
	}
	if len(files) <= s.max {
		return
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.Before(files[j].mod) })
	for i := 0; i < len(files)-s.max; i++ {
		_ = os.Remove(filepath.Join(s.dir, files[i].name))
	}
}
