package selfimprove

// skill_synth.go 7a: 模板态 skill 自动合成（纯模板、零 LLM；LLM 润色留 7b）。
//   - 复用 2b 已建的 CandSkill 通路（acquirer.StageSkill / prover.proveSkill / promoter.ActivateSkill / RollbackSkill）。
//   - 命门：proveSkill 新增 GuardContent(after) 全文红线+evade（fail-closed）；模板可控 → 恒过。
//   - name = learned-<gapID[:8]>（**非红线前缀**：不含 selfimprove/scope/hitl 等）。
//   - allowed-tools: [] 强制空（人 POST 的 {skill_md} 带非空也剥空/拒）。
//   - 触发 A(ineffective)+B(blacklisted)，独立开关独立去重（与 4a auto-strategy 并列）；默认关（env CS2K_SELFIMPROVE_AUTO_SKILL=1）。
//   - 每 gap 一次；同 name 已存在 → 跳过（不覆盖手写 skill）。

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const skillNamePrefix = "learned-"

var skillNameRE = regexp.MustCompile(`^learned-[a-z0-9]{6,16}$`)

// SkillName 7a: 从 gap ID 派生稳定 skill 名（learned-<id[:8]>，小写）。
func SkillName(gapID string) string {
	g := strings.ToLower(strings.TrimSpace(gapID))
	g = regexp.MustCompile(`[^a-z0-9]`).ReplaceAllString(g, "")
	if len(g) > 8 {
		g = g[:8]
	}
	if len(g) < 6 {
		g = (g + "000000")[:6]
	}
	return skillNamePrefix + g
}

// skillSignalDesc 7a: 按 signal 固定 description 句（模板，零变量自由文本）。
func skillSignalDesc(signal string) string {
	switch signal {
	case SigErrorStreak:
		return "连续失败场景下的排查与重试顺序（自我改进自动生成）。"
	case SigRepeat:
		return "同一动作重复时的状态核对与换参策略（自我改进自动生成）。"
	case SigNoProgress:
		return "多步无进展时的目标复核与策略切换（自我改进自动生成）。"
	case SigOscillation:
		return "两动作来回时的方向收敛与补信息（自我改进自动生成）。"
	default:
		return "复核失败原因并调整参数/路线后重试（自我改进自动生成）。"
	}
}

func skillSignalWhen(signal string) string {
	switch signal {
	case SigErrorStreak:
		return "连续多次工具调用失败（not found / permission denied / timeout）时。"
	case SigRepeat:
		return "同一动作连续重复、结果没有变化时。"
	case SigNoProgress:
		return "多步执行后没有新进展时。"
	case SigOscillation:
		return "在两个动作之间来回打转时。"
	default:
		return "上一步失败、需要调整策略时。"
	}
}

func skillHintSteps(signal string) []string {
	switch signal {
	case SigErrorStreak:
		return []string{"先确认工具/路径/权限是否就绪（not found / permission denied / timeout）。", "再换等价工具或调整参数重试。"}
	case SigRepeat:
		return []string{"先核对目标当前状态/产物是否真的变了。", "再换参数或换工具，避免原地重试。"}
	case SigNoProgress:
		return []string{"重新核对目标与假设。", "切换策略或入口后再试。"}
	case SigOscillation:
		return []string{"选定一个方向深挖，或先补信息再定。"}
	default:
		return []string{"复核上一次失败原因。", "调整参数/路线后重试。"}
	}
}

func skillNoteLine(signal string) string {
	switch signal {
	case SigErrorStreak:
		return "先解决“工具/权限/路径就绪”再换工具，避免连续空转。"
	case SigRepeat:
		return "重复前先确认状态已变，避免无效重复。"
	case SigNoProgress:
		return "无进展先换策略，不要在多步里硬磨。"
	case SigOscillation:
		return "避免在两动作间反复，先定方向或补信息。"
	default:
		return "先复核失败原因再重试。"
	}
}

// SynthSkill 7a: 生成模板态 SKILL.md 候选（零 LLM、变量有界：signal 枚举 + 有界工具名）。
// 返回 Candidate{Kind: CandSkill, Name: <skill 名>, Content: 完整 SKILL.md}。
func SynthSkill(gap CapabilityGap, san func(string) string) *Candidate {
	name := SkillName(gap.ID)
	tool := autoToolOf(gap.Reason)
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString("name: " + name + "\n")
	b.WriteString("description: " + skillSignalDesc(gap.Signal) + "\n")
	b.WriteString("allowed-tools: \"\"\n")
	b.WriteString("---\n\n")
	b.WriteString("## 何时用\n" + skillSignalWhen(gap.Signal) + "\n\n")
	b.WriteString("## 步骤\n")
	for i, st := range skillHintSteps(gap.Signal) {
		b.WriteString(fmt.Sprintf("%d. %s\n", i+1, st))
	}
	if tool != "" && tool != "（工具）" {
		b.WriteString("- 上次动作：" + tool + "\n")
	}
	b.WriteString("\n## 注意\n- " + skillNoteLine(gap.Signal) + "\n")
	body := b.String()
	if san != nil {
		body = san(body)
	}
	return &Candidate{
		Kind:      CandSkill,
		Name:      name,
		Source:    "skill_synth:" + gap.ID,
		License:   "internal",
		RiskClass: RiskRecon,
		Trust:     0.5,
		Detail:    truncateRunes(body, 400),
		Content:   body,
	}
}

// ForceEmptyAllowedTools 7a: 强制 SKILL.md front-matter 的 allowed-tools 为空（[]）。
// 管道永不授工具权限：人 POST 的 skill_md 若带非空 allowed-tools → 剥空。
// 返回 (处理后的 skill_md, 是否原本非空)。
func ForceEmptyAllowedTools(skillMD string) (string, bool) {
	lines := strings.Split(skillMD, "\n")
	inFM := false
	fmEnd := -1
	for i, ln := range lines {
		t := strings.TrimSpace(ln)
		if i == 0 && t == "---" {
			inFM = true
			continue
		}
		if inFM && t == "---" {
			fmEnd = i
			break
		}
	}
	if fmEnd < 0 {
		// 没有 front-matter → 补一个最小 front-matter（name 由调用方保证）
		return skillMD, false
	}
	changed := false
	hasAllowed := false
	for i := 1; i < fmEnd; i++ {
		t := strings.TrimSpace(lines[i])
		if strings.HasPrefix(strings.ToLower(t), "allowed-tools") {
			hasAllowed = true
			rest := strings.TrimSpace(strings.TrimPrefix(t, "allowed-tools"))
			rest = strings.TrimSpace(strings.TrimPrefix(rest, ":"))
			if rest != "" && rest != `""` && rest != "''" && rest != "[]" {
				changed = true
			}
			lines[i] = `allowed-tools: ""`
		}
	}
	if !hasAllowed {
		lines = append(lines[:fmEnd], append([]string{`allowed-tools: ""`}, lines[fmEnd:]...)...)
		changed = true
	}
	return strings.Join(lines, "\n"), changed
}

// SkillNameFromMD 7a: 从 SKILL.md front-matter 取 name（没有/非法 → ""）。
func SkillNameFromMD(skillMD string) string {
	for _, ln := range strings.Split(skillMD, "\n") {
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(strings.ToLower(t), "name:") {
			v := strings.TrimSpace(strings.TrimPrefix(t, "name:"))
			v = strings.Trim(v, `"'`)
			return v
		}
		if t == "---" && ln != strings.Split(skillMD, "\n")[0] {
			break
		}
	}
	return ""
}

// ValidateSkillName 7a: name 必须是 learned-<6..16 小写字母数字>（非红线前缀）。
func ValidateSkillName(name string) bool { return skillNameRE.MatchString(name) }

// skillNameExists 7a: skills/ 下是否已有同名 skill 目录（不覆盖手写 skill）。
func (m *Manager) skillNameExists(name string) bool {
	if m.opt.SkillsRoot == "" {
		return false
	}
	st, err := os.Stat(filepath.Join(m.opt.SkillsRoot, name))
	return err == nil && st.IsDir()
}

// MaybeAutoSkill 7a: 触发 A+B 时调用（与 4a MaybeAutoStrategy 并列、独立开关独立去重）。
// 默认关（AutoSkill 由 env CS2K_SELFIMPROVE_AUTO_SKILL=1 控制）。每 gap 一次。同 name 已存在 → 跳过。
func (m *Manager) MaybeAutoSkill(gap CapabilityGap) *Advice {
	if m == nil || !m.opt.AutoSkill || m.opt.Acquirer == nil || m.opt.Prover == nil || m.opt.Proposals == nil {
		return nil
	}
	m.mu.Lock()
	if m.autoSkillDone[gap.ID] {
		m.mu.Unlock()
		return nil
	}
	m.mu.Unlock()
	c := SynthSkill(gap, m.opt.San)
	if c == nil {
		return nil
	}
	if m.skillNameExists(c.Name) {
		m.opt.Ledger.append(Record{Kind: RecSkillSkipped, GapID: gap.ID, TaskID: gap.TaskID,
			Message: "skill 自动合成跳过：同名已存在 " + c.Name})
		return nil
	}
	c, polished := m.maybePolishSkill(gap, c)
	m.opt.Ledger.append(Record{Kind: RecSkillSynth, GapID: gap.ID, TaskID: gap.TaskID,
		Message: "skill 自动合成: " + c.Name, Cand: c})
	adv := m.proposeSkillCandidatePolished(gap, c, polished)
	if adv != nil { // §4 nit：只在产出了提案时才置位（没产出可重试）
		m.mu.Lock()
		m.autoSkillDone[gap.ID] = true
		m.mu.Unlock()
	}
	return adv
}

// maybePolishSkill 7b: 若注入 SkillLLM，则润色模板（失败退回模板）。返回 (候选, 是否润色成功)。
// 不变量：只改文本来源；下游闸全部原样（GuardContent 由调用方用同一个 governor 跑）。
func (m *Manager) maybePolishSkill(gap CapabilityGap, c *Candidate) (*Candidate, bool) {
	if m.opt.SkillLLM == nil || c == nil {
		return c, false
	}
	tmpl := c.Content
	after, ok, why := PolishSkillWithLLM(context.Background(), tmpl, gap, m.opt.SkillLLM, m.opt.San)
	if !ok {
		m.opt.Ledger.append(Record{Kind: RecSkillLLMFallback, GapID: gap.ID, TaskID: gap.TaskID,
			Message: "LLM 润色失败，退回模板: " + why})
		return c, false
	}
	// 复用 7a 的 GuardContent 原样全文扫（同一 governor、无弱版本、无白名单）；被拒 → 退回模板。
	if err := m.opt.Governor.GuardContent(after); err != nil {
		m.opt.Ledger.append(Record{Kind: RecSkillLLMFallback, GapID: gap.ID, TaskID: gap.TaskID,
			Message: "LLM 润色稿被 GuardContent 拒，退回模板: " + err.Error()})
		return c, false
	}
	m.opt.Ledger.append(Record{Kind: RecSkillLLMUsed, GapID: gap.ID, TaskID: gap.TaskID,
		Message: "skill 经 LLM 润色: " + c.Name})
	nc := *c
	nc.Content = after
	nc.Detail = truncateRunes(after, 400)
	return &nc, true
}

// proposeSkillCandidate 7a: Guard → GuardContent → Stage → Prove(GuardContent+smoke) → Proposal → HITL。
func (m *Manager) proposeSkillCandidate(gap CapabilityGap, c *Candidate) *Advice {
	return m.proposeSkillCandidatePolished(gap, c, false)
}

// proposeSkillCandidatePolished 7a/7b: 同上，带 SkillLLMPolished 标记（HITL 卡显示「经 LLM 润色」）。
func (m *Manager) proposeSkillCandidatePolished(gap CapabilityGap, c *Candidate, polished bool) *Advice {
	if err := m.opt.Governor.Guard(*c); err != nil {
		m.opt.Ledger.Blocked(gap, *c, err)
		return nil
	}
	if err := m.opt.Governor.GuardContent(c.Content); err != nil {
		m.opt.Ledger.append(Record{Kind: RecSkillBlocked, GapID: gap.ID, TaskID: gap.TaskID,
			Message: "skill 正文被红线扫描拒: " + err.Error()})
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	staged, err := m.opt.Acquirer.Stage(ctx, gap.ID, *c)
	if err != nil {
		m.opt.Ledger.Errorf(gap, "skill 暂存失败: "+err.Error())
		return nil
	}
	proof := m.opt.Prover.Prove(ctx, staged)
	if proof.InfraError {
		m.opt.Ledger.Errorf(gap, "skill prover 基建错: "+proof.ErrMsg)
		_ = m.opt.Acquirer.Discard(ctx, staged)
		return nil
	}
	if !proof.OK() {
		m.opt.Ledger.append(Record{Kind: RecProved, GapID: gap.ID, TaskID: gap.TaskID,
			Message: "skill 验证未过: " + proofSummary(proof), Cand: c})
		_ = m.opt.Acquirer.Discard(ctx, staged)
		return nil
	}
	m.opt.Ledger.append(Record{Kind: RecProved, GapID: gap.ID, TaskID: gap.TaskID,
		Message: "skill 验证通过", Cand: c})
	prop := m.opt.Proposals.Add(&Proposal{
		GapID: gap.ID, TaskID: gap.TaskID, Signal: gap.Signal, Kind: CandSkill, Name: c.Name,
		Candidate: *c, Proof: proof, Status: ProposalPending,
		SkillLLMPolished: polished,
		StagedID: staged.ID, StagedDir: staged.Dir,
		ExpiresAt: time.Now().Add(m.opt.ProposalTTL),
	})
	m.opt.Ledger.append(Record{Kind: RecProposal, GapID: gap.ID, TaskID: gap.TaskID,
		Message: "待审批 skill 提案: " + prop.ID + " (" + c.Name + ") 过期 " + prop.ExpiresAt.Format("15:04:05"), Cand: c})
	if m.approvalFn() != nil {
		go m.awaitApproval(prop.ID)
	}
	adv := Advice{GapID: gap.ID, TaskID: gap.TaskID, Signal: gap.Signal, Kind: KindMissingSkill,
		Want: gap.Reason, Query: gap.ID, Candidates: []Candidate{*c}, At: time.Now()}
	m.mu.Lock()
	m.advice = append(m.advice, adv)
	if len(m.advice) > m.maxKeep {
		m.advice = m.advice[len(m.advice)-m.maxKeep:]
	}
	m.mu.Unlock()
	m.opt.Detector.MarkResult(gap.ID, false)
	return &adv
}

// ProposeSkill 7a: 人 POST 入口（{skill_md} 或 {gap_id}）。返回提案 ID（或状态）。
//   - skill_md：人给整篇（强制 allowed-tools 空；name 必须 learned-*；GuardContent 全文扫）
//   - gap_id：按 gap 合成（SynthSkill）
func (m *Manager) ProposeSkill(ctx context.Context, skillMD, gapID, note string) (string, error) {
	if m == nil || m.opt.Acquirer == nil || m.opt.Prover == nil || m.opt.Proposals == nil {
		return "", fmt.Errorf("skill 通路未就绪")
	}
	if strings.TrimSpace(gapID) != "" && strings.TrimSpace(skillMD) == "" {
		g := CapabilityGap{ID: gapID, TaskID: "skill:" + gapID, Signal: SigErrorStreak, Reason: note} // TaskID 非空（HITL 审批的会话访问检查用）
		c := SynthSkill(g, m.opt.San)
		if c == nil {
			return "", fmt.Errorf("合成失败")
		}
		c, polished := m.maybePolishSkill(g, c)
		adv := m.proposeSkillCandidatePolished(g, c, polished)
		if adv == nil {
			return "", fmt.Errorf("未产出提案（见 ledger）")
		}
		for _, p := range m.opt.Proposals.List(ProposalPending) {
			if p.GapID == gapID && p.Kind == CandSkill {
				return p.ID, nil
			}
		}
		return "", fmt.Errorf("未找到提案")
	}
	md := strings.TrimSpace(skillMD)
	if md == "" {
		return "", fmt.Errorf("skill_md 或 gap_id 至少给一个")
	}
	md, _ = ForceEmptyAllowedTools(md) // 强制 allowed-tools 空
	name := SkillNameFromMD(md)
	if !ValidateSkillName(name) {
		return "", fmt.Errorf("name 必须是 learned-<6..16 小写字母数字>（非红线前缀）: %q", name)
	}
	if m.skillNameExists(name) {
		return "", fmt.Errorf("同名 skill 已存在（不覆盖）: %s", name)
	}
	c := &Candidate{Kind: CandSkill, Name: name, Source: "skill_human", License: "internal",
		RiskClass: RiskRecon, Trust: 0.5, Detail: truncateRunes(md, 400), Content: md}
	g := CapabilityGap{ID: "skill-human-" + name, TaskID: "skill", Signal: "skill_human", Reason: note}
	if err := m.opt.Governor.Guard(*c); err != nil {
		m.opt.Ledger.Blocked(g, *c, err)
		return "", err
	}
	if err := m.opt.Governor.GuardContent(c.Content); err != nil {
		m.opt.Ledger.append(Record{Kind: RecSkillBlocked, GapID: g.ID, TaskID: g.TaskID,
			Message: "skill 正文被红线扫描拒: " + err.Error()})
		return "", err
	}
	staged, err := m.opt.Acquirer.Stage(ctx, g.ID, *c)
	if err != nil {
		return "", err
	}
	proof := m.opt.Prover.Prove(ctx, staged)
	if !proof.OK() {
		_ = m.opt.Acquirer.Discard(ctx, staged)
		return "", fmt.Errorf("验证未过: %s", proofSummary(proof))
	}
	prop := m.opt.Proposals.Add(&Proposal{
		GapID: g.ID, TaskID: g.TaskID, Signal: g.Signal, Kind: CandSkill, Name: name,
		Candidate: *c, Proof: proof, Status: ProposalPending,
		StagedID: staged.ID, StagedDir: staged.Dir,
		ExpiresAt: time.Now().Add(m.opt.ProposalTTL),
	})
	m.opt.Ledger.append(Record{Kind: RecProposal, GapID: g.ID, TaskID: g.TaskID,
		Message: "待审批 skill 提案(人): " + prop.ID + " (" + name + ")", Cand: c})
	if m.approvalFn() != nil {
		go m.awaitApproval(prop.ID)
	}
	return prop.ID, nil
}
