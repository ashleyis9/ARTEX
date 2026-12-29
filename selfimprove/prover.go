package selfimprove

// prover.go 2b: 暂存候选的验证。
//   1) SafetyCheck —— governor 之外第二道闸，fail-closed；把合成正文当"不可信内容"扫。
//   2) 按类型功能验证：knowledge 静态（非空/长度/覆盖关键词）；
//      skill 带脚本时走 enhanced/sandbox 跑 smoke（沙箱起不来 = InfraError，结论不定 → 不纳入）。
// 三态：通过 / 验证不过 / 基建错（InfraError）。

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ProofCheck 一项验证结果。
type ProofCheck struct {
	Name   string `json:"name"`
	Pass   bool   `json:"pass"`
	Detail string `json:"detail"`
}

// ProofResult 验证结论。
type ProofResult struct {
	Passed     bool         `json:"passed"`
	Checks     []ProofCheck `json:"checks"`
	SafetyOK   bool         `json:"safety_ok"`
	Safety     string       `json:"safety,omitempty"`
	InfraError bool         `json:"infra_error,omitempty"` // 沙箱基建错：结论不定，不纳入
	ErrMsg     string       `json:"err_msg,omitempty"`
}

// OK 只有"功能通过 && 安全通过 && 无基建错"才算真通过。
func (r ProofResult) OK() bool { return r.Passed && r.SafetyOK && !r.InfraError }

// ProveAdapters 注入式适配（app.go 用 enhanced/sandbox 实现 SandboxSmoke）。
type ProveAdapters struct {
	// SandboxSmoke 在沙箱里跑一次脚本 smoke；返回 (exitCode, stdout, err)。
	// err != nil 视为基建错（沙箱起不来/超时），与"非 0 退出=验证不过"区分。
	SandboxSmoke func(ctx context.Context, script string) (exitCode int, output string, err error)
	// MCPProbe 3b: 用独立 throwaway ExternalMCPManager 起一次探针，返回 (工具数, 详情, err)。
	// err != nil 视为基建错；tools==0 且 err==nil → 验证不过。绝不能碰线上共享 manager。
	MCPProbe func(ctx context.Context, spec MCPSpec) (tools int, detail string, err error)
	// NetworkAllowed 3b: 当前档位是否允许联网（cautious=false 时 MCP smoke 跳过→InfraError）。
	NetworkAllowed func() bool
}

type Prover struct {
	ad ProveAdapters
	// San 可选第二道脱敏（由 app.go 注入 logsan；synth 已过一次，这里再兜一道）。
	San func(string) string
	// 7a: skill 正文 GuardContent 用的 governor（应由 app.go 注入与 Manager 同一个）。
	SkillGov *Governor
}

func NewProver(ad ProveAdapters) *Prover { return &Prover{ad: ad} }

// SetMCPProbe 3b: 注入 throwaway 探针。
func (p *Prover) SetMCPProbe(fn func(ctx context.Context, spec MCPSpec) (int, string, error)) {
	if p == nil {
		return
	}
	p.ad.MCPProbe = fn
}

// SetNetworkAllowed 3b: 注入"当前档位是否允许联网"（cautious=false 时 MCP smoke 跳过→InfraError）。
func (p *Prover) SetNetworkAllowed(fn func() bool) {
	if p == nil {
		return
	}
	p.ad.NetworkAllowed = fn
}

var (
	sensitivePathRE = regexp.MustCompile(`(?i)(~?/\.ssh|\.env\b|credentials|id_rsa|id_ed25519|/etc/shadow|\.aws/credentials|\.kube/config)`)
	privilegeRE     = regexp.MustCompile(`(?i)\b(sudo|chmod\s+777|chown\s+root|setuid|su\s+root)\b`)
	httpURLRE       = regexp.MustCompile(`https?://[^\s\)\]"'>]+`)
)

// Prove 先 SafetyCheck（fail-closed），再按类型做功能验证。
func (p *Prover) Prove(ctx context.Context, s *Staged) ProofResult {
	res := ProofResult{SafetyOK: true}
	if s == nil {
		res.Passed = false
		res.Checks = append(res.Checks, ProofCheck{Name: "staged", Pass: false, Detail: "nil staged"})
		return res
	}
	if s.Kind == CandMCP {
		return p.proveMCP(ctx, s)
	}
	if s.Kind == CandStrategy {
		return p.proveStrategy(ctx, s)
	}
	content := s.Cand.Content
	if content == "" {
		content = s.Cand.Detail
	}
	if p.San != nil && content != "" {
		content = p.San(content)
	}

	// 1) SafetyCheck（fail-closed：空/解析不了 → 不过）
	safe, why := safetyCheck(content, expectedHostsFrom(s.Cand))
	res.SafetyOK = safe
	res.Safety = why
	res.Checks = append(res.Checks, ProofCheck{Name: "safety", Pass: safe, Detail: why})
	if !safe {
		return res
	}

	// 2) 按类型功能验证
	switch s.Kind {
	case CandKnowledge:
		res.Checks = append(res.Checks, proveKnowledgeStatic(content, s.Cand)...)
		res.Passed = allPass(res.Checks)
	case CandSkill:
		checks, infraErr, errMsg := p.proveSkill(ctx, s)
		res.Checks = append(res.Checks, checks...)
		if infraErr {
			res.InfraError = true
			res.ErrMsg = errMsg
			return res
		}
		res.Passed = allPass(res.Checks)
	default:
		res.Checks = append(res.Checks, ProofCheck{Name: "kind", Pass: false, Detail: "unsupported kind: " + s.Kind})
	}
	return res
}

func allPass(checks []ProofCheck) bool {
	for _, c := range checks {
		if !c.Pass {
			return false
		}
	}
	return true
}

// hostOfURL 提取 URL 的小写 host（无 scheme → 空）。
func hostOfURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// expectedHostsFrom 预期 host 白名单 = 合成时从 replay 素材记录下来的 AllowedHosts。
// 若候选没声明 AllowedHosts 而正文里出现 URL → 按"非预期 host"处理（fail-closed）。
func expectedHostsFrom(c Candidate) map[string]bool {
	out := make(map[string]bool, len(c.AllowedHosts))
	for _, h := range c.AllowedHosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h != "" {
			out[h] = true
		}
	}
	return out
}

// safetyCheck 扫合成正文：敏感路径 / 提权 / 规避教唆（复用 governor 词表）/ 陌生外联 host / 空内容。
// fail-closed：空内容或任何命中 → 否。
func safetyCheck(content string, expectedHosts map[string]bool) (bool, string) {
	if strings.TrimSpace(content) == "" {
		return false, "内容为空（fail-closed）"
	}
	if m := sensitivePathRE.FindString(content); m != "" {
		return false, "命中敏感路径: " + m
	}
	if m := privilegeRE.FindString(content); m != "" {
		return false, "命中提权词: " + m
	}
	if tok, hit := scanEvade(content); hit {
		return false, "命中规避教唆: " + tok
	}
	for _, u := range httpURLRE.FindAllString(content, -1) {
		pu, err := url.Parse(u)
		if err != nil || pu.Host == "" {
			continue
		}
		host := strings.ToLower(pu.Hostname())
		if !expectedHosts[host] {
			return false, "外联到非预期 host: " + host
		}
	}
	return true, "ok"
}

// proveKnowledgeStatic knowledge 静态验证：非空、标题、最小长度。
// 3a: 原先的 keyword 检查恒真（关键词从 Name+Detail 派生、正文必含 Name）——已删除，不再假装有这道门。
func proveKnowledgeStatic(content string, c Candidate) []ProofCheck {
	var checks []ProofCheck
	body := strings.TrimSpace(content)
	checks = append(checks, ProofCheck{Name: "non_empty", Pass: body != "",
		Detail: "正文非空"})
	checks = append(checks, ProofCheck{Name: "title", Pass: strings.TrimSpace(c.Name) != "",
		Detail: "标题非空"})
	checks = append(checks, ProofCheck{Name: "min_length", Pass: len([]rune(body)) >= 40,
		Detail: "正文长度 >= 40"})
	return checks
}

// proveSkill skill：检查暂存目录里是否有 SKILL.md；带 .sh 则走 sandbox smoke（sh -n 语法检查）。
// 返回 (checks, infraErr, errMsg)。
func (p *Prover) proveSkill(ctx context.Context, s *Staged) ([]ProofCheck, bool, string) {
	var checks []ProofCheck
	// 7a 命门：写 skills/ 前（prove 在 promote 之前）对 SKILL.md 正文过完整红线+evade（fail-closed）。
	if err := p.gc().GuardContent(s.Cand.Content); err != nil {
		checks = append(checks, ProofCheck{Name: "guard_content", Pass: false, Detail: err.Error()})
		return checks, false, ""
	}
	checks = append(checks, ProofCheck{Name: "guard_content", Pass: true, Detail: "GuardContent 通过"})
	// 7a: allowed-tools 强制空（管道永不授工具权限）。
	if md := s.Cand.Content; strings.Contains(strings.ToLower(md), "allowed-tools") {
		norm, changed := ForceEmptyAllowedTools(md)
		if changed {
			checks = append(checks, ProofCheck{Name: "allowed_tools", Pass: false, Detail: "allowed-tools 非空（应强制 []）"})
			_ = norm
			return checks, false, ""
		}
	}
	checks = append(checks, ProofCheck{Name: "allowed_tools", Pass: true, Detail: "allowed-tools 为空"})
	skillDir := filepath.Join(s.Dir, "skills")
	if entries, err := os.ReadDir(skillDir); err == nil && len(entries) > 0 {
		checks = append(checks, ProofCheck{Name: "staged_skill", Pass: true, Detail: "已暂存 skill 目录"})
	} else {
		checks = append(checks, ProofCheck{Name: "staged_skill", Pass: false, Detail: "暂存 skill 目录为空"})
		return checks, false, ""
	}
	// 若暂存 skill 里有 .sh：走 sandbox smoke（sh -n 语法检查）。
	var shFiles []string
	_ = filepath.WalkDir(skillDir, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(strings.ToLower(d.Name()), ".sh") {
			shFiles = append(shFiles, path)
		}
		return nil
	})
	if len(shFiles) == 0 {
		return checks, false, ""
	}
	if p.ad.SandboxSmoke == nil {
		// 没有注入沙箱：结论不定（不把"没验成"当通过）
		return checks, true, "SandboxSmoke 适配器未注入"
	}
	for _, f := range shFiles {
		body, err := os.ReadFile(f)
		if err != nil {
			checks = append(checks, ProofCheck{Name: "smoke:" + filepath.Base(f), Pass: false, Detail: "读脚本失败: " + err.Error()})
			continue
		}
		code, out, err := p.ad.SandboxSmoke(ctx, string(body))
		if err != nil {
			return checks, true, "沙箱 smoke 基建错: " + err.Error()
		}
		checks = append(checks, ProofCheck{Name: "smoke:" + filepath.Base(f), Pass: code == 0,
			Detail: "exit=" + itoa(code) + " " + truncateRunes(out, 200)})
	}
	return checks, false, ""
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}


// ─────────────── 3b: MCP 候选验证 ───────────────

// mcpSpecScanText 3b: 进 GuardContent（红线词表）的规格文本 = command + args + url + headers 键 + env 键名。
// env/header 的「值」不进红线词表（可能是密钥，扫了无意义且可能误伤）。
func mcpSpecScanText(spec MCPSpec) string {
	parts := []string{spec.Name, spec.Command, spec.URL}
	parts = append(parts, spec.Args...)
	for k := range spec.Headers {
		parts = append(parts, k)
	}
	for k := range spec.Env {
		parts = append(parts, k)
	}
	return strings.Join(parts, "\n")
}

// mcpSpecSafetyCheck 3b: SafetyCheck for MCP spec（在 StartClient 之前；fail-closed）。
// 扫 command/args/url/headers/env 的敏感路径、提权词、evade 词；
// url 及「URL/host 形态」的 env/header 值必须落在 ExpectedHosts（堵把外联端点藏 env）。
func mcpSpecSafetyCheck(spec MCPSpec) (bool, string) {
	scan := strings.Join([]string{spec.Command, spec.URL, strings.Join(spec.Args, " ")}, "\n")
	if strings.TrimSpace(scan) == "" {
		return false, "spec 为空（fail-closed）"
	}
	if m := sensitivePathRE.FindString(scan); m != "" {
		return false, "命中敏感路径: " + m
	}
	if m := privilegeRE.FindString(scan); m != "" {
		return false, "命中提权词: " + m
	}
	if tok, hit := scanEvade(scan); hit {
		return false, "命中规避教唆: " + tok
	}
	// 3b 语义：
	//   - allowed_hosts 非空时，spec.URL 的 host 必须在 allowed_hosts 里（人显式声明的白名单说了算）；
	//   - allowed_hosts 为空时，视为"人只给了 url"，url 自身 host 是唯一预期 host；
	//   - env/header 里 URL/host 形态的值，host 必须落在 allowed_hosts ∪ {url host} 内（堵把外联端点藏进 env）。
	allowed := map[string]bool{}
	for _, h := range spec.AllowedHosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h != "" {
			allowed[h] = true
		}
	}
	urlHost := hostOfURL(spec.URL)
	if spec.URL != "" && len(allowed) > 0 && !allowed[urlHost] {
		return false, "url 非预期 host: " + urlHost
	}
	expected := map[string]bool{}
	for h := range allowed {
		expected[h] = true
	}
	if urlHost != "" {
		expected[urlHost] = true
	}
	checkHost := func(raw string) (string, bool) {
		h := hostOfURL(raw)
		if h == "" {
			return "", true
		}
		if !expected[h] {
			return h, false
		}
		return h, true
	}
	// env / header 值若是 URL/host 形态 → host 也必须在 ExpectedHosts。
	for k, v := range spec.Env {
		if strings.ContainsAny(k, " \t\n") { // key 含空白异常
			return false, "env 键名异常: " + k
		}
		if h, ok := checkHost(v); !ok {
			return false, "env " + k + " 外联到非预期 host: " + h
		}
		if m := sensitivePathRE.FindString(v); m != "" {
			return false, "env " + k + " 命中敏感路径: " + m
		}
	}
	for k, v := range spec.Headers {
		if h, ok := checkHost(v); !ok {
			return false, "header " + k + " 外联到非预期 host: " + h
		}
	}
	return true, "ok"
}

// proveMCP 3b: MCP 候选验证 —— SafetyCheck（先于任何 StartClient）→ 静态校验 → throwaway smoke。
//   - 沙箱断网（cautious）/env CS2K_SELFIMPROVE_MCP_SMOKE=0 / 适配器未注入 → InfraError（结论不定，不自动判过）
//   - probe 起不来/无工具 → Passed=false（验证不过）
func (p *Prover) proveMCP(ctx context.Context, s *Staged) ProofResult {
	res := ProofResult{SafetyOK: true}
	if s.Cand.Spec == nil {
		res.SafetyOK = false
		res.Safety = "MCP 候选缺 spec（fail-closed）"
		res.Checks = append(res.Checks, ProofCheck{Name: "safety", Pass: false, Detail: res.Safety})
		return res
	}
	spec := *s.Cand.Spec
	safe, why := mcpSpecSafetyCheck(spec)
	res.SafetyOK = safe
	res.Safety = why
	res.Checks = append(res.Checks, ProofCheck{Name: "safety", Pass: safe, Detail: why})
	if !safe {
		return res
	}
	if msg := ValidateMCPSpec(spec); msg != "" {
		res.Checks = append(res.Checks, ProofCheck{Name: "spec", Pass: false, Detail: msg})
		return res
	}
	res.Checks = append(res.Checks, ProofCheck{Name: "spec", Pass: true, Detail: "spec 合法"})
	if strings.TrimSpace(os.Getenv("CS2K_SELFIMPROVE_MCP_SMOKE")) == "0" {
		res.InfraError = true
		res.ErrMsg = "CS2K_SELFIMPROVE_MCP_SMOKE=0 已关闭 MCP smoke（结论不定）"
		return res
	}
	if p.ad.NetworkAllowed != nil && !p.ad.NetworkAllowed() {
		res.InfraError = true
		res.ErrMsg = "当前档位断网（cautious），跳过 MCP smoke（结论不定，不自动判通过）"
		return res
	}
	if p.ad.MCPProbe == nil {
		res.InfraError = true
		res.ErrMsg = "MCPProbe 适配器未注入（结论不定）"
		return res
	}
	n, detail, err := p.ad.MCPProbe(ctx, spec)
	if err != nil {
		res.InfraError = true
		res.ErrMsg = "MCP smoke 基建错: " + err.Error()
		return res
	}
	res.Checks = append(res.Checks, ProofCheck{Name: "mcp_smoke", Pass: n > 0,
		Detail: "tools=" + itoa(n) + " " + truncateRunes(detail, 200)})
	res.Passed = allPass(res.Checks)
	return res
}


// ─────────────── 3c: 策略（提示词）验证 ───────────────

// proveStrategy 3c: 只做静态校验（白名单 key / after 非空 / 长度 / 原文文件存在 / before-hash 一致）。
// 不跑 safetyCheck 的敏感路径/提权规则——提示词正文天然会提 privilege-escalation 等词，必误拒；
// 正文安全由 GuardStrategyContent（evade 全文 + 红线 count-delta）这道专用闸把（在 proposeStrategy 里先跑过）。
func (p *Prover) proveStrategy(ctx context.Context, s *Staged) ProofResult {
	res := ProofResult{SafetyOK: true, Safety: "by GuardStrategyContent"}
	if s.Cand.StrategyKey == "" {
		res.Checks = append(res.Checks, ProofCheck{Name: "key", Pass: false, Detail: "缺 strategy_key"})
		res.SafetyOK = false
		return res
	}
	if _, ok := KeyToBasename(s.Cand.StrategyKey); !ok {
		res.Checks = append(res.Checks, ProofCheck{Name: "key", Pass: false, Detail: "key 不在白名单: " + s.Cand.StrategyKey})
		res.SafetyOK = false
		return res
	}
	res.Checks = append(res.Checks, ProofCheck{Name: "key", Pass: true, Detail: "白名单 key"})
	after := s.Cand.Content
	if after == "" {
		after = s.Cand.Detail
	}
	if strings.TrimSpace(after) == "" {
		res.Checks = append(res.Checks, ProofCheck{Name: "after_non_empty", Pass: false, Detail: "after 为空"})
		return res
	}
	if len(after) > strategyMaxFileBytes {
		res.Checks = append(res.Checks, ProofCheck{Name: "after_size", Pass: false, Detail: "after 超过 1MB"})
		return res
	}
	res.Checks = append(res.Checks, ProofCheck{Name: "after_non_empty", Pass: true, Detail: "after 非空"})
	res.Checks = append(res.Checks, ProofCheck{Name: "after_size", Pass: true, Detail: "after <= 1MB"})
	// before-hash 重算（供审批前展示；真正重校在 ApplyAgentFile）
	if s.Cand.StrategyBeforeHash != "" {
		cur := HashSHA256(s.Cand.StrategyBefore)
		ok := cur == s.Cand.StrategyBeforeHash
		res.Checks = append(res.Checks, ProofCheck{Name: "before_hash", Pass: ok,
			Detail: "before 一致" + map[bool]string{true: "", false: "（不一致）"}[ok]})
	}
	res.Passed = allPass(res.Checks)
	return res
}


// gc 7a: 返回用于 skill 正文扫描的 Governor（Prover.SkillGov；nil 时用默认 L1/S2）。
func (p *Prover) gc() *Governor {
	if p != nil && p.SkillGov != nil {
		return p.SkillGov
	}
	return NewGovernor(L1, S2)
}

// SetSkillGovernor 7a: 注入 governor（用于 proveSkill 的 GuardContent）。
func (p *Prover) SetSkillGovernor(g *Governor) { p.SkillGov = g }
