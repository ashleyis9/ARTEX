package selfimprove

// manager.go 一期编排：检测 → 诊断 → 查两源 → 建议 + 落账本。
// 一期不装任何东西（L1 只建议）；governor 红线硬拒；detector 去重/退避/黑名单/速率闸。

import (
	"context"
	"fmt"
	"os"

	"github.com/Autumn-27/artex/reflector"
	"strings"
	"path/filepath"
	"sync"
	"time"

	"go.uber.org/zap"
)

// ApprovalFunc 2b: 把提案交给 HITL 审批并等待（app.go 注入 AgentHandler.AskSelfImproveApproval）。
// 返回 approved/comment/timedOut/err。
type ApprovalFunc func(ctx context.Context, p *Proposal) (approved bool, comment string, timedOut bool, err error)

type Options struct {
	Logger   *zap.Logger
	Governor *Governor
	Detector *Detector
	Scout    *Scout
	Ledger   *Ledger
	// 2b 闭环（全可 nil：nil 则退化为纯 2a 建议行为）
	Replays   *ReplayStore
	Acquirer  *Acquirer
	Prover    *Prover
	Promoter  *Promoter
	Proposals *ProposalStore
	Approval  ApprovalFunc
	ProposalTTL time.Duration // 审批 TTL，默认 30m
	San       func(string) string // synth 第二道脱敏（logs an）
	// 3a-3: promoted 后多久不复发 = 确认有效（默认 24h）；<=0 用默认
	ConfirmWindow time.Duration
	// 3b: 人给的 MCP 候选目录（yaml）。
	MCPCatalog *MCPCatalogStore
	// 3c: 策略层（agents/*.md 提示词）；nil → 策略层不可用。
	Strategy *StrategyDir
	// 4a: 启发式自动提策略（默认关，app.go 从 env CS2K_SELFIMPROVE_AUTO_STRATEGY 读，缺省 0）。
	AutoStrategy bool
	// 5a: 阈值层。ThresholdStore 提供有效阈值（gear 优先）；ApplyReflector 把有效 Config 热切到 reflectorMgr。
	ThresholdStore *ThresholdStore
	ApplyReflector func(reflector.Config)
	// 6a: consolidate A 写回（适配器 + opt-in 开关；默认关）
	Writeback     *WritebackStore
	AutoWriteback bool
	// 7a: skill 自动合成（模板态、零 LLM；opt-in 默认关）
	AutoSkill  bool
	SkillsRoot string // skills/ 目录（用于同名已存在检查，不覆盖手写 skill）
	// 7b: skill 的 LLM 润色（可选；nil=不润色；由 env CS2K_SELFIMPROVE_SKILL_LLM=1 控制注入）
	SkillLLM SkillLLMFunc
	// 7c: 外部查找源（默认关：nil = 不发外网；由 env CS2K_SELFIMPROVE_EXTERNAL=1 控制注入）
	External []Source
}

type Advice struct {
	GapID     string      `json:"gap_id"`
	TaskID    string      `json:"task_id"`
	Signal    string      `json:"signal"`
	Kind      string      `json:"kind"`
	Want      string      `json:"want"`
	Query     string      `json:"query"`
	Candidates []Candidate `json:"candidates"`
	At        time.Time   `json:"at"`
}

type Manager struct {
	opt Options

	mu      sync.Mutex
	advice  []Advice
	maxKeep int

	// 2b: 已被判「纳入无效」的 gap（不再 synth 同候选）
	ineffective map[string]bool

	// 4a: 已自动提过策略的 gap（每 gap 只提一次）
	autoStrategyDone map[string]bool
	// 7a: 已自动合成过 skill 的 gap（每 gap 只提一次）
	autoSkillDone map[string]bool

	// 7c: 外部源全局速率闸 + 10min 缓存
	extState *externalState
}

func NewManager(opt Options) *Manager {
	if opt.Logger == nil {
		opt.Logger = zap.NewNop()
	}
	// 兜底默认值，防止传入残缺 Options 时 handle 解引用 nil panic。
	if opt.Governor == nil {
		opt.Governor = NewGovernor(L1, S2)
	}
	if opt.Ledger == nil {
		opt.Ledger = NewLedger(1024)
	}
	if opt.Detector == nil {
		opt.Detector = NewDetector(DefaultDetectorConfig())
	}
	if opt.ProposalTTL <= 0 {
		opt.ProposalTTL = 30 * time.Minute
	}
	if opt.ConfirmWindow <= 0 {
		opt.ConfirmWindow = 24 * time.Hour
	}
	return &Manager{opt: opt, maxKeep: 200, ineffective: map[string]bool{}, autoStrategyDone: map[string]bool{}, autoSkillDone: map[string]bool{}}
}

// SetApproval 2b: 晚绑定审批函数（app.go 里 AgentHandler 在 Manager 之后才创建）。
func (m *Manager) SetApproval(fn ApprovalFunc) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.opt.Approval = fn
	m.mu.Unlock()
}

func (m *Manager) approvalFn() ApprovalFunc {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.opt.Approval
}

// Proposals 2b: 提案表的只读访问（http 用）。
func (m *Manager) Proposals() *ProposalStore {
	if m == nil {
		return nil
	}
	return m.opt.Proposals
}

// Prover 2b
func (m *Manager) Prover() *Prover { return m.opt.Prover }

// Acquirer 2b
func (m *Manager) Acquirer() *Acquirer { return m.opt.Acquirer }

// Promoter 2b
func (m *Manager) Promoter() *Promoter { return m.opt.Promoter }

// MCPCatalog 3b
func (m *Manager) MCPCatalog() *MCPCatalogStore { return m.opt.MCPCatalog }

func (m *Manager) Governor() *Governor { return m.opt.Governor }
func (m *Manager) Ledger() *Ledger     { return m.opt.Ledger }
func (m *Manager) Detector() *Detector { return m.opt.Detector }

// OnSignal 入口：detector 闸门放行 → 诊断 → 查两源 → 建议 + 账本。同步执行，调用方可放后台。
func (m *Manager) OnSignal(taskID, signal, reason string) *Advice {
	if m == nil || m.opt.Detector == nil {
		return nil
	}
	gap, suppressed := m.opt.Detector.OnSignal(taskID, signal, reason)
	if gap == nil {
		if suppressed != "" {
			m.opt.Ledger.Gate(CapabilityGap{TaskID: taskID, Signal: signal, Reason: reason}, suppressed)
		}
		// 4a B 触发：detector 尝试上限用尽 → 拉黑（OnSignal 返回 nil, suppressed="blacklist"）。
		if suppressed == "blacklist" {
			m.OnBlacklisted(taskID, signal, reason)
		}
		return nil
	}
	return m.handle(*gap)
}

// OnBlacklisted 4a B 触发入口：detector 把某 gap 拉黑（尝试上限用尽）时，升级到提示词建议。
func (m *Manager) OnBlacklisted(taskID, signal, reason string) {
	if m == nil {
		return
	}
	id := Fingerprint(taskID, signal, reason)
	g := CapabilityGap{ID: id, TaskID: taskID, Signal: signal, Reason: reason}
	m.MaybeAutoStrategy(g)
	m.MaybeAutoSkill(g)
}

// HandleGap 处理一个「已经过 detector 闸门」的 gap（scanner 先自己调 Detector.OnSignal 以便写 replay，再调这里）。
func (m *Manager) HandleGap(gap CapabilityGap) *Advice {
	if m == nil {
		return nil
	}
	return m.handle(gap)
}

func (m *Manager) handle(gap CapabilityGap) *Advice {
	if m.opt.Governor.Level() == L0 {
		m.opt.Ledger.Scan(gap.ID, gap.TaskID, "L0 只观察：记录缺口，不查源")
		m.opt.Detector.MarkResult(gap.ID, false)
		return nil
	}
	// 2b 复发判定：同 gap 已有「已纳入」的提案又复发 → 标纳入无效 + 该 gap 拉黑（下次不再 synth）。
	if m.opt.Proposals != nil {
		if p := m.opt.Proposals.PromotedByGap(gap.ID); p != nil {
			m.opt.Proposals.Update(p.ID, func(pp *Proposal) {
				pp.Status = ProposalIneffective
				pp.Comment = "same gap recurred after promotion: ineffective"
			})
			m.mu.Lock()
			m.ineffective[gap.ID] = true
			m.mu.Unlock()
			m.opt.Ledger.append(Record{Kind: RecIneffective, GapID: gap.ID, TaskID: gap.TaskID,
				Message: "纳入无效（同 gap 复发）: " + p.Name})
			// 4a A 触发：同 gap 的 2b knowledge 提案已 promoted 后又复发 → 升级到提示词建议。
			m.MaybeAutoStrategy(gap)
			// 7a A 触发（与 4a 并列、独立开关/去重）：同 gap 合成 skill 候选。
			m.MaybeAutoSkill(gap)
		}
	}
	// 4a B 触发：detector 已把该 gap 拉黑（尝试上限用尽）。
	if m.opt.Detector != nil && m.opt.Detector.IsBlacklisted(gap.ID) {
		m.MaybeAutoStrategy(gap)
		m.MaybeAutoSkill(gap)
	}
	diag := DiagnoseGap(gap)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var cands []Candidate
	if m.opt.Scout != nil {
		cands = m.opt.Scout.Search(ctx, diag)
	}
	// 2b: "有候选" 按相关性阈值判，不按"返回行数>0"——知识库 40 万条几乎总能返回 0.57~0.60 的底噪结果；
	// 只有明显相关的候选才算"已有覆盖"，否则视为缺口未覆盖 → 走 synth 合成新候选。
	covered := false
	for _, c := range cands {
		if qualifiesAsCoverage(c) {
			covered = true
			break
		}
	}
	// 7c: 只有「本地三源无覆盖」时才查外部（省出口/配额）；结果 append 到 cands，**不计入 covered**（不压 synth）。
	var extCands []Candidate
	if !covered {
		extCands = m.searchExternal(ctx, gap, diag)
		if len(extCands) > 0 {
			cands = append(cands, extCands...)
		}
	}
	if !covered {
		if adv := m.trySynthAndPropose(gap, diag); adv != nil {
			// 7c: synth 成功也把外部候选照常 suggest 进 ledger（只建议、只人看）。
			for _, c := range extCands {
				m.opt.Ledger.Suggest(gap, diag, c)
			}
			return adv
		}
	}
	if len(cands) == 0 {
		m.opt.Ledger.NoCandidate(gap, diag.Query)
		m.opt.Detector.MarkResult(gap.ID, false)
		return nil
	}
	passed := make([]Candidate, 0, len(cands))
	for _, c := range cands {
		if err := m.opt.Governor.Guard(c); err != nil {
			m.opt.Ledger.Blocked(gap, c, err)
			continue
		}
		passed = append(passed, c)
	}
	if len(passed) == 0 {
		m.opt.Detector.MarkResult(gap.ID, false)
		return nil
	}
	// 3b: 有 MCP 候选 → 走 2b 闭环（Stage→Prove→Proposal→HITL），其它候选仍照一期 suggest。
	var mcpAdv *Advice
	for _, c := range passed {
		if c.Kind == CandMCP {
			if adv := m.proposeCandidate(gap, diag, c); adv != nil {
				mcpAdv = adv
			}
		}
	}
	if mcpAdv != nil {
		m.opt.Detector.MarkResult(gap.ID, false)
		return mcpAdv
	}
	// 一期最多展示前 5 条
	if len(passed) > 5 {
		passed = passed[:5]
	}
	for _, c := range passed {
		m.opt.Ledger.Suggest(gap, diag, c)
	}
	adv := Advice{
		GapID: gap.ID, TaskID: gap.TaskID, Signal: gap.Signal, Kind: diag.Kind,
		Want: diag.Want, Query: diag.Query, Candidates: passed, At: time.Now(),
	}
	m.mu.Lock()
	m.advice = append(m.advice, adv)
	if len(m.advice) > m.maxKeep {
		m.advice = m.advice[len(m.advice)-m.maxKeep:]
	}
	m.mu.Unlock()
	m.opt.Detector.MarkResult(gap.ID, false)
	return &adv
}

// OnStrategyBlocked 记录「tool not allowed」——被策略/scope/toolguard 挡，≠ 能力缺口，不进采购。
func (m *Manager) OnStrategyBlocked(taskID, toolName string) {
	if m == nil {
		return
	}
	gap := CapabilityGap{ID: Fingerprint(taskID, "strategy_blocked", toolName), TaskID: taskID,
		Signal: "strategy_blocked", Reason: toolName}
	m.opt.Ledger.StrategyHit(gap, toolName)
}

// Advices 返回最近建议（新→旧），limit<=0 返回全部。
func (m *Manager) Advices(limit int) []Advice {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := len(m.advice)
	if n == 0 {
		return nil
	}
	out := make([]Advice, 0, n)
	for i := n - 1; i >= 0; i-- {
		out = append(out, m.advice[i])
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

func (m *Manager) Status() map[string]interface{} {
	m.mu.Lock()
	advCount := len(m.advice)
	m.mu.Unlock()
	bl := []string{}
	if m.opt.Detector != nil {
		bl = m.opt.Detector.Blacklisted()
	}
	return map[string]interface{}{
		"level":       m.opt.Governor.Level().String(),
		"strength":    m.opt.Governor.Strength().String(),
		"advices":     advCount,
		"blacklisted": len(bl),
		"blacklist":   bl,
		"redlines": map[string]interface{}{
			"word_tokens":   redlineWordTokens,
			"substr_tokens": redlineSubstrTokens,
			"evade_tokens":  evadeSubstrTokens,
		},
	}
}

var errNotFound = fmt.Errorf("not found")


// ─────────────────────────── 2b: synth → stage → prove → propose → (HITL) → promote ───────────────────────────

// 覆盖判定阈值（实测校准）：知识库底噪 ~0.57-0.60（bge-m3），明显相关 ~0.64+；
// skill 源只在关键词命中时返回，trust=命中比例，>0 即算相关。
const (
	knowledgeCoverageTrust = 0.62
	skillCoverageTrust     = 0.25
)

func qualifiesAsCoverage(c Candidate) bool {
	if c.Kind == CandExternal {
		return false // 7c: 外部查找源不计入 coverage（不压 synth）
	}
	if c.Kind == CandSkill {
		return c.Trust >= skillCoverageTrust
	}
	if c.Kind == CandMCP {
		// 3b: 人给的 MCP 候选目录命中（关键词/名匹配，trust>=0.3）即算有候选覆盖 → 走 2b 闭环（Stage→Prove→Proposal）。
		return c.Trust >= 0.3
	}
	return c.Trust >= knowledgeCoverageTrust
}

func (m *Manager) isIneffective(gapID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ineffective[gapID]
}

// trySynthAndPropose Scout 无候选时：读 replay → 合成 knowledge 候选 → Guard → Stage → Prove → Proposal → 等审批。
// 所有适配器未注入（纯 2a 模式）或没有 replay → 返回 nil（走原 NoCandidate 路径）。
func (m *Manager) trySynthAndPropose(gap CapabilityGap, diag Diagnosis) *Advice {
	if m.opt.Replays == nil || m.opt.Acquirer == nil || m.opt.Prover == nil || m.opt.Proposals == nil {
		return nil
	}
	if m.isIneffective(gap.ID) {
		return nil
	}
	rf, err := m.opt.Replays.Load(gap.ID)
	if err != nil || rf == nil || len(rf.Actions) == 0 {
		return nil
	}
	c := SynthKnowledge(gap, diag, rf, m.opt.San)
	if c == nil {
		return nil
	}
	m.opt.Ledger.append(Record{Kind: RecSynth, GapID: gap.ID, TaskID: gap.TaskID,
		Message: "synth 合成 knowledge 候选: " + c.Name, Cand: c})
	return m.proposeCandidate(gap, diag, *c)
}

// proposeCandidate 3b: 公共闭环路径 —— Guard → (知识)GuardContent → Stage → Prove → Proposal → 等审批。
// 用于 synth 的 knowledge 候选与 MCP 候选（MCP 的 GuardContent 扫的是 spec 文本，见 proposeCandidate 内分支）。
func (m *Manager) proposeCandidate(gap CapabilityGap, diag Diagnosis, cand Candidate) *Advice {
	if m.opt.Acquirer == nil || m.opt.Prover == nil || m.opt.Proposals == nil {
		return nil
	}
	c := cand
	// 3b: env/header 值脱敏后进 ledger / proposal 展示（真实值只留在 RawSpec 供激活用）。
	rawSpec := cand.Spec
	if c.Spec != nil && m.opt.San != nil {
		sc := c.Spec.Sanitized(m.opt.San)
		c.Spec = &sc
	}
	checks := []string{c.Content}
	if c.Kind == CandMCP {
		checks = nil
		if c.Spec != nil {
			checks = append(checks, mcpSpecScanText(*c.Spec))
		}
	}
	mcq := m.opt.Governor
	if err := mcq.Guard(c); err != nil {
		m.opt.Ledger.Blocked(gap, c, err)
		return nil
	}
	// 3a-2/3b: 闭环生成/外部拉入的正文（或 MCP spec 文本）写库/落 config 前一律过完整红线扫描，fail-closed。
	for _, ct := range checks {
		if err := mcq.GuardContent(ct); err != nil {
			m.opt.Ledger.Blocked(gap, c, err)
			return nil
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	staged, err := m.opt.Acquirer.Stage(ctx, gap.ID, c)
	if err != nil {
		m.opt.Ledger.Errorf(gap, "acquirer 暂存失败: "+err.Error())
		return nil
	}
	m.opt.Ledger.append(Record{Kind: RecStaged, GapID: gap.ID, TaskID: gap.TaskID,
		Message: "已暂存: " + staged.Dir, Cand: &c})
	proof := m.opt.Prover.Prove(ctx, staged)
	if proof.InfraError {
		m.opt.Ledger.Errorf(gap, "prover 基建错（结论不定，不纳入）: "+proof.ErrMsg)
		_ = m.opt.Acquirer.Discard(ctx, staged)
		return nil
	}
	if !proof.OK() {
		m.opt.Ledger.append(Record{Kind: RecProved, GapID: gap.ID, TaskID: gap.TaskID,
			Message: "验证未过: " + proofSummary(proof), Cand: &c})
		_ = m.opt.Acquirer.Discard(ctx, staged)
		return nil
	}
	m.opt.Ledger.append(Record{Kind: RecProved, GapID: gap.ID, TaskID: gap.TaskID,
		Message: "验证通过: " + proofSummary(proof), Cand: &c})

	prop := m.opt.Proposals.Add(&Proposal{
		GapID: gap.ID, TaskID: gap.TaskID, Signal: gap.Signal, Kind: c.Kind, Name: c.Name,
		Candidate: c, Proof: proof, Status: ProposalPending,
		StagedID: staged.ID, StagedDir: staged.Dir,
		MCPRawSpec: rawSpec,
		ExpiresAt:  time.Now().Add(m.opt.ProposalTTL),
	})
	m.opt.Ledger.append(Record{Kind: RecProposal, GapID: gap.ID, TaskID: gap.TaskID,
		Message: "待审批提案: " + prop.ID + " (" + c.Kind + " " + c.Name + ") 过期 " + prop.ExpiresAt.Format("15:04:05"), Cand: &c})

	if m.approvalFn() != nil {
		go m.awaitApproval(prop.ID)
	}
	adv := Advice{GapID: gap.ID, TaskID: gap.TaskID, Signal: gap.Signal, Kind: diag.Kind,
		Want: diag.Want, Query: diag.Query, Candidates: []Candidate{c}, At: time.Now()}
	m.mu.Lock()
	m.advice = append(m.advice, adv)
	if len(m.advice) > m.maxKeep {
		m.advice = m.advice[len(m.advice)-m.maxKeep:]
	}
	m.mu.Unlock()
	m.opt.Detector.MarkResult(gap.ID, false)
	return &adv
}

// awaitApproval 等 HITL 审批结果：approve → Promote；reject → Discard；超时 → expired + Discard。
func (m *Manager) awaitApproval(propID string) {
	prop := m.opt.Proposals.Get(propID)
	if prop == nil || m.approvalFn() == nil {
		return
	}
	// 跟提案对象比：用 context 超时兜底（Approval 内部自己带 TTL）
	ctx, cancel := context.WithTimeout(context.Background(), m.opt.ProposalTTL+2*time.Minute)
	defer cancel()
	approved, comment, timedOut, err := m.approvalFn()(ctx, prop)
	gap := CapabilityGap{ID: prop.GapID, TaskID: prop.TaskID, Signal: prop.Signal, Reason: prop.Name}
	if err != nil {
		m.opt.Ledger.Errorf(gap, "审批等待异常: "+err.Error())
		m.expireProposal(propID, "approval error: "+err.Error())
		return
	}
	// 审批结果回来之前可能已被 restart-recover 标 expired；只有仍 pending 才处理
	cur := m.opt.Proposals.Get(propID)
	if cur == nil || cur.Status != ProposalPending {
		if cur != nil && cur.StagedDir != "" && m.opt.Acquirer != nil {
			_ = m.opt.Acquirer.Discard(ctx, &Staged{Dir: cur.StagedDir})
		}
		return
	}
	if timedOut {
		m.expireProposal(propID, "TTL 超时自动过期")
		return
	}
	if !approved {
		m.opt.Proposals.Update(propID, func(p *Proposal) {
			p.Status = ProposalRejected
			p.Comment = comment
			p.DecidedBy = "human"
		})
		if cur.StagedDir != "" && m.opt.Acquirer != nil {
			_ = m.opt.Acquirer.Discard(ctx, &Staged{Dir: cur.StagedDir})
		}
		m.opt.Ledger.append(Record{Kind: RecRejected, GapID: prop.GapID, TaskID: prop.TaskID,
			Message: "人工拒绝: " + comment})
		return
	}
	// approved → promote（永不自动纳入：只有这里、且必须 approved）
	// 5a: 阈值提案走 promoteThreshold（不需要 Promoter）；其它 type 需要 Promoter。
	needPromoter := !(cur.Kind == CandStrategy && cur.StrategyKind == "threshold") && !cur.Writeback
	if needPromoter && m.opt.Promoter == nil {
		m.opt.Ledger.Errorf(gap, "promoter 未注入，批准无法激活")
		return
	}
	var spec *RollbackSpec
	if cur.Writeback {
		spec, err = m.promoteWriteback(ctx, cur)
	} else if cur.Kind == CandStrategy && cur.StrategyKind == "threshold" {
		spec, err = m.promoteThreshold(cur)
	} else if cur.Kind == CandStrategy {
		spec, err = m.promoteStrategy(ctx, cur)
	} else {
		spec, err = m.opt.Promoter.Promote(ctx, cur, cur.StagedDir)
	}
	if err != nil {
		m.opt.Ledger.Errorf(gap, "批准后激活失败: "+err.Error())
		m.opt.Proposals.Update(propID, func(p *Proposal) { p.Comment = "activate failed: " + err.Error() })
		return
	}
	now := time.Now()
	m.opt.Proposals.Update(propID, func(p *Proposal) {
		p.Status = ProposalPromoted
		p.DecidedBy = "human"
		p.Comment = comment
		p.Rollback = spec
		p.PromotedAt = &now
	})
	if cur.Kind == CandStrategy {
		what := cur.StrategyKey
		if cur.StrategyKind == "threshold" {
			what = fmt.Sprintf("threshold:%v", cur.StrategyThresholds)
		}
		m.opt.Ledger.append(Record{Kind: RecStrategyApplied, GapID: prop.GapID, TaskID: prop.TaskID,
			Message: "策略已激活（人点头）: " + what + " → " + spec.Kind + ":" + spec.Ref})
	}
	m.opt.Ledger.append(Record{Kind: RecPromoted, GapID: prop.GapID, TaskID: prop.TaskID,
		Message: "已纳入（人点头）: " + cur.Name + " → " + spec.Kind + ":" + spec.Ref})
	// 清理暂存目录（已激活）
	if cur.StagedDir != "" && m.opt.Acquirer != nil {
		_ = m.opt.Acquirer.Discard(ctx, &Staged{Dir: cur.StagedDir})
	}
}

// ConfirmDue 3a-3: 扫 promoted 提案，过确认窗（ConfirmWindow）且未被标 ineffective 的 → confirmed + ledger，
// 并删掉该 gap 的 replay 素材（经验已验证有效、无需再追踪）。不写库（consolidate 方案 B）。
// 返回本次确认的条数。由 scanner 每轮末尾（或 Tick）调用。
func (m *Manager) ConfirmDue(now time.Time) int {
	if m == nil || m.opt.Proposals == nil {
		return 0
	}
	n := 0
	for _, p := range m.opt.Proposals.List(ProposalPromoted) {
		at := p.CreatedAt
		if p.PromotedAt != nil {
			at = *p.PromotedAt
		}
		if now.Sub(at) < m.opt.ConfirmWindow {
			continue
		}
		pp := p
		m.opt.Proposals.Update(pp.ID, func(x *Proposal) {
			x.Status = ProposalConfirmed
			t := now
			x.ConfirmedAt = &t
		})
		m.opt.Ledger.append(Record{Kind: RecConfirmed, GapID: pp.GapID, TaskID: pp.TaskID,
			Message: "确认有效（过确认窗未复发）: " + pp.Name})
		if m.opt.Replays != nil && pp.GapID != "" {
			m.opt.Replays.Remove(pp.GapID)
		}
		// 6a: opt-in 自动生成写回提案（仍需 HITL 点头；默认关）
		if m.opt.AutoWriteback {
			m.maybeWritebackAfterConfirm(&pp, now)
		}
		n++
	}
	return n
}

// ─────────────────────────── 3c: 策略层（提示词） ───────────────────────────

// StrategyResult 3c: POST /strategy/diff 的结果（S0/S1/S2 分派）。
type StrategyResult struct {
	Status       string            `json:"status"` // skipped(S0) | suggested(S1) | proposal(S2) | rejected
	GapID        string            `json:"gap_id,omitempty"`
	ProposalID   string            `json:"proposal_id,omitempty"`
	Key          string            `json:"key,omitempty"`
	BeforeHash   string            `json:"before_hash,omitempty"`
	AfterHash    string            `json:"after_hash,omitempty"`
	BeforeLen    int               `json:"before_len,omitempty"`
	AfterLen     int               `json:"after_len,omitempty"`
	DiffStat     *StrategyDiffStat `json:"diff_stat,omitempty"`
	Reason       string            `json:"reason,omitempty"`
}

// ProposeStrategy 3c: 人给的提示词策略改动（full-after）→ 校验 → 两段式扫描 → 按 S0/S1/S2 分派。
// 只有人能发起（无内部自动合成路径）。
func (m *Manager) ProposeStrategy(ctx context.Context, key, after, expectedBeforeHash, note string) (*StrategyResult, error) {
	return m.proposeStrategyWithSource(ctx, key, after, expectedBeforeHash, note, autoStrategySourceHuman)
}

// proposeStrategyWithSource 3c/4a: source = human(人 POST) | auto(启发式自动提)。
func (m *Manager) proposeStrategyWithSource(ctx context.Context, key, after, expectedBeforeHash, note, source string) (*StrategyResult, error) {
	if m == nil || m.opt.Strategy == nil {
		return nil, fmt.Errorf("策略层未配置")
	}
	if strings.TrimSpace(after) == "" {
		return nil, fmt.Errorf("after 不能为空")
	}
	if len(after) > strategyMaxFileBytes {
		return nil, fmt.Errorf("after 超过 1MB 上限")
	}
	before, err := m.opt.Strategy.ReadAgentFile(key)
	if err != nil {
		return nil, err
	}
	bHash := HashSHA256(before)
	aHash := HashSHA256(after)
	if expectedBeforeHash != "" && expectedBeforeHash != bHash {
		return nil, fmt.Errorf("expected_before_hash 不匹配（当前文件已被改），请重新拉取后再提")
	}
	ds := DiffStat(before, after)
	gapID := "strategy-" + HashSHA256(key + "|" + bHash + "|" + aHash)[:12]
	gap := CapabilityGap{ID: gapID, TaskID: "strategy:" + key, Signal: "strategy_diff", Reason: note}
	// 命门：两段式扫描（evade 全文 + 红线 count-delta），fail-closed；S0/S1/S2 都先扫。
	if err := GuardStrategyContent(before, after); err != nil {
		m.opt.Ledger.append(Record{Kind: RecStrategyBlocked, GapID: gapID, TaskID: gap.TaskID, Message: err.Error()})
		return &StrategyResult{Status: "rejected", Key: key, BeforeHash: bHash, AfterHash: aHash,
			BeforeLen: len(before), AfterLen: len(after), DiffStat: &ds, Reason: err.Error()}, nil
	}
	res := &StrategyResult{Key: key, GapID: gapID, BeforeHash: bHash, AfterHash: aHash,
		BeforeLen: len(before), AfterLen: len(after), DiffStat: &ds}
	st := m.opt.Governor.Strength()
	if st == S0 {
		res.Status = "skipped"
		res.Reason = "S0 关：不处理"
		return res, nil
	}
	if st == S1 {
		// S1 只建议：写 staging after.txt（供查看）+ ledger，不建提案、不 HITL。
		if m.opt.Acquirer != nil {
			if _, err := m.opt.Acquirer.Stage(ctx, gapID, Candidate{Kind: CandStrategy, Name: "prompt:" + key,
				StrategyKey: key, Content: after, StrategyBefore: before, StrategyBeforeHash: bHash,
				StrategyDiff: &ds, Source: "strategy:" + key}); err != nil {
				m.opt.Ledger.Errorf(gap, "strategy S1 暂存失败: "+err.Error())
			}
		}
		m.opt.Ledger.append(Record{Kind: RecStrategySuggested, GapID: gapID, TaskID: gap.TaskID,
			Message: fmt.Sprintf("策略建议（S1 只建议）: %s before=%d after=%d +%d/-%d", key, len(before), len(after), ds.AddedLines, ds.RemovedLines)})
		res.Status = "suggested"
		return res, nil
	}
	// S2（默认）：走 2b 闭环 proposeCandidate → Stage → Prove → Proposal → HITL。
	cand := Candidate{
		Kind: CandStrategy, Name: "prompt:" + key, Source: "strategy:" + key,
		Detail: fmt.Sprintf("diff: +%d/-%d, chars %+d", ds.AddedLines, ds.RemovedLines, ds.CharDelta),
		Content: after, StrategyKey: key, StrategyBefore: before, StrategyBeforeHash: bHash, StrategyDiff: &ds,
	}
	// 先跑 Guard（Name/Source/Detail 只含 diff 统计，不含正文）+ 两段式扫描（在 proposeCandidate 里会对 Content 跑 GuardContent，
	// 但策略正文必须走 GuardStrategyContent 而不是通用 GuardContent——所以这里先扫，proposeCandidate 里对 CandStrategy 跳过通用 GuardContent）。
	adv := m.proposeStrategyCandidate(gap, Diagnosis{GapID: gapID, Kind: "strategy", Want: note, Query: key}, cand, source)
	if adv == nil {
		res.Status = "rejected"
		res.Reason = "propose 未产出提案（见 ledger）"
		return res, nil
	}
	props := m.opt.Proposals.List(ProposalPending)
	for i := range props {
		if props[i].GapID == gapID {
			res.ProposalID = props[i].ID
			break
		}
	}
	res.Status = "proposal"
	return res, nil
}

// proposeStrategyCandidate 3c: 策略候选专用 propose（Guard + 两段式扫描 + Proposal 字段填好）。
func (m *Manager) proposeStrategyCandidate(gap CapabilityGap, diag Diagnosis, cand Candidate, source string) *Advice {
	if m.opt.Acquirer == nil || m.opt.Prover == nil || m.opt.Proposals == nil {
		return nil
	}
	if err := m.opt.Governor.Guard(cand); err != nil {
		m.opt.Ledger.append(Record{Kind: RecStrategyBlocked, GapID: gap.ID, TaskID: gap.TaskID, Message: "Guard: " + err.Error()})
		return nil
	}
	if err := GuardStrategyContent(cand.StrategyBefore, cand.Content); err != nil {
		m.opt.Ledger.append(Record{Kind: RecStrategyBlocked, GapID: gap.ID, TaskID: gap.TaskID, Message: "GuardStrategyContent: " + err.Error()})
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Minute)
	defer cancel()
	staged, err := m.opt.Acquirer.Stage(ctx, gap.ID, cand)
	if err != nil {
		m.opt.Ledger.Errorf(gap, "strategy 暂存失败: "+err.Error())
		return nil
	}
	proof := m.opt.Prover.Prove(ctx, staged)
	if proof.InfraError {
		m.opt.Ledger.Errorf(gap, "strategy prover 基建错: "+proof.ErrMsg)
		_ = m.opt.Acquirer.Discard(ctx, staged)
		return nil
	}
	if !proof.OK() {
		m.opt.Ledger.append(Record{Kind: RecProved, GapID: gap.ID, TaskID: gap.TaskID, Message: "策略静态校验未过: " + proofSummary(proof)})
		_ = m.opt.Acquirer.Discard(ctx, staged)
		return nil
	}
	m.opt.Ledger.append(Record{Kind: RecProved, GapID: gap.ID, TaskID: gap.TaskID, Message: "策略静态校验通过（两段式扫描 + 白名单）"})
	// 注意：proposal.Candidate 里不放 StrategyBefore 原文（json:"-" 且不进 proposals.json 的正文），只保留 hash/len/path。
	pc := cand
	pc.Content = ""
	pc.Detail = cand.Detail
	prop := m.opt.Proposals.Add(&Proposal{
		GapID: gap.ID, TaskID: gap.TaskID, Signal: gap.Signal, Kind: CandStrategy, Name: cand.Name,
		Candidate: pc, Proof: proof, Status: ProposalPending,
		StagedID: staged.ID, StagedDir: staged.Dir,
		StrategySource: source,
		StrategyKey: cand.StrategyKey, BeforeHash: cand.StrategyBeforeHash, AfterHash: HashSHA256(cand.Content),
		BeforeLen: len(cand.StrategyBefore), AfterLen: len(cand.Content),
		BeforePath: filepath.Join(m.opt.Strategy.BackupRoot, "__pending__.bak"), // promote 时回填真实备份路径
		AfterPath:  filepath.Join(staged.Dir, "after.txt"),
		DiffStat:   cand.StrategyDiff,
		ExpiresAt:  time.Now().Add(m.opt.ProposalTTL),
	})
	m.opt.Ledger.append(Record{Kind: RecProposal, GapID: gap.ID, TaskID: gap.TaskID,
		Message: "待审批策略提案: " + prop.ID + " (strategy " + cand.Name + ") 过期 " + prop.ExpiresAt.Format("15:04:05")})
	if m.approvalFn() != nil {
		go m.awaitApproval(prop.ID)
	}
	adv := Advice{GapID: gap.ID, TaskID: gap.TaskID, Signal: gap.Signal, Kind: diag.Kind,
		Want: diag.Want, Query: diag.Query, Candidates: []Candidate{pc}, At: time.Now()}
	m.mu.Lock()
	m.advice = append(m.advice, adv)
	if len(m.advice) > m.maxKeep {
		m.advice = m.advice[len(m.advice)-m.maxKeep:]
	}
	m.mu.Unlock()
	return &adv
}

// StrategyPreview 3c: 读 before（backup）与 after（staging）原文，供 HITL 卡/查看器渲染全文对照。
// after 从 AfterPath 读；before 从 BeforePath 读（pending 时 BeforePath 还是占位 → 若读不到则报错）。
func (m *Manager) StrategyPreview(propID string) (before, after string, err error) {
	if m.opt.Proposals == nil {
		return "", "", fmt.Errorf("proposals 未注入")
	}
	p := m.opt.Proposals.Get(propID)
	if p == nil {
		return "", "", fmt.Errorf("提案不存在: %s", propID)
	}
	if p.Kind != CandStrategy {
		return "", "", fmt.Errorf("不是策略提案: %s", propID)
	}
	var bBytes, aBytes []byte
	if p.BeforePath != "" {
		if b, e := os.ReadFile(p.BeforePath); e == nil {
			bBytes = b
		}
	}
	if bBytes == nil && m.opt.Strategy != nil && p.StrategyKey != "" {
		// pending 时 backup 还没写：读当前文件（= before，若未被人改）
		if b, e := m.opt.Strategy.ReadAgentFile(p.StrategyKey); e == nil {
			bBytes = []byte(b)
		}
	}
	if p.AfterPath != "" {
		if a, e := os.ReadFile(p.AfterPath); e == nil {
			aBytes = a
		}
	}
	if bBytes == nil || aBytes == nil {
		return string(bBytes), string(aBytes), fmt.Errorf("before/after 原文不全（before=%v after=%v）", bBytes != nil, aBytes != nil)
	}
	return string(bBytes), string(aBytes), nil
}

func (m *Manager) expireProposal(propID, why string) {
	cur := m.opt.Proposals.Get(propID)
	if cur == nil || cur.Status != ProposalPending {
		return
	}
	m.opt.Proposals.Update(propID, func(p *Proposal) {
		p.Status = ProposalExpired
		p.Comment = why
	})
	if cur.StagedDir != "" && m.opt.Acquirer != nil {
		_ = m.opt.Acquirer.Discard(context.Background(), &Staged{Dir: cur.StagedDir})
	}
	m.opt.Ledger.append(Record{Kind: RecExpired, GapID: cur.GapID, TaskID: cur.TaskID,
		Message: "提案过期自动丢弃: " + cur.Name + " (" + why + ")"})
}

// promoteStrategy 3c: 备份 before（先于写）→ 重校 before-hash + 原子写 after → 返回 RollbackSpec{Aux:备份路径}。
// before 原文来自 StrategyPreview（pending 时 backup 还没写，需读 staging 备份前的当前文件；这里用 BeforeHash 校验的当前文件 + after 从 staging 读）。
func (m *Manager) promoteStrategy(ctx context.Context, prop *Proposal) (*RollbackSpec, error) {
	if m.opt.Strategy == nil {
		return nil, fmt.Errorf("strategy 目录未配置")
	}
	// 1) 取 before 原文（才算备份）：读当前文件并要求 hash == BeforeHash（防 propose→approve 之间文件被改）
	cur, err := m.opt.Strategy.ReadAgentFile(prop.StrategyKey)
	if err != nil {
		return nil, err
	}
	if HashSHA256(cur) != prop.BeforeHash {
		return nil, fmt.Errorf("before-hash 已变（propose→approve 之间文件被改过），拒绝陈旧覆盖")
	}
	// 2) 取 after 原文（staging/after.txt；proposal 不存正文）
	after := ""
	if prop.AfterPath != "" {
		if b, e := os.ReadFile(prop.AfterPath); e == nil {
			after = string(b)
		}
	}
	if strings.TrimSpace(after) == "" && prop.Candidate.Content != "" {
		after = prop.Candidate.Content
	}
	if strings.TrimSpace(after) == "" {
		return nil, fmt.Errorf("after 原文缺失（staging 已清？）")
	}
	if HashSHA256(after) != prop.AfterHash {
		return nil, fmt.Errorf("after-hash 与记录不符（staging 文件被改？）")
	}
	// 3) 备份先于写（before → <id>.bak）；after 另存 <id>.after 供 activate 后 HITL 卡/查看器仍能读全文
	bak, err := m.opt.Strategy.WriteBackup(prop.ID, cur)
	if err != nil {
		return nil, fmt.Errorf("备份 before 失败: %w", err)
	}
	afterPath := ""
	if sd, derr := m.opt.Strategy.BackupPath(prop.ID); derr == nil {
		afterPath = strings.TrimSuffix(sd, ".bak") + ".after"
		if werr := os.WriteFile(afterPath, []byte(after), 0o600); werr != nil {
			return nil, fmt.Errorf("存 after 快照失败: %w", werr)
		}
	}
	// 4) 原子写 after（内部再校 before-hash）
	if err := m.opt.Strategy.ApplyAgentFile(prop.StrategyKey, after, prop.BeforeHash); err != nil {
		return nil, err
	}
	// 5) 回填 BeforePath/AfterPath 到提案（备份路径现在存在）
	m.opt.Proposals.Update(prop.ID, func(p *Proposal) {
		p.BeforePath = bak
		if afterPath != "" {
			p.AfterPath = afterPath
		}
	})
	return &RollbackSpec{Kind: CandStrategy, Ref: prop.StrategyKey, Aux: bak}, nil
}

// rollbackStrategy 3c: 重校当前文件 == AfterHash → 写回备份（不静默：失败由 RollbackProposal 记 rollback_failed）。
func (m *Manager) rollbackStrategy(spec *RollbackSpec, prop *Proposal) error {
	if m.opt.Strategy == nil {
		return fmt.Errorf("strategy 目录未配置")
	}
	expectedAfter := ""
	if prop != nil {
		expectedAfter = prop.AfterHash
	}
	return m.opt.Strategy.RollbackAgentFile(spec.Ref, expectedAfter, spec.Aux)
}

// RollbackProposal 人工回滚一个已纳入的提案（http 接口调）。失败不静默：返回 err + 记 rollback_failed。
func (m *Manager) RollbackProposal(ctx context.Context, propID string) error {
	if m.opt.Proposals == nil {
		return fmt.Errorf("proposals 未注入")
	}
	cur := m.opt.Proposals.Get(propID)
	if cur == nil {
		return fmt.Errorf("提案不存在: %s", propID)
	}
	if cur.Status != ProposalPromoted {
		return fmt.Errorf("只有 promoted 状态可回滚（当前 %s）", cur.Status)
	}
	var err error
	if cur.Writeback {
		err = m.rollbackWriteback(ctx, cur.Rollback)
	} else if cur.Kind == CandStrategy && cur.StrategyKind == "threshold" {
		err = m.rollbackThreshold(cur.Rollback)
	} else if cur.Kind == CandStrategy {
		err = m.rollbackStrategy(cur.Rollback, cur)
	} else if m.opt.Promoter == nil {
		err = fmt.Errorf("promoter 未注入")
	} else {
		err = m.opt.Promoter.Rollback(ctx, cur.Rollback)
	}
	gap := CapabilityGap{ID: cur.GapID, TaskID: cur.TaskID, Signal: cur.Signal}
	if err != nil {
		m.opt.Ledger.append(Record{Kind: RecRollbackFailed, GapID: cur.GapID, TaskID: cur.TaskID,
			Message: "回滚失败（需人工介入）: " + err.Error()})
		m.opt.Proposals.Update(propID, func(p *Proposal) { p.Comment = "rollback failed: " + err.Error() })
		m.opt.Logger.Warn("selfimprove 回滚失败", zap.String("proposal", propID), zap.Error(err))
		return err
	}
	m.opt.Proposals.Update(propID, func(p *Proposal) { p.Status = ProposalRolledBack })
	if cur.Kind == CandStrategy {
		m.opt.Ledger.append(Record{Kind: RecStrategyRolledBack, GapID: cur.GapID, TaskID: cur.TaskID,
			Message: "策略已回滚（还原备份）: " + cur.StrategyKey})
	}
	m.opt.Ledger.append(Record{Kind: RecRolledBack, GapID: cur.GapID, TaskID: cur.TaskID,
		Message: "已回滚: " + cur.Name})
	_ = gap
	return nil
}

// RecoverOnStartup 启动时处理重启遗留：
//   - 所有仍 pending 的提案 → expired（审批 goroutine 已不在，避免"孤儿中断被误批但无人 Promote"）
//   - 清掉 staging 目录里无主/遗留的目录
func (m *Manager) RecoverOnStartup() {
	if m.opt.Proposals != nil {
		for _, p := range m.opt.Proposals.List(ProposalPending) {
			pp := p
			m.opt.Proposals.Update(pp.ID, func(x *Proposal) {
				x.Status = ProposalExpired
				x.Comment = "process restarted: pending expired"
			})
			if pp.StagedDir != "" && m.opt.Acquirer != nil {
				_ = m.opt.Acquirer.Discard(context.Background(), &Staged{Dir: pp.StagedDir})
			}
		}
	}
	// 清孤儿 staging 目录（不在任何 pending 提案里的）
	if root := m.opt.Acquirer.Root(); root != "" {
		if ents, err := os.ReadDir(root); err == nil {
			keep := map[string]bool{}
			if m.opt.Proposals != nil {
				for _, p := range m.opt.Proposals.List(ProposalPending) {
					keep[filepath.Base(p.StagedDir)] = true
				}
			}
			for _, e := range ents {
				if e.IsDir() && !keep[e.Name()] {
					_ = os.RemoveAll(filepath.Join(root, e.Name()))
				}
			}
		}
	}
}

func proofSummary(r ProofResult) string {
	if r.SafetyOK {
		if r.Passed {
			return "功能通过 + 安全体检通过"
		}
		return "功能验证未过"
	}
	return "安全体检未过: " + r.Safety
}
