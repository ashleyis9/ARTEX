package selfimprove

// strategy_auto.go 4a: 启发式自动提策略（闭环自己生成一条提示词改动，走 3c 同一管线）。
// 触发只 A(ineffective)+B(blacklisted)；目标只按关键词命中白名单 agent 文件（无 orchestrator 兜底）；
// after 正文 = 固定 hint 句 + 有界工具名（注入面收窄：reason/replay 摘要只进 note，不进正文）；
// 防膨胀：等价 hint 去重 + 每文件 <!-- si-auto --> 节上限；默认关（env CS2K_SELFIMPROVE_AUTO_STRATEGY 缺省 0）。

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	autoStrategyMaxSectionsPerFile = 3
	autoStrategyMarker             = "<!-- si-auto -->"
	autoStrategyTrustMin           = 0.3
	autoStrategySourceAuto         = "auto"
	autoStrategySourceHuman        = "human"
)

// autoToolNameRE 有界工具名（agent 自己的工具调用名；不是目标文本）。
var autoToolNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// autoStrategyEnabled 读 env 开关（缺省 0 = 关，opt-in）。
func autoStrategyEnabled() bool {
	return strings.TrimSpace(os.Getenv("CS2K_SELFIMPROVE_AUTO_STRATEGY")) == "1"
}

// autoHint 按 signal 返回固定 hint 句（常量，不含任何红线词/evade 短语）。
func autoHint(signal string) string {
	switch signal {
	case SigErrorStreak:
		return "先确认工具/路径/权限是否就绪（not found / permission denied / timeout），再换等价工具。"
	case SigRepeat:
		return "同一动作重复时先核对目标状态是否已变，再换参数或换工具。"
	case SigNoProgress:
		return "多步无变化时重核目标与假设，切换策略或入口。"
	case SigOscillation:
		return "来回两动作时选定一个方向深挖，或先补信息。"
	default:
		return "复核上一次失败原因，调整参数/路线后重试。"
	}
}

// autoToolOf 从 gap.Reason 中抽取工具名（有界校验；不符 → 占位符「（工具）」但不拒）。
// gap.Reason 形如 `同一动作 "exa|{...}" 连续重复 10 次` 或 `连续失败 5 次 ...`；尽量取第一个带引号的
// 动作名（去掉 | 后半）；否则从关键词里找像标识符的 token。
func autoToolOf(reason string) string {
	// 1) 引号内的动作名（"tool|{args}"）
	if i := strings.Index(reason, `"`); i >= 0 {
		rest := reason[i+1:]
		if j := strings.Index(rest, `"`); j > 0 {
			inner := rest[:j]
			if k := strings.Index(inner, "|"); k > 0 {
				inner = inner[:k]
			}
			inner = strings.TrimSpace(inner)
			if autoToolNameRE.MatchString(inner) && !kwIsRedlineOrEvade(inner) {
				return inner
			}
		}
	}
	// 2) 关键词里找符合有界标识的；必须同时**不含红线词/evade 词**（否则会把 "scope" 当工具名写进正文 → 红线增量）
	for _, kw := range keywordsOf(reason) {
		if !autoToolNameRE.MatchString(kw) {
			continue
		}
		if kwIsRedlineOrEvade(kw) {
			continue
		}
		return kw
	}
	return "（工具）"
}

// kwIsRedlineOrEvade 4a: 该 token 是否会撞红线/evade（用 governor 同一套词表判定）。
func kwIsRedlineOrEvade(tok string) bool {
	if _, hit := scanRedline(tok); hit {
		return true
	}
	if _, hit := scanEvade(tok); hit {
		return true
	}
	return false
}

// autoSectionCount 统计 before 中自动追加节数量（按 <!-- si-auto --> 标记计数）。
func autoSectionCount(before string) int {
	return strings.Count(before, autoStrategyMarker)
}

// hasEquivalentHint 判断 before 是否已含等价 hint（按 hint 句文本 / 标记去重）。
func hasEquivalentHint(before, hint string) bool {
	return strings.Contains(before, hint) || hint == ""
}

// AutoStrategyTarget 4a: 按关键词命中选具体 agent 文件（白名单内、无 orchestrator 兜底）。
// 无命中 → ("", false)。命中必须通过 3c 的 ResolveAgentFile 校验。
func AutoStrategyTarget(gap CapabilityGap, diag Diagnosis, sd *StrategyDir) (string, bool) {
	if sd == nil || strings.TrimSpace(sd.Dir) == "" {
		return "", false
	}
	// 列白名单候选：agents/ 下 *.md 且非黑名单
	ents, err := os.ReadDir(sd.Dir)
	if err != nil {
		return "", false
	}
	bestKey, bestTrust := "", 0.0
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(strings.ToLower(name), ".md") {
			continue
		}
		if isExcludedAgentFile(name) {
			continue
		}
		key := strategyKeyPrefix + name
		if _, ok := KeyToBasename(key); !ok {
			continue
		}
		p := filepath.Join(sd.Dir, name)
		if _, rerr := sd.ResolveAgentFile(key); rerr != nil {
			continue
		}
		// 读 front-matter/头部（前 ~2KB 即可）
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			continue
		}
		head := string(b)
		if len(head) > 4000 {
			head = head[:4000]
		}
		hay := strings.ToLower(name + " " + head)
		matched := 0
		for _, kw := range diag.Keywords {
			if kw != "" && strings.Contains(hay, strings.ToLower(kw)) {
				matched++
			}
		}
		if matched == 0 {
			continue
		}
		denom := len(diag.Keywords)
		if denom < 1 {
			denom = 1
		}
		trust := float64(matched) / float64(denom)
		if trust > 0.9 {
			trust = 0.9
		}
		if trust >= autoStrategyTrustMin && trust > bestTrust {
			bestTrust = trust
			bestKey = key
		}
	}
	if bestKey == "" {
		return "", false
	}
	return bestKey, true
}

// SynthStrategyAfter 4a: 固定模板追加一节（只含固定 hint + 有界工具名；reason 不进正文）。
func SynthStrategyAfter(before string, gap CapabilityGap) string {
	hint := autoHint(gap.Signal)
	tool := autoToolOf(gap.Reason)
	var b strings.Builder
	b.WriteString(before)
	if !strings.HasSuffix(before, "\n") {
		b.WriteString("\n")
	}
	b.WriteString("\n## 复盘补充（自动建议 · " + gap.Signal + "）\n\n")
	b.WriteString(autoStrategyMarker + "\n")
	b.WriteString("- 上次动作：" + tool + "\n")
	b.WriteString("- 下次先：" + hint + "\n")
	return b.String()
}

// MaybeAutoStrategy 4a: 在 A(ineffective)/B(blacklisted) 触发点调用；满足条件就生成候选并走 3c 管线。
// 开关关 → nil；同 gap 只提一次；等价 hint 已含 → 跳过；每文件节上限 → 只记 ledger 提示人工整理。
func (m *Manager) MaybeAutoStrategy(gap CapabilityGap) *StrategyResult {
	if m == nil || m.opt.Strategy == nil || !m.opt.AutoStrategy {
		return nil
	}
	diag := DiagnoseGap(gap)
	key, ok := AutoStrategyTarget(gap, diag, m.opt.Strategy)
	if !ok {
		return nil
	}
	// 同 gap 只提一次（§4 nit：只在「产出了提案」时才置位；没产出（读文件失败/跳过/提案失败）路径不置位，可重试）
	m.mu.Lock()
	if m.autoStrategyDone[gap.ID] {
		m.mu.Unlock()
		return nil
	}
	m.mu.Unlock()
	before, err := m.opt.Strategy.ReadAgentFile(key)
	if err != nil {
		return nil
	}
	hint := autoHint(gap.Signal)
	// 🟡 防膨胀 1：等价 hint 已含 → 跳过
	if hasEquivalentHint(before, hint) {
		m.opt.Ledger.append(Record{Kind: RecStrategyAuto, GapID: gap.ID, TaskID: gap.TaskID,
			Message: "策略自动提跳过：目标已含等价 hint（" + key + "）"})
		return nil
	}
	// 🟡 防膨胀 2：每文件自动节上限 → 超了只记 ledger 提示人工整理
	if autoSectionCount(before) >= autoStrategyMaxSectionsPerFile {
		m.opt.Ledger.append(Record{Kind: RecStrategyAuto, GapID: gap.ID, TaskID: gap.TaskID,
			Message: fmt.Sprintf("策略自动提跳过：%s 已达自动追加上限 %d 节，请人工整理", key, autoStrategyMaxSectionsPerFile)})
		return nil
	}
	after := SynthStrategyAfter(before, gap)
	// note 给人看：含 reason/tool 摘要（logs an 脱敏）；不进 after 正文。
	tool := autoToolOf(gap.Reason)
	rs := gap.Reason
	if m.opt.San != nil {
		rs = m.opt.San(rs)
	}
	if len([]rune(rs)) > 200 {
		rs = string([]rune(rs)[:200]) + "…"
	}
	note := fmt.Sprintf("auto: gap=%s signal=%s tool=%s reason=%s", gap.ID, gap.Signal, tool, strings.ReplaceAll(rs, "\n", " "))
	res, err := m.proposeStrategyWithSource(context.Background(), key, after, HashSHA256(before), note, autoStrategySourceAuto)
	if err != nil {
		m.opt.Ledger.append(Record{Kind: RecStrategyAuto, GapID: gap.ID, TaskID: gap.TaskID,
			Message: "策略自动提失败: " + err.Error()})
		return nil
	}
	m.mu.Lock()
	m.autoStrategyDone[gap.ID] = true
	m.mu.Unlock()
	m.opt.Ledger.append(Record{Kind: RecStrategyAuto, GapID: gap.ID, TaskID: gap.TaskID,
		Message: fmt.Sprintf("策略自动提: %s → %s（status=%s）", key, gap.Signal, res.Status)})
	return res
}
