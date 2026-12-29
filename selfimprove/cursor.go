package selfimprove

// cursor.go 2a-1: 按会话的持久 (created_at, id) 游标。
//
// 比较/排序一律走 julianday(created_at)（SQL 侧），不依赖字符串序：
// 服务器时区 Europe/Berlin 有夏令时，created_at 偏移会 +01:00/+02:00 切换，
// 字符串序跨切换点会错；julianday 归一化成 UTC 儒略日，偏移/小数位宽都无碍。
// 游标里存原始 created_at 字符串（展示/一致）+ id（同桶 tiebreak）。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// CursorPos 某会话的扫描游标：已处理到 (CreatedAt, ID)。
type CursorPos struct {
	CreatedAt string `json:"created_at"` // 原始时间串（与 process_details.created_at 一致）
	ID        string `json:"id"`         // uuid，同时间桶内的 tiebreak
}

// CursorStore 持久化游标表 map[conversationID]CursorPos -> <dir>/cursor.json。
// 并发安全；保存走 临时文件 + rename 原子写。
type CursorStore struct {
	mu    sync.Mutex
	path  string
	byCID map[string]CursorPos
}

// NewCursorStore 创建；若 path 指向的文件存在则加载（坏文件忽略并告警）。
func NewCursorStore(path string) *CursorStore {
	s := &CursorStore{path: path, byCID: make(map[string]CursorPos)}
	if path != "" {
		if b, err := os.ReadFile(path); err == nil && len(b) > 0 {
			_ = json.Unmarshal(b, &s.byCID)
			if s.byCID == nil {
				s.byCID = make(map[string]CursorPos)
			}
		}
	}
	return s
}

// Get 取会话游标；ok=false 表示该会话还没有游标（冷启动）。
func (s *CursorStore) Get(conversationID string) (CursorPos, bool) {
	if s == nil {
		return CursorPos{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.byCID[conversationID]
	return p, ok
}

// Set 更新内存游标（不立即落盘；调用方在轮末调 Save）。
func (s *CursorStore) Set(conversationID string, pos CursorPos) {
	if s == nil || conversationID == "" {
		return
	}
	s.mu.Lock()
	s.byCID[conversationID] = pos
	s.mu.Unlock()
}

// Save 原子落盘（临时文件 + rename）。
func (s *CursorStore) Save() error {
	if s == nil || s.path == "" {
		return nil
	}
	s.mu.Lock()
	b, err := json.MarshalIndent(s.byCID, "", "  ")
	s.mu.Unlock()
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// CursorTime 把游标里的 created_at 解析为 time.Time（失败返回零值）。
func (p CursorPos) CursorTime() time.Time {
	return parseTS(p.CreatedAt)
}
