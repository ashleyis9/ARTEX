// Package selfimprove 是递归自我改进闭环的一期编排层：
// 检测(卡住/无进展/连错) → 诊断(启发式) → 查找(知识库 + 本地 skills) → 出建议 + 落账本。
// 一期只建议、不自动装任何东西；不改主循环；安全红线由 governor 硬编码。
package selfimprove

import (
	"crypto/sha1"
	"encoding/hex"
	"regexp"
	"strings"
	"time"
)

// Level 能力层自我改进的自治等级(L0~L3)。只能由人工经 HTTP 手动设置。
type Level int32

const (
	L0 Level = iota // 只观察：检测+诊断，不查源
	L1              // 建议：检测→诊断→查两源→建议+落账本（一期默认）
	L2              // 二期预留（沙箱验证后请批）
	L3              // 二期预留（低风险自动纳入）
)

func (l Level) String() string {
	switch l {
	case L0:
		return "L0"
	case L1:
		return "L1"
	case L2:
		return "L2"
	case L3:
		return "L3"
	default:
		return "L?"
	}
}

// ParseLevel 解析 "L0".."L3"(或 "0".."3")。
func ParseLevel(s string) (Level, bool) {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "L0", "0":
		return L0, true
	case "L1", "1":
		return L1, true
	case "L2", "2":
		return L2, true
	case "L3", "3":
		return L3, true
	default:
		return L0, false
	}
}

// Strength 策略层自我改进强度(S0~S3)；一期只保存与展示，不消费。
type Strength int32

const (
	S0 Strength = iota
	S1
	S2
	S3
)

func (s Strength) String() string {
	switch s {
	case S0:
		return "S0"
	case S1:
		return "S1"
	case S2:
		return "S2"
	case S3:
		return "S3"
	default:
		return "S?"
	}
}

// ParseStrength 解析 "S0".."S3"(或 "0".."3")。
func ParseStrength(s string) (Strength, bool) {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "S0", "0":
		return S0, true
	case "S1", "1":
		return S1, true
	case "S2", "2":
		return S2, true
	case "S3", "3":
		return S3, true
	default:
		return S0, false
	}
}

// 缺口类型(Diagnosis.Kind)。
const (
	KindMissingMCPTool   = "missing_mcp_tool"
	KindMissingSkill     = "missing_skill"
	KindMissingKnowledge = "missing_knowledge"
	KindWrongConfig      = "wrong_config"
	KindModelTooWeak     = "model_too_weak"
	KindStrategyWeak     = "strategy_weak"
)

// 候选种类(Candidate.Kind)。
const (
	CandMCP       = "mcp"
	CandSkill     = "skill"
	CandKnowledge = "knowledge"
	CandStrategy  = "strategy"
	CandExternal  = "external" // 7c: 外部查找源（只 suggest）
)

// 工具风险分类(对齐 enhanced/risk)。
const (
	RiskRecon       = "recon"
	RiskStateChange = "state_change"
	RiskDestructive = "destructive"
	RiskUnknown     = "unknown"
)

// 触发信号(CapabilityGap.Signal)。前四个来自 reflector 的 Decision.Signal。
const (
	SigRepeat       = "repeat"
	SigOscillation  = "oscillation"
	SigNoProgress   = "no_progress"
	SigErrorStreak  = "error_streak"
	SigToolMissing  = "tool_missing"
	SigVerifyFailed = "verify_failed"
)

// capabilitySignals 是"可能意味着缺能力"的信号集合。
// max_actions/wall_clock 属总量熔断，不触发采购，避免把"任务太大"误判成"缺能力"。
var capabilitySignals = map[string]bool{
	SigRepeat: true, SigOscillation: true, SigNoProgress: true,
	SigErrorStreak: true, SigToolMissing: true, SigVerifyFailed: true,
}

// IsCapabilitySignal 判断某信号是否应触发自我改进闭环。
func IsCapabilitySignal(signal string) bool {
	return capabilitySignals[strings.ToLower(strings.TrimSpace(signal))]
}

// CapabilityGap 能力缺口事件（检测器唯一产物，不含任何动作）。
type CapabilityGap struct {
	ID     string    `json:"id"`
	TaskID string    `json:"task_id"` // 会话 ID
	Signal string    `json:"signal"`
	Reason string    `json:"reason"`
	Trace  []string  `json:"trace,omitempty"` // 近期工具名
	At     time.Time `json:"at"`
}

// Diagnosis 诊断结论。诊断只产出 query/关键词，不限定只查哪一个源。
type Diagnosis struct {
	GapID    string   `json:"gap_id"`
	Kind     string   `json:"kind"`
	Want     string   `json:"want"`
	Query    string   `json:"query"`
	Keywords []string `json:"keywords"`
}

// Candidate 一个候选（查找源产出）。
type Candidate struct {
	Kind       string  `json:"kind"`
	Name       string  `json:"name"`
	Source     string  `json:"source"`
	License    string  `json:"license"`
	RiskClass  string  `json:"risk_class"`
	Trust      float64 `json:"trust"`
	Detail     string  `json:"detail"`
	TargetKeys []string `json:"target_keys,omitempty"`
	// 2b: 合成候选的正文（knowledge md / skill SKILL.md）与归类（knowledge 入库的 category）。
	Content  string `json:"content,omitempty"`
	Category string `json:"category,omitempty"`
	// 2b: 合成候选允许出现的 URL host（来自 replay 素材）；SafetyCheck 用它判"外联到非预期 host"。
	AllowedHosts []string `json:"allowed_hosts,omitempty"`
	// 3b: MCP 候选的配置规格（来自人给的候选目录）。
	Spec *MCPSpec `json:"spec,omitempty"`
	// 3c: 策略层（提示词）候选字段：key、before 原文（供 diff/显示，不进 ledger 大字段）、before hash。
	StrategyKey        string `json:"strategy_key,omitempty"`
	StrategyBefore     string `json:"-"`
	StrategyBeforeHash string `json:"strategy_before_hash,omitempty"`
	StrategyDiff       *StrategyDiffStat `json:"strategy_diff,omitempty"`
	// 5a: 阈值策略
	StrategyKind       string         `json:"strategy_kind,omitempty"`
	StrategyThresholds map[string]int `json:"strategy_thresholds,omitempty"`
}

var digitsRE = regexp.MustCompile(`\d+`)

// normalizeReason 归一化原因里的数字（端口/ID/计数等噪声），使同类缺口指纹稳定。
func normalizeReason(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = digitsRE.ReplaceAllString(s, "#")
	return strings.Join(strings.Fields(s), " ")
}

// Fingerprint 由 taskID + signal + 归一化 reason 生成 16 hex 稳定指纹。
func Fingerprint(taskID, signal, reason string) string {
	h := sha1.New()
	_, _ = h.Write([]byte(taskID + "\x00" + strings.ToLower(strings.TrimSpace(signal)) + "\x00" + normalizeReason(reason)))
	return hex.EncodeToString(h.Sum(nil))[:16]
}
