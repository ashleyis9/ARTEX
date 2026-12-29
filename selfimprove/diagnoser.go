package selfimprove

// diagnoser.go 启发式诊断（一期不调 LLM，零成本）。只产出 query/关键词，不限定只查哪一个源。

import (
	"strings"
)

// Diagnosis 只认窄分类：missing_knowledge / missing_skill（+ missing_mcp_tool 仅占位）。
// 诊断由信号 + 原因文本决定，但查询两个源（知识库 + 本地 skills）都做，靠 Trust 排序。
func DiagnoseGap(gap CapabilityGap) Diagnosis {
	kind := KindMissingKnowledge
	switch gap.Signal {
	case SigToolMissing:
		kind = KindMissingMCPTool
	case SigErrorStreak, SigRepeat, SigNoProgress, SigOscillation:
		kind = KindMissingKnowledge
	}
	kw := keywordsOf(gap.Reason)
	query := strings.TrimSpace(gap.Reason)
	if query == "" {
		query = gap.Signal
	}
	return Diagnosis{GapID: gap.ID, Kind: kind, Want: gap.Reason, Query: query, Keywords: kw}
}

var stopwords = map[string]bool{
	"the": true, "a": true, "an": true, "of": true, "to": true, "and": true, "for": true,
	"是": true, "的": true, "了": true, "在": true, "和": true, "与": true,
}

var reasonNoise = map[string]bool{
	"连续失败": true, "连续": true, "失败": true, "次": true, "触发错误熔断": true, "建议换策略": true,
	"同一动作": true, "已连续重复": true, "触发重复熔断": true, "步无新进展": true, "触发无进展熔断": true,
	"来回打转": true, "最近": true, "个动作间": true, "动作": true, "tool": true, "not": true, "allowed": true,
}

// keywordsOf 从原因里抽取最多 8 个关键词（去停用词/去重）。
func keywordsOf(reason string) []string {
	fields := strings.FieldsFunc(strings.ToLower(reason), func(r rune) bool {
		return r == ' ' || r == ',' || r == '，' || r == '.' || r == '。' ||
			r == ':' || r == '：' || r == '/' || r == '\n' || r == '\t' ||
			r == '"' || r == '(' || r == ')' || r == '|' || r == '[' || r == ']'
	})
	seen := map[string]bool{}
	out := make([]string, 0, 8)
	for _, f := range fields {
		f = strings.TrimSpace(f)
		if len([]rune(f)) < 2 || stopwords[f] || reasonNoise[f] || seen[f] {
			continue
		}
		seen[f] = true
		out = append(out, f)
		if len(out) >= 8 {
			break
		}
	}
	return out
}
