package selfimprove

// proposal.go 2b: 待审批提案 + 状态机 + 持久化快照（data/selfimprove/proposals.json）。
// 状态: pending → promoted（批准并激活） / rejected（人工拒绝） / expired（TTL 到期自动丢弃）
//       promoted → rolled_back（人工回滚） / ineffective（同 gap 复发 → 纳入无效）
// 一次激活必过 HITL（approve 才 Promote）；永不自动纳入。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

type ProposalStatus string

const (
	ProposalPending     ProposalStatus = "pending"
	ProposalPromoted    ProposalStatus = "promoted"
	ProposalConfirmed   ProposalStatus = "confirmed" // 3a-3: promoted 后过确认窗未复发 = 确认有效（不写库，只记账）
	ProposalRejected    ProposalStatus = "rejected"
	ProposalExpired     ProposalStatus = "expired"
	ProposalRolledBack  ProposalStatus = "rolled_back"
	ProposalIneffective ProposalStatus = "ineffective"
)

// RollbackSpec 可序列化的逆操作描述（进程重启后仍可回滚）。
type RollbackSpec struct {
	Kind string `json:"kind"` // knowledge | skill | mcp | strategy
	Ref  string `json:"ref"`  // knowledge: itemID；skill: dirName（skills/<REF>）；mcp: server name；strategy: key
	Aux  string `json:"aux,omitempty"` // 3c strategy: 备份文件路径（before 原文）
}

// StrategyDiffStat 3c: 策略 diff 展示统计（不含原文）。
type StrategyDiffStat struct {
	AddedLines   int `json:"added_lines"`
	RemovedLines int `json:"removed_lines"`
	CharDelta    int `json:"char_delta"`
}

// Proposal 一条待审批/已处理的提案。
type Proposal struct {
	ID          string         `json:"id"`
	GapID       string         `json:"gap_id"`
	TaskID      string         `json:"task_id"`
	Signal      string         `json:"signal"`
	Kind        string         `json:"kind"`
	Name        string         `json:"name"`
	Candidate   Candidate      `json:"candidate"`
	Proof       ProofResult    `json:"proof"`
	Status      ProposalStatus `json:"status"`
	StagedID    string         `json:"staged_id,omitempty"`
	StagedDir   string         `json:"staged_dir,omitempty"`
	InterruptID string         `json:"interrupt_id,omitempty"`
	CreatedAt   time.Time      `json:"created_at"`
	ExpiresAt   time.Time      `json:"expires_at"`
	DecidedBy   string         `json:"decided_by,omitempty"`
	Comment     string         `json:"comment,omitempty"`
	Rollback    *RollbackSpec  `json:"rollback,omitempty"`
	// 3b: MCP 候选的原始 spec（含真实 env 值），只用于同进程内激活；展示/持久化用 Candidate.Spec（已脱敏）。
	MCPRawSpec  *MCPSpec       `json:"-"`
	PromotedAt  *time.Time     `json:"promoted_at,omitempty"`
	ConfirmedAt *time.Time     `json:"confirmed_at,omitempty"`
	// 3c 策略提案：只存 key/hash/长度/diff 统计 + 原文文件路径（原文在 staging / backup，不进 proposals.json）。
	StrategySource string          `json:"strategy_source,omitempty"` // 3c human | 4a auto（机器自动提议）
	StrategyKind   string          `json:"strategy_kind,omitempty"`   // 3c prompt | 5a threshold
	// 5a: 阈值覆盖（生效值，sanitize 后）；以及审批前的旧生效值（给 HITL 显示 旧→新）。
	StrategyThresholds map[string]int `json:"strategy_thresholds,omitempty"`
	ThresholdBefore    map[string]int `json:"threshold_before,omitempty"`
	ThresholdAfter     map[string]int `json:"threshold_after,omitempty"` // 5a: sanitize 后生效值（HITL 显示用）
	// 7b: skill 经 LLM 润色（HITL 卡标注）
	SkillLLMPolished bool `json:"skill_llm_polished,omitempty"`
	// 6a: consolidate A 写回（对闭环自造的 synth knowledge 条目 append 一行「已验证有效」）
	Writeback        bool   `json:"writeback,omitempty"`
	SourceProposalID string `json:"source_proposal_id,omitempty"`
	TargetItemID     string `json:"target_item_id,omitempty"`
	WritebackBefore  string `json:"-"`
	WritebackAfter   string `json:"-"`
	StrategyKey  string            `json:"strategy_key,omitempty"`
	BeforeHash   string            `json:"before_hash,omitempty"`
	AfterHash    string            `json:"after_hash,omitempty"`
	BeforeLen    int               `json:"before_len,omitempty"`
	AfterLen     int               `json:"after_len,omitempty"`
	BeforePath   string            `json:"before_path,omitempty"`
	AfterPath    string            `json:"after_path,omitempty"`
	DiffStat     *StrategyDiffStat `json:"diff_stat,omitempty"`
}

// ProposalStore 内存提案表 + JSON 快照持久化（每次变更落盘，重启后仍可见/可回滚）。
type ProposalStore struct {
	mu   sync.Mutex
	path string
	byID map[string]*Proposal
	seq  int
}

func NewProposalStore(path string) *ProposalStore {
	s := &ProposalStore{path: path, byID: make(map[string]*Proposal)}
	if path != "" {
		if b, err := os.ReadFile(path); err == nil && len(b) > 0 {
			var list []*Proposal
			if json.Unmarshal(b, &list) == nil {
				for _, p := range list {
					if p != nil && p.ID != "" {
						s.byID[p.ID] = p
					}
				}
				s.seq = len(s.byID)
			}
		}
	}
	return s
}

func (s *ProposalStore) saveLocked() {
	if s == nil || s.path == "" {
		return
	}
	list := make([]*Proposal, 0, len(s.byID))
	for _, p := range s.byID {
		list = append(list, p)
	}
	b, err := json.MarshalIndent(list, "", "  ")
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

// Add 新增提案（分配 ID）。
func (s *ProposalStore) Add(p *Proposal) *Proposal {
	if s == nil || p == nil {
		return p
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	p.ID = "prop-" + itoa(s.seq) + "-" + p.GapID
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now()
	}
	s.byID[p.ID] = p
	s.saveLocked()
	return p
}

func (s *ProposalStore) Get(id string) *Proposal {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.byID[id]; p != nil {
		cp := *p
		return &cp
	}
	return nil
}

// Update 对指定提案执行变更并落盘。
func (s *ProposalStore) Update(id string, fn func(p *Proposal)) *Proposal {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.byID[id]
	if p == nil {
		return nil
	}
	fn(p)
	s.saveLocked()
	cp := *p
	return &cp
}

// List 按状态过滤（空 = 全部），新的在前。
func (s *ProposalStore) List(status ProposalStatus) []Proposal {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Proposal, 0, len(s.byID))
	for _, p := range s.byID {
		if status != "" && p.Status != status {
			continue
		}
		out = append(out, *p)
	}
	// 新的在前（按 CreatedAt 降序；map 遍历无序，不能靠反转）。同时间按 ID 稳定排序。
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID > out[j].ID
	})
	return out
}

// PendingExpired 返回已超过 TTL 仍在 pending 的提案。
func (s *ProposalStore) PendingExpired(now time.Time) []Proposal {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Proposal
	for _, p := range s.byID {
		if p.Status == ProposalPending && !p.ExpiresAt.IsZero() && now.After(p.ExpiresAt) {
			out = append(out, *p)
		}
	}
	return out
}

// PromotedByGap 返回该 gap 是否已有"已纳入"的提案（复发判定用）。
func (s *ProposalStore) PromotedByGap(gapID string) *Proposal {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.byID {
		// promoted 或 confirmed（已确认有效的纳入）都算"已纳入"——同 gap 再复发一样判无效。
		if p.GapID == gapID && (p.Status == ProposalPromoted || p.Status == ProposalConfirmed) {
			cp := *p
			return &cp
		}
	}
	return nil
}
