package selfimprove

// synth.go 2b: 从 replay 素材合成一条新的 knowledge 笔记候选（启发式模板，零 LLM）。
// 2b 自动合成只出 knowledge；skill 合成留三期（acquirer/prover/promoter 的 skill 通路照建照测）。
// 合成正文是"将被写入正式库的新内容"——必须过 logsan 第二道脱敏 + 之后还有 governor 与 SafetyCheck。

import (
	"fmt"
	"net/url"
	"strings"
)

const synthCategory = "自我改进"

// SynthKnowledge 从 replay 合成一条 knowledge 候选；无 replay/无动作 → nil。
// san 为第二道脱敏（app.go 注入 logSanitizer.Sanitize）；可为 nil。
func SynthKnowledge(gap CapabilityGap, diag Diagnosis, rf *ReplayFile, san func(string) string) *Candidate {
	if rf == nil || len(rf.Actions) == 0 {
		return nil
	}
	// 聚合卡死 streak：工具频次 + 最后一次失败的样子
	tool := rf.Actions[len(rf.Actions)-1].Tool
	failCount := 0
	for _, a := range rf.Actions {
		if !a.Success {
			failCount++
		}
	}
	last := rf.Actions[len(rf.Actions)-1]
	args := last.Args
	if len([]rune(args)) > 300 {
		args = string([]rune(args)[:300]) + "…"
	}
	res := last.Result
	if len([]rune(res)) > 300 {
		res = string([]rune(res)[:300]) + "…"
	}
	title := fmt.Sprintf("自我改进笔记: %s %s (%s)", tool, gap.Signal, gap.ID)
	if len([]rune(title)) > 80 {
		title = string([]rune(title)[:80])
	}
	var b strings.Builder
	b.WriteString("# " + title + "\n\n")
	b.WriteString(fmt.Sprintf("- 会话: %s · 缺口: %s · 时间: %s\n", gap.TaskID, gap.ID, gap.At.Format("2006-01-02 15:04")))
	b.WriteString(fmt.Sprintf("- 触发信号: %s（%s）\n\n", gap.Signal, strings.ReplaceAll(gap.Reason, "\n", " ")))
	b.WriteString("## 卡死现象\n")
	b.WriteString(fmt.Sprintf("- 连续 %d 次 %s 失败（窗口共 %d 个动作）\n", failCount, tool, len(rf.Actions)))
	b.WriteString(fmt.Sprintf("- 最后一次参数: `%s`\n", args))
	b.WriteString(fmt.Sprintf("- 最后一次返回: %s\n\n", res))
	b.WriteString("## 建议方向\n")
	b.WriteString(synthHint(gap.Signal) + "\n")
	body := b.String()
	if san != nil {
		body = san(body)
	}
	// 允许出现的 host = replay 素材里出现过的 host（SafetyCheck 据此判"外联到非预期 host"）。
	allowed := replayHosts(rf)
	return &Candidate{
		Kind:         CandKnowledge,
		Name:         title,
		Source:       "synth:" + gap.ID, // 注意：Source 会被 governor 红线词表扫描，别含 "selfimprove" 字样
		License:      "internal",
		RiskClass:    RiskRecon,
		Trust:        0.5,
		Detail:       truncateRunes(body, 600),
		Content:      body,
		Category:     synthCategory,
		AllowedHosts: allowed,
	}
}

func synthHint(signal string) string {
	switch signal {
	case SigErrorStreak:
		return "检查返回里是否 not found / permission denied / timeout；确认工具是否注册、路径是否存在、权限是否足够；必要时换等价工具。"
	case SigRepeat:
		return "同一动作已连续重复；先确认目标当前状态/产物是否真的变了，再换参数或换工具，避免原地重试。"
	case SigNoProgress:
		return "连续多步结果无变化；重新核对目标与假设，切换策略或入口。"
	case SigOscillation:
		return "在两个动作间来回；选定一个方向深挖，或补充新信息后再定。"
	default:
		return "复核上一次失败原因，调整参数/路线后重试。"
	}
}


// replayHosts 提取 replay 素材（args/result）里出现过的 URL host（去重、小写）。
func replayHosts(rf *ReplayFile) []string {
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		for _, m := range httpURLRE.FindAllString(s, -1) {
			if u, err := url.Parse(m); err == nil && u.Hostname() != "" {
				h := strings.ToLower(u.Hostname())
				if !seen[h] {
					seen[h] = true
					out = append(out, h)
				}
			}
		}
	}
	for _, a := range rf.Actions {
		add(a.Args)
		add(a.Result)
	}
	return out
}
