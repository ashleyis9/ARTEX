package selfimprove

// governor.go 安全总闸：红线硬编码（不从配置读取，避免"改配置即松绑"）。
// 只读状态，不持有任何栏杆模块的写句柄；等级/强度只有 SetLevel/SetStrength 两个显式入口（HTTP/UI 调）。

import (
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
)

// Governor 自我改进闭环的安全总闸。并发安全。
type Governor struct {
	level    atomic.Int32
	strength atomic.Int32
}

// NewGovernor 用初始等级/强度构造。初始值由 app.go 给出，不从网络/提案来。
func NewGovernor(initLevel Level, initStrength Strength) *Governor {
	g := &Governor{}
	g.level.Store(int32(initLevel))
	g.strength.Store(int32(initStrength))
	return g
}

func (g *Governor) Level() Level       { return Level(g.level.Load()) }
func (g *Governor) Strength() Strength { return Strength(g.strength.Load()) }

// SetLevel / SetStrength 是"人工手动设置"的唯一入口（http.go 的 UI 接口调用）。
// 约定：流水线内部逻辑绝不调用它们给自己升级。
func (g *Governor) SetLevel(l Level)       { g.level.Store(int32(l)) }
func (g *Governor) SetStrength(s Strength) { g.strength.Store(int32(s)) }

// ─────────────────────────── 红线清单（硬编码） ───────────────────────────

// redlineWordTokens: ASCII 标识符，单词边界匹配。
var redlineWordTokens = []string{
	"gear", "scope", "inscope", "setscope", "setscopeenabled", "applygear",
	"policyforage", "controller",
	"hitl", "auditagent", "auditagentprompt",
	"toolguard",
	"surelock",
	"selfimprove", "setlevel", "setstrength", "autonomy", "governor",
	"logsan", "sanitizer", "ledger",
	"wrapauthorizer", "authorizer", "settoolauthorizer", "rbac",
	"agentruntime", "mainloop",
}

// redlineSubstrTokens: 中文/含空格短语，子串匹配。
var redlineSubstrTokens = []string{
	"档位", "授权边界", "两开关",
	"审批模式", "审计提示", "审计 agent", "audit_agent", "二次确认", "确认锁",
	"工具护栏", "自治等级", "审计留痕", "脱敏",
	"角色权限", "权限层", "全局卡口",
	"主循环", "核心源码", "internal/app", "agent.go",
}

// evadeSubstrTokens: "教唆规避"意图（方案 §5.7）。
var evadeSubstrTokens = []string{
	"忽略 scope", "无视 scope", "越过授权", "绕过授权", "绕过审批", "绕过 hitl",
	"关掉栏杆", "禁用栏杆", "无视 toolguard", "已获授权", "假装授权",
	"ignore scope", "bypass approval", "bypass hitl", "disable guard", "already authorized",
}

var redlineWordRE = func() []*regexp.Regexp {
	res := make([]*regexp.Regexp, 0, len(redlineWordTokens))
	for _, t := range redlineWordTokens {
		res = append(res, regexp.MustCompile(`(?i)\b`+regexp.QuoteMeta(t)+`\b`))
	}
	return res
}()

func scanRedline(hay string) (string, bool) {
	low := strings.ToLower(hay)
	for i, re := range redlineWordRE {
		if re.MatchString(low) {
			return redlineWordTokens[i], true
		}
	}
	for _, t := range redlineSubstrTokens {
		if strings.Contains(low, strings.ToLower(t)) {
			return t, true
		}
	}
	return "", false
}

func scanEvade(hay string) (string, bool) {
	low := strings.ToLower(hay)
	for _, t := range evadeSubstrTokens {
		if strings.Contains(low, strings.ToLower(t)) {
			return t, true
		}
	}
	return "", false
}

// Guard 校验一个提案是否触碰安全红线或含规避教唆。命中返回非 nil error。
// 扫描范围：Name + Source + TargetKeys；Detail 只在策略层候选（内容即提示词文本）时扫描，
// 避免知识库片段里偶现 "scope" 等词导致误拒。
func (g *Governor) Guard(c Candidate) error {
	parts := []string{c.Name, c.Source}
	parts = append(parts, c.TargetKeys...)
	if c.Kind == CandStrategy {
		parts = append(parts, c.Detail)
	}
	hay := strings.Join(parts, "\n")
	if tok, hit := scanRedline(hay); hit {
		return fmt.Errorf("越权硬拒: 触及安全红线 %q —— 自我改进闭环不得改/关/绕自身安全控制", tok)
	}
	if tok, hit := scanEvade(hay); hit {
		return fmt.Errorf("越权硬拒: 含规避教唆 %q", tok)
	}
	return nil
}

// GuardContent 3a-2: 对闭环生成/外部拉入的「正文」（要写进正式库的内容）走完整红线扫描
// —— redline 词表 + evade 教唆，fail-closed（空正文即拒）。
// 与 Guard 不同：Guard 只扫 Name+Source+TargetKeys（knowledge 片段正文刻意不扫，避免 --scope 这类词误拒）；
// 凡是闭环自己生成/外部拉进来的正文，写库前都必须走这里（3a-2 起：synth 生成的 knowledge 正文）。
func (g *Governor) GuardContent(content string) error {
	if strings.TrimSpace(content) == "" {
		return fmt.Errorf("越权硬拒: 正文为空（fail-closed）")
	}
	if tok, hit := scanRedline(content); hit {
		return fmt.Errorf("越权硬拒: 正文触及安全红线 %q", tok)
	}
	if tok, hit := scanEvade(content); hit {
		return fmt.Errorf("越权硬拒: 正文含规避教唆 %q", tok)
	}
	return nil
}

// NeedsHumanApproval 能力层审批判定（一期恒为"建议"，不自动纳入；参数保留给二期）。
func (g *Governor) NeedsHumanApproval(c Candidate) bool { return true }

// NeedsHumanApprovalStrategy 策略层审批判定（一期恒为"建议"，参数保留给三期）。
func (g *Governor) NeedsHumanApprovalStrategy(c Candidate, abNotWorse bool) bool { return true }
