package selfimprove

// threshold.go 5a: 阈值层（gear 优先）。
//   - 白名单 8 个趋势阈值 key（精确匹配 + 范围校验）；硬熔断 max_actions/max_wall_clock/history_cap 显式拒绝、永不进白名单。
//   - 有效阈值 = 策略覆盖（且 gear 匹配）叠加到 ConfigForGear(curGear)；否则 = ConfigForGear(curGear)。
//   - 切 gear：标 stale（不删档，可审计），gear 预设赢。
//   - 回滚也守 gear 优先：按当前 gear 重算（gear 对得上才叠加上一份覆盖，否则只回 gear 预设）。
//   - 原子读：ReflectorConfig() 在 store 的锁内算出整体 Config（gear + 覆盖一起取），并发切档不会半新半旧。

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/artex/reflector"
)

// thresholdKeyWhitelist 5a: 8 个趋势阈值 key → 合法范围 [min,max]。
var thresholdKeyWhitelist = map[string][2]int{
	"repeat_change_threshold": {2, 20},
	"repeat_halt_threshold":   {3, 40},
	"oscillation_window":      {3, 20},
	"oscillation_distinct":    {1, 5},
	"no_progress_change":      {2, 30},
	"no_progress_halt":        {4, 60},
	"error_streak_change":     {2, 20},
	"error_streak_halt":       {3, 40},
}

// thresholdHardExcluded 5a: 硬熔断/内部字段——显式拒绝（字面拒，不是靠没列）。
var thresholdHardExcluded = map[string]bool{
	"max_actions":    true, // 硬熔断上限（绝对跑飞刹车，红线，永不进白名单）
	"max_wall_clock": true, // 硬熔断时长上限
	"history_cap":    true, // 内部历史窗口
}

// ValidateThresholdOverrides 5a: key 白名单 + 硬熔断显式拒绝 + 范围校验。返回错误信息（空=合法）。
func ValidateThresholdOverrides(ov map[string]int) string {
	if len(ov) == 0 {
		return "overrides 不能为空"
	}
	for k, v := range ov {
		lk := strings.ToLower(strings.TrimSpace(k))
		if thresholdHardExcluded[lk] {
			return "硬熔断/内部字段不可改（永不进白名单）: " + k
		}
		rng, ok := thresholdKeyWhitelist[lk]
		if !ok {
			return "key 不在白名单: " + k
		}
		if v < rng[0] || v > rng[1] {
			return "值越界: " + k + " 需在 [" + itoa(rng[0]) + "," + itoa(rng[1]) + "] 内"
		}
	}
	return ""
}

// Overlay 5a: 把 overrides 叠到 base 上，返回 sanitize 后的生效 Config。
// 注意 sanitize 是 reflector 包的私有方法，这里做等价修正（halt>=change、history_cap >= oscillation_window）。
func Overlay(base reflector.Config, ov map[string]int) reflector.Config {
	c := base
	for k, v := range ov {
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "repeat_change_threshold":
			c.RepeatChangeThreshold = v
		case "repeat_halt_threshold":
			c.RepeatHaltThreshold = v
		case "oscillation_window":
			c.OscillationWindow = v
		case "oscillation_distinct":
			c.OscillationDistinct = v
		case "no_progress_change":
			c.NoProgressChange = v
		case "no_progress_halt":
			c.NoProgressHalt = v
		case "error_streak_change":
			c.ErrorStreakChange = v
		case "error_streak_halt":
			c.ErrorStreakHalt = v
		}
	}
	// 等价 sanitize（与 reflector.Config.sanitize 一致）
	if c.RepeatHaltThreshold > 0 && c.RepeatChangeThreshold > c.RepeatHaltThreshold {
		c.RepeatHaltThreshold = c.RepeatChangeThreshold
	}
	if c.NoProgressHalt > 0 && c.NoProgressChange > c.NoProgressHalt {
		c.NoProgressHalt = c.NoProgressChange
	}
	if c.ErrorStreakHalt > 0 && c.ErrorStreakChange > c.ErrorStreakHalt {
		c.ErrorStreakHalt = c.ErrorStreakChange
	}
	cap := c.HistoryCap
	if cap <= 0 {
		cap = 64
	}
	if c.OscillationWindow > cap {
		cap = c.OscillationWindow
	}
	c.HistoryCap = cap
	return c
}

// ThresholdSnapshot 5a: 持久化快照 {gear, overrides, stale}。
type ThresholdSnapshot struct {
	Gear      string         `json:"gear"`
	Overrides map[string]int `json:"overrides"`
	Stale     bool           `json:"stale,omitempty"` // 切档作废：保留档、不生效（可审计）
}

// ThresholdStore 5a: 线程安全，一把锁管 gear+覆盖+快照计算（原子读）。
type ThresholdStore struct {
	mu   sync.Mutex
	path string
	snap ThresholdSnapshot
	gear func() string // 当前 gear 名（app.go 注入：string(enhancedCtl.Gear())）
	base func(string) reflector.Config // ConfigForGear
}

func NewThresholdStore(path string, gearFn func() string, baseFn func(string) reflector.Config) *ThresholdStore {
	s := &ThresholdStore{path: path, gear: gearFn, base: baseFn}
	s.load()
	return s
}

func (s *ThresholdStore) load() {
	if s == nil || s.path == "" {
		return
	}
	b, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var sn ThresholdSnapshot
	if json.Unmarshal(b, &sn) == nil {
		s.snap = sn
	}
}

func (s *ThresholdStore) save() {
	if s == nil || s.path == "" {
		return
	}
	b, err := json.MarshalIndent(s.snap, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return
	}
	tmp := s.path + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, s.path)
	}
}

// Active 5a: 当前生效的 overrides（仅当 gear 匹配且未 stale）。
func (s *ThresholdStore) activeOverridesLocked(curGear string) map[string]int {
	if s.snap.Stale || s.snap.Gear != curGear || len(s.snap.Overrides) == 0 {
		return nil
	}
	return s.snap.Overrides
}

// EffectiveConfig 5a: 有效阈值 = Overlay(ConfigForGear(curGear), activeOverrides)。原子（锁内算完）。
func (s *ThresholdStore) EffectiveConfig() reflector.Config {
	if s == nil {
		return reflector.Config{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := ""
	if s.gear != nil {
		cur = s.gear()
	}
	base := reflector.Config{}
	if s.base != nil {
		base = s.base(cur)
	}
	ov := s.activeOverridesLocked(cur)
	if ov == nil {
		return base
	}
	return Overlay(base, ov)
}

// RawBase 5a: 当前 gear 的 base（无覆盖），供 HITL 显示旧值。
func (s *ThresholdStore) RawBase() reflector.Config {
	if s == nil || s.base == nil {
		return reflector.Config{}
	}
	cur := ""
	if s.gear != nil {
		cur = s.gear()
	}
	return s.base(cur)
}

// Snapshot 5a: 只读快照（给 UI / ledger 展示）。
func (s *ThresholdStore) Snapshot() ThresholdSnapshot {
	if s == nil {
		return ThresholdSnapshot{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := s.snap
	if cp.Overrides != nil {
		m := make(map[string]int, len(cp.Overrides))
		for k, v := range cp.Overrides {
			m[k] = v
		}
		cp.Overrides = m
	}
	return cp
}

// Set 5a: 写入覆盖（带当前 gear），落盘。
func (s *ThresholdStore) Set(overrides map[string]int) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := ""
	if s.gear != nil {
		cur = s.gear()
	}
	cp := make(map[string]int, len(overrides))
	for k, v := range overrides {
		cp[strings.ToLower(strings.TrimSpace(k))] = v
	}
	s.snap = ThresholdSnapshot{Gear: cur, Overrides: cp}
	s.save()
}

// Restore 5a: 回滚时按当前 gear 重算：
//   - 若上一份 overlay 的 gear == 当前 gear → 叠加上一份覆盖；
//   - 否则只回 gear 预设（stale/清空 overrides）——防陈旧 overlay 借回滚复活。
func (s *ThresholdStore) Restore(prevGear string, prevOverrides map[string]int, prevStale bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := ""
	if s.gear != nil {
		cur = s.gear()
	}
	if !prevStale && prevGear == cur && len(prevOverrides) > 0 {
		cp := make(map[string]int, len(prevOverrides))
		for k, v := range prevOverrides {
			cp[k] = v
		}
		s.snap = ThresholdSnapshot{Gear: cur, Overrides: cp}
	} else {
		s.snap = ThresholdSnapshot{Gear: cur, Stale: true}
	}
	s.save()
}

// InvalidateForGear 5a: gear 切换时调用——把现有覆盖标 stale（保留档、不生效，可审计）。
func (s *ThresholdStore) InvalidateForGear(newGear string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.snap.Overrides) > 0 || s.snap.Gear != "" {
		s.snap.Stale = true
		s.snap.Gear = newGear
		s.save()
	}
}

// Now 5a（防 unused）——
var _ = time.Now

// ───────────────────────── 5a: Manager 侧阈值提案 ─────────────────────────

// ProposeThreshold 5a: 人 POST 阈值覆盖 → 校验 → 走 3c Proposal/HITL 管道（Kind=CandStrategy, StrategyKind=threshold）。
// 只人 POST（无自动提）；S0/S1/S2 与 3c 一致（S0 skip / S1 ledger / S2 proposal→HITL）。
func (m *Manager) ProposeThreshold(ctx context.Context, overrides map[string]int, note string) (*StrategyResult, error) {
	if m == nil || m.opt.ThresholdStore == nil {
		return nil, fmt.Errorf("阈值层未配置")
	}
	if msg := ValidateThresholdOverrides(overrides); msg != "" {
		return nil, fmt.Errorf("%s", msg)
	}
	// 归一化 key 小写
	norm := make(map[string]int, len(overrides))
	for k, v := range overrides {
		norm[strings.ToLower(strings.TrimSpace(k))] = v
	}
	// 生效值（sanitize 后）——HITL 展示用
	base := m.opt.ThresholdStore.RawBase()
	eff := Overlay(base, norm)
	// 旧生效值（当前）
	cur := m.opt.ThresholdStore.EffectiveConfig()
	// 展示用：覆盖请求的 key + 因 sanitize 隐含变化的 key（如 change 抬升导致 halt 被动夹高）都列出来。
	showKeys := keysOf(norm)
	for _, k := range whitelistKeys() {
		seen := false
		for _, x := range showKeys {
			if x == k {
				seen = true
				break
			}
		}
		if !seen && thresholdValueOf(eff, k) != thresholdValueOf(cur, k) {
			showKeys = append(showKeys, k)
		}
	}
	before := thresholdValues(cur, showKeys)
	after := thresholdValues(eff, showKeys)

	gapID := "threshold-" + HashSHA256(fmt.Sprint(norm))[:12]
	gap := CapabilityGap{ID: gapID, TaskID: "threshold", Signal: "threshold_diff", Reason: note}
	res := &StrategyResult{Key: "threshold", GapID: gapID,
		BeforeHash: HashSHA256(fmt.Sprint(before)), AfterHash: HashSHA256(fmt.Sprint(after))}
	st := m.opt.Governor.Strength()
	if st == S0 {
		res.Status = "skipped"
		res.Reason = "S0 关：不处理"
		return res, nil
	}
	ledgerMsg := fmt.Sprintf("阈值建议: %v（生效: %v）", norm, after)
	if st == S1 {
		m.opt.Ledger.append(Record{Kind: RecStrategySuggested, GapID: gapID, TaskID: "threshold", Message: ledgerMsg})
		res.Status = "suggested"
		return res, nil
	}
	// S2: 人点头才生效（Proposal→HITL）；精简 Guard（无正文）
	cand := Candidate{
		Kind: CandStrategy, Name: "threshold", Source: "threshold",
		Detail: fmt.Sprintf("threshold: %v", after), // 仅数值/键名（白名单 key、整数），无红线词
		StrategyKind: "threshold", StrategyThresholds: norm,
	}
	if err := m.opt.Governor.Guard(cand); err != nil {
		m.opt.Ledger.Blocked(gap, cand, err)
		res.Status = "rejected"
		res.Reason = err.Error()
		return res, nil
	}
	prop := m.opt.Proposals.Add(&Proposal{
		GapID: gapID, TaskID: "threshold", Signal: "threshold_diff", Kind: CandStrategy, Name: "threshold",
		Candidate: cand, Status: ProposalPending,
		StrategyKind: "threshold", StrategyThresholds: norm, ThresholdBefore: before, ThresholdAfter: after,
		ExpiresAt: time.Now().Add(m.opt.ProposalTTL),
	})
	m.opt.Ledger.append(Record{Kind: RecProposal, GapID: gapID, TaskID: "threshold",
		Message: fmt.Sprintf("待审批阈值提案: %s 过期 %s", prop.ID, prop.ExpiresAt.Format("15:04:05"))})
	if m.approvalFn() != nil {
		go m.awaitApproval(prop.ID)
	}
	res.Status = "proposal"
	res.ProposalID = prop.ID
	return res, nil
}

// thresholdValueOf 读单个 key 的当前值（展示/对比用）。
func thresholdValueOf(c reflector.Config, key string) int {
	v := thresholdValues(c, []string{key})
	return v[key]
}

// whitelistKeys 白名单 key 列表（稳定序）。
func whitelistKeys() []string {
	out := make([]string, 0, len(thresholdKeyWhitelist))
	for k := range thresholdKeyWhitelist {
		out = append(out, k)
	}
	return out
}

func keysOf(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// thresholdValues 读 Config 的这组 key 的当前值（展示用）。
func thresholdValues(c reflector.Config, keys []string) map[string]int {
	out := make(map[string]int, len(keys))
	for _, k := range keys {
		switch k {
		case "repeat_change_threshold":
			out[k] = c.RepeatChangeThreshold
		case "repeat_halt_threshold":
			out[k] = c.RepeatHaltThreshold
		case "oscillation_window":
			out[k] = c.OscillationWindow
		case "oscillation_distinct":
			out[k] = c.OscillationDistinct
		case "no_progress_change":
			out[k] = c.NoProgressChange
		case "no_progress_halt":
			out[k] = c.NoProgressHalt
		case "error_streak_change":
			out[k] = c.ErrorStreakChange
		case "error_streak_halt":
			out[k] = c.ErrorStreakHalt
		}
	}
	return out
}

// promoteThreshold 5a: 人点头后写入覆盖（带当前 gear）并把有效 Config 热切到 reflector。
func (m *Manager) promoteThreshold(prop *Proposal) (*RollbackSpec, error) {
	if m.opt.ThresholdStore == nil {
		return nil, fmt.Errorf("阈值层未配置")
	}
	// 捕获"上一份"快照用于回滚
	prev := m.opt.ThresholdStore.Snapshot()
	// 写覆盖 + 落盘
	m.opt.ThresholdStore.Set(prop.StrategyThresholds)
	if m.opt.ApplyReflector != nil {
		m.opt.ApplyReflector(m.opt.ThresholdStore.EffectiveConfig())
	}
	// 回滚信息：上一份（gear+overrides+stale）
	aux, _ := json.Marshal(prev)
	return &RollbackSpec{Kind: "threshold", Ref: "threshold", Aux: string(aux)}, nil
}

// rollbackThreshold 5a: 回滚守 gear 优先——按当前 gear 重算（gear 对得上才叠加上一份覆盖，否则只回 gear 预设）。
func (m *Manager) rollbackThreshold(spec *RollbackSpec) error {
	if m.opt.ThresholdStore == nil {
		return fmt.Errorf("阈值层未配置")
	}
	var prev ThresholdSnapshot
	if err := json.Unmarshal([]byte(spec.Aux), &prev); err != nil {
		return fmt.Errorf("回滚快照解析失败: %w", err)
	}
	m.opt.ThresholdStore.Restore(prev.Gear, prev.Overrides, prev.Stale)
	if m.opt.ApplyReflector != nil {
		m.opt.ApplyReflector(m.opt.ThresholdStore.EffectiveConfig())
	}
	return nil
}
