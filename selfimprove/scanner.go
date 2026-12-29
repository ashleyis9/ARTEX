package selfimprove

// scanner.go 一期检测器数据源：事后扫 process_details（按会话、限时间窗、按 created_at 排序）。
// 复用 reflector.New(ConfigForGear(gear)) 当纯库，把扫出的动作依次 Observe，取最近一次非 Continue 裁决。
// 不加热路径钩子、不改 pi_runner；重复结果靠 Detector 指纹去重（同缺口 → 退避/黑名单）。

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/artex/reflector"

	"go.uber.org/zap"
)

// DetailRow 一行过程详情（已是扫描需要的字段）。
type DetailRow struct {
	ID         string
	EventType  string // tool_call | tool_result
	Data       string // JSON
	CreatedAt  string // 原始时间字符串（与库内一致，仅作展示/排序）
	CreatedAtT time.Time
}

// ScannerDeps 由 app.go 注入（直接用 *sql.DB 实现）。
type ScannerDeps struct {
	// ActiveConversations 返回 since 之后有过 tool_call/tool_result 的会话（按最近活跃排序）。
	ActiveConversations func(ctx context.Context, since time.Time) ([]string, error)
	// Rows 返回某会话 since 之后的 tool_call/tool_result 行，按 created_at ASC, rowid ASC。
	Rows func(ctx context.Context, conversationID string, since time.Time, limit int) ([]DetailRow, error)
	// Gear 返回当前档位名（用于 reflector.ConfigForGear）。
	Gear func() string
	// 5a: ReflectorConfig 返回当前有效反射器阈值（gear 优先；原子快照，切档与扫描并发一致）。
	// 不注入时回落到 reflector.ConfigForGear(Gear())。
	ReflectorConfig func() reflector.Config
}

type ScannerConfig struct {
	Window     time.Duration // 冷启动（无游标）时的回看窗口，默认 2h
	MaxRows    int           // 每会话每轮最多读多少行
	Interval   time.Duration // 定时扫描间隔，默认 60s
	ActiveSpan time.Duration // 找活跃会话的回看跨度，默认 2h
	// 2a-1: 持久 (created_at,id) 游标
	Backtrack  time.Duration // 回扫窗（回退多久重读一次，防晚提交漏行），默认 2s
	CursorFile string        // 游标 JSON 路径；空=不持久化
	// 2a-4: 缺口回放素材；nil=不存
	Replays *ReplayStore
}

func DefaultScannerConfig() ScannerConfig {
	cfg := ScannerConfig{Window: 2 * time.Hour, MaxRows: 4000, Interval: time.Minute, ActiveSpan: 2 * time.Hour, Backtrack: 2 * time.Second}
	// 可选环境变量覆盖（调试/调参用）：CS2K_SELFIMPROVE_WINDOW / CS2K_SELFIMPROVE_INTERVAL
	if v := strings.TrimSpace(os.Getenv("CS2K_SELFIMPROVE_WINDOW")); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			cfg.Window = d
			cfg.ActiveSpan = d
		}
	}
	if v := strings.TrimSpace(os.Getenv("CS2K_SELFIMPROVE_INTERVAL")); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			cfg.Interval = d
		}
	}
	return cfg
}

type Scanner struct {
	mgr      *Manager
	deps     ScannerDeps
	cfg      ScannerConfig
	log      *zap.Logger
	cursors  *CursorStore           // 2a-1 持久游标（可为 nil）
	recentID map[string]map[string]time.Time // 2a-1 回扫窗内已处理 id（内存，按会话）

	// 心跳（可观测性）：最近一次扫描时间/轮数/摘要（内存）
	hbMu       sync.Mutex
	lastScanAt time.Time
	scanCount  int
	lastSummary string
}

// Heartbeat 最近一次扫描的心跳（只读）。
type Heartbeat struct {
	LastScanAt  time.Time `json:"last_scan_at,omitempty"`
	ScanCount   int       `json:"scan_count"`
	LastSummary string    `json:"last_summary,omitempty"`
}

// Heartbeat 返回扫描心跳。
func (s *Scanner) Heartbeat() Heartbeat {
	if s == nil {
		return Heartbeat{}
	}
	s.hbMu.Lock()
	defer s.hbMu.Unlock()
	return Heartbeat{LastScanAt: s.lastScanAt, ScanCount: s.scanCount, LastSummary: s.lastSummary}
}

func NewScanner(mgr *Manager, deps ScannerDeps, cfg ScannerConfig, log *zap.Logger) *Scanner {
	d := DefaultScannerConfig()
	if cfg.Window > 0 {
		d.Window = cfg.Window
	}
	if cfg.MaxRows > 0 {
		d.MaxRows = cfg.MaxRows
	}
	if cfg.Interval > 0 {
		d.Interval = cfg.Interval
	}
	if cfg.ActiveSpan > 0 {
		d.ActiveSpan = cfg.ActiveSpan
	}
	if cfg.Backtrack > 0 {
		d.Backtrack = cfg.Backtrack
	}
	d.CursorFile = cfg.CursorFile
	d.Replays = cfg.Replays
	if d.Backtrack <= 0 {
		d.Backtrack = 2 * time.Second
	}
	if log == nil {
		log = zap.NewNop()
	}
	sc := &Scanner{mgr: mgr, deps: deps, cfg: d, log: log, recentID: make(map[string]map[string]time.Time)}
	if d.CursorFile != "" {
		sc.cursors = NewCursorStore(d.CursorFile)
	}
	return sc
}

// Start 后台循环扫描，直到 ctx 取消。
func (s *Scanner) Start(ctx context.Context) {
	if s == nil || s.mgr == nil {
		return
	}
	t := time.NewTicker(s.cfg.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.ScanOnce(ctx)
		}
	}
}

const tsLayout = "2006-01-02 15:04:05.999999999-07:00"

func parseTS(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	for _, l := range []string{tsLayout, "2006-01-02 15:04:05.999999999", "2006-01-02 15:04:05", time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(l, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

// scanOutcome 单个会话一轮扫描的结果（供 ScanOnce 汇总心跳）。
type scanOutcome struct {
	newRows  int    // 本轮新增（游标后）的行数
	gapConv  string // 本轮产生缺口的会话（无则空）
	gapSig   string // 缺口信号名（无则空）
}

// ScanOnce 扫描一轮：找活跃会话 → 每会话喂真正 reflector → 有缺口交 Manager。
func (s *Scanner) ScanOnce(ctx context.Context) {
	if s == nil || s.mgr == nil || s.deps.ActiveConversations == nil || s.deps.Rows == nil {
		return
	}
	started := time.Now()
	now := started
	convs, err := s.deps.ActiveConversations(ctx, now.Add(-s.cfg.ActiveSpan))
	if err != nil {
		s.log.Warn("selfimprove 扫描: 取活跃会话失败", zap.Error(err))
		return
	}
	var totalRows, gapN int
	var gapSig, gapConv string
	for _, cid := range convs {
		if ctx.Err() != nil {
			return
		}
		oc := s.scanConversation(ctx, cid, now)
		totalRows += oc.newRows
		if oc.gapSig != "" {
			gapN++
			gapSig = oc.gapSig
			gapConv = oc.gapConv
		}
	}
	// nit3: 回收不在本轮活跃会话里的 recentID 外层 key（防长跑内存涨）。
	active := make(map[string]bool, len(convs))
	for _, cid := range convs {
		active[cid] = true
	}
	for cid := range s.recentID {
		if !active[cid] {
			delete(s.recentID, cid)
		}
	}
	// 3a-3: 每轮末尾做一次「确认有效」结算（promoted 过确认窗未复发 → confirmed + 清 replay）。
	if n := s.mgr.ConfirmDue(now); n > 0 {
		s.log.Info("selfimprove: 确认有效提案", zap.Int("count", n))
	}
	// 心跳：更新内存状态 + 写一条 scan 摘要进账本（每轮 1 条，让人看得见在跑）。
	ms := time.Since(started).Milliseconds()
	summary := fmt.Sprintf("扫描: 活跃会话 %d · 新行 %d · 耗时 %dms · %s", len(convs), totalRows, ms, map[bool]string{true: "缺口 " + gapSig + " (" + shortConv(gapConv) + ")", false: "无缺口"}[gapN > 0])
	s.hbMu.Lock()
	s.lastScanAt = started
	s.scanCount++
	s.lastSummary = summary
	s.hbMu.Unlock()
	if s.mgr.Ledger() != nil {
		s.mgr.Ledger().Scan("", "", summary)
	}
}

func shortConv(cid string) string {
	if len(cid) > 8 {
		return cid[:8]
	}
	return cid
}

func (s *Scanner) scanConversation(ctx context.Context, conversationID string, now time.Time) scanOutcome {
	var out scanOutcome
	// 2a-1: 读游标（用于「判新」：只有裁决触发点落在游标之后才 OnSignal，避免同一 gap 每轮重复触发）
	var cur CursorPos
	hasCur := false
	if s.cursors != nil {
		cur, hasCur = s.cursors.Get(conversationID)
	}
	// 2a 改进（跨轮累计）：每轮从 now-Window（默认 2h）重读全会话窗口并重放 reflector ——
	// reflector 计数天然跨轮连续，慢任务（几分钟 1 个动作）也能凑齐阈值。
	// 游标只决定「裁决是否为新」（触发点需在游标之后）；游标之前的老信号不重复报。
	since := now.Add(-s.cfg.Window)
	rows, err := s.deps.Rows(ctx, conversationID, since, s.cfg.MaxRows)
	if err != nil {
		s.log.Warn("selfimprove 扫描: 读 process_details 失败", zap.String("conv", conversationID), zap.Error(err))
		return out
	}
	if len(rows) == 0 {
		return out
	}
	// 回扫窗/晚提交去重：filterRows 现在只用来（a）算 newRows（游标之后或回扫窗内首次见的行）和（b）清理 recentID；
	// 喂 reflector 的仍是完整窗口 rows（重放）。
	newRows := s.filterRows(conversationID, rows, cur, hasCur)
	out.newRows = len(newRows)
	built, strategyBlocked := buildActions(rows)
	if len(built) == 0 {
		return out
	}
	var rcfg reflector.Config
	if s.deps.ReflectorConfig != nil {
		rcfg = s.deps.ReflectorConfig()
	} else {
		gear := ""
		if s.deps.Gear != nil {
			gear = s.deps.Gear()
		}
		rcfg = reflector.ConfigForGear(gear)
	}
	r := reflector.New(rcfg)

	var last *reflector.Decision
	lastIdx := -1
	lastContinueIdx := -1
	for i, b := range built {
		d := r.Observe(b.act)
		if d.Verdict != reflector.Continue && d.Signal != "tripped" {
			dd := d
			last = &dd
			lastIdx = i
		} else if d.Verdict == reflector.Continue {
			lastContinueIdx = i
		}
	}
	// 策略拦截（tool not allowed）只记账、不进采购路径
	for _, tool := range strategyBlocked {
		s.mgr.OnStrategyBlocked(conversationID, tool)
	}
	// 推进游标到本轮读到的最晚一行（按时间，再按 id）。
	if s.cursors != nil {
		maxPos := maxCursorPos(rows, cur, hasCur)
		if maxPos.ID != "" {
			s.cursors.Set(conversationID, maxPos)
			if err := s.cursors.Save(); err != nil {
				s.log.Warn("selfimprove 扫描: 游标落盘失败", zap.Error(err))
			}
		}
	}
	if last == nil || !IsCapabilitySignal(last.Signal) {
		return out
	}
	// 命门（判新闸）：只有当「裁决触发点」对应动作落在游标之后（即本轮新行参与了该裁决）才 OnSignal；
	// 否则说明这是窗口重放出来的旧信号（上一轮已报过），跳过，避免同一 gap 每轮重复触发刷 gate。
	if hasCur && !rowAfterCursor(built[lastIdx], cur) {
		return out
	}
	// 2a-4: 只有 detector 放行的 gap 才写 replay（被退避抑制的不写，避免刷文件）。
	gap, suppressed := s.mgr.Detector().OnSignal(conversationID, last.Signal, last.Reason)
	if gap == nil {
		if suppressed != "" {
			s.mgr.Ledger().Gate(CapabilityGap{TaskID: conversationID, Signal: last.Signal, Reason: last.Reason}, suppressed)
		}
		if suppressed == "blacklist" {
			s.mgr.OnBlacklisted(conversationID, last.Signal, last.Reason)
		}
		return out
	}
	out.gapConv = conversationID
	out.gapSig = gap.Signal
	if s.cfg.Replays != nil && lastIdx >= 0 {
		start := lastContinueIdx + 1
		if start < 0 {
			start = 0
		}
		if start > lastIdx {
			start = lastIdx
		}
		// 最多取最近 60 个动作
		if lastIdx-start+1 > 60 {
			start = lastIdx - 59
		}
		rf := ReplayFile{GapID: gap.ID, TaskID: conversationID, Signal: gap.Signal, Reason: gap.Reason, At: gap.At}
		for _, b := range built[start : lastIdx+1] {
			rf.Actions = append(rf.Actions, ReplayAct{Tool: b.act.Tool, Args: b.act.Args, Success: b.act.Success, Result: b.result, At: b.atStr})
		}
		if err := s.cfg.Replays.Save(rf); err != nil {
			s.log.Warn("selfimprove 扫描: 写 replay 失败", zap.Error(err))
		}
	}
	s.mgr.HandleGap(*gap)
	return out
}

// rowAfterCursor 判断一个 builtAction 的触发点是否在游标之后（或同桶 id 更大）。
func rowAfterCursor(b builtAction, cur CursorPos) bool {
	ct := cur.CursorTime()
	if ct.IsZero() {
		return true
	}
	t := b.atT
	if t.IsZero() {
		return false
	}
	if t.After(ct) {
		return true
	}
	if t.Equal(ct) && b.id > cur.ID {
		return true
	}
	return false
}

// filterRows 按游标过滤：保留游标之后的全部行，以及回扫窗内未见过 id 的行（晚提交）。
func (s *Scanner) filterRows(conversationID string, rows []DetailRow, cur CursorPos, hasCur bool) []DetailRow {
	recent := s.recentID[conversationID]
	if recent == nil {
		recent = make(map[string]time.Time)
		s.recentID[conversationID] = recent
	}
	var ct time.Time
	if hasCur {
		ct = cur.CursorTime()
	}
	cutoff := time.Time{}
	if !ct.IsZero() {
		cutoff = ct.Add(-s.cfg.Backtrack)
	}
	out := make([]DetailRow, 0, len(rows))
	for _, r := range rows {
		t := r.CreatedAtT
		if t.IsZero() {
			t = parseTS(r.CreatedAt)
		}
		keep := true
		if hasCur && !ct.IsZero() {
			after := t.After(ct) || (t.Equal(ct) && r.ID > cur.ID)
			if !after {
				// 游标之前/同桶：只有在回扫窗内且没见过 id 才保留（晚提交）
				if t.Before(cutoff) {
					keep = false
				} else if _, seen := recent[r.ID]; seen {
					keep = false
				}
			}
		}
		if keep {
			out = append(out, r)
			if !t.IsZero() {
				recent[r.ID] = t
			}
		}
	}
	// 清理回扫窗外的旧 id，防无界涨
	if !cutoff.IsZero() {
		for id, t := range recent {
			if t.Before(cutoff) {
				delete(recent, id)
			}
		}
	}
	return out
}

// maxCursorPos 返回 rows 里最晚的 (created_at, id)；与旧游标比较取更大者。
func maxCursorPos(rows []DetailRow, cur CursorPos, hasCur bool) CursorPos {
	best := cur
	bestT := time.Time{}
	if hasCur {
		bestT = cur.CursorTime()
	}
	for _, r := range rows {
		t := r.CreatedAtT
		if t.IsZero() {
			t = parseTS(r.CreatedAt)
		}
		if t.IsZero() {
			continue
		}
		if bestT.IsZero() || t.After(bestT) || (t.Equal(bestT) && r.ID > best.ID) {
			best = CursorPos{CreatedAt: r.CreatedAt, ID: r.ID}
			bestT = t
		}
	}
	return best
}

type callArgs struct {
	tool string
	args string
}

// builtAction 是一个 tool_result 对应的动作 + 结果摘要（回放素材用）。
type builtAction struct {
	act    reflector.Action
	result string
	atStr  string
	atT    time.Time // 触发点（所在 tool_result 行）的时间
	id     string    // 触发点（所在 tool_result 行）的 id（同日同时刻排序用）
}

// buildActions 把 tool_call + tool_result 配对成 reflector.Action（按时间顺序）。
// 另返回「tool not allowed」被策略挡的工具名（与能力缺口无关）。
func buildActions(rows []DetailRow) (built []builtAction, strategyBlocked []string) {
	calls := make(map[string]callArgs)
	for _, row := range rows {
		var data map[string]interface{}
		_ = json.Unmarshal([]byte(row.Data), &data)
		toolName, _ := data["toolName"].(string)
		if toolName == "" {
			toolName, _ = data["tool"].(string)
		}
		callID, _ := data["toolCallId"].(string)
		if callID == "" {
			callID, _ = data["toolUseId"].(string)
		}
		if row.EventType == "tool_call" || row.EventType == "tool_use" {
			if toolName != "" && callID != "" {
				calls[callID] = callArgs{tool: toolName, args: PrepareCallArgs(data)}
			}
			continue
		}
		if row.EventType != "tool_result" {
			continue
		}
		isErr := boolField(data, "isError") || (fieldExists(data, "success") && !boolField(data, "success"))
		result, _ := data["result"].(string)
		if result == "" {
			result, _ = data["message"].(string)
		}
		at := row.CreatedAtT
		if at.IsZero() {
			at = parseTS(row.CreatedAt)
		}
		if strings.Contains(result, "tool not allowed:") && toolName != "" {
			strategyBlocked = append(strategyBlocked, toolName)
		}
		if toolName == "" {
			continue
		}
		args := ""
		if c, ok := calls[callID]; ok && c.tool == toolName {
			args = c.args
		}
		built = append(built, builtAction{
			act: reflector.Action{
				Tool:        toolName,
				Args:        args,
				Success:     !isErr,
				ProgressKey: fnvKey(result),
				At:          at,
			},
			result: result,
			atStr:  row.CreatedAt,
			atT:    at,
			id:     row.ID,
		})
	}
	return built, strategyBlocked
}

func boolField(m map[string]interface{}, k string) bool {
	v, ok := m[k]
	if !ok || v == nil {
		return false
	}
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return strings.EqualFold(t, "true")
	default:
		return false
	}
}

func fieldExists(m map[string]interface{}, k string) bool {
	_, ok := m[k]
	return ok
}

func fnvKey(s string) string {
	if s == "" {
		return ""
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	return strconv.FormatUint(h.Sum64(), 16)
}

// PrepareCallArgs 是给 ScannerDeps 实现方用的小工具：把 tool_call 行里的 arguments 折成稳定串。
func PrepareCallArgs(data map[string]interface{}) string {
	args, ok := data["arguments"]
	if !ok || args == nil {
		return ""
	}
	if s, ok := args.(string); ok {
		return s
	}
	if b, err := json.Marshal(args); err == nil {
		return string(b)
	}
	return ""
}

