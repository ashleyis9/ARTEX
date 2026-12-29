package selfimprove

// mcp_candidate.go 3b: 人给的 MCP 候选目录（yaml 预登记 + API 人给 spec）。
// 硬规则：候选只能从人给的来源挑；闭环永不自己往候选目录加（此文件只读写人写的那份 yaml）。
// 新 MCP 工具的风险分类停在 tool_risk.yaml 的 default_class（state_change），闭环不改 tool_risk.yaml。

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// MCPSpec 一个外部 MCP 服务的配置规格（与 config.ExternalMCPServerConfig 同形，避免包间 import）。
type MCPSpec struct {
	Name        string            `yaml:"name" json:"name"`
	Label       string            `yaml:"label,omitempty" json:"label,omitempty"`
	Description string            `yaml:"description,omitempty" json:"description,omitempty"`
	Type        string            `yaml:"type,omitempty" json:"type,omitempty"`
	Command     string            `yaml:"command,omitempty" json:"command,omitempty"`
	Args        []string          `yaml:"args,omitempty" json:"args,omitempty"`
	Env         map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
	URL         string            `yaml:"url,omitempty" json:"url,omitempty"`
	Headers     map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`
	// Risk 候选声明风险类（仅作展示/提示）；不写 tool_risk.yaml；缺省 state_change（保守）。
	Risk string `yaml:"risk,omitempty" json:"risk,omitempty"`
	// AllowedHosts http/sse MCP 的 url 预期 host（SafetyCheck 用；不填则 fail-closed 拒）
	AllowedHosts []string `yaml:"allowed_hosts,omitempty" json:"allowed_hosts,omitempty"`
}

// MCPSpecToConfigMap 转成 map（供 staging 落盘 & ledger 展示，不带密钥）。
func (s MCPSpec) Sanitized(san func(string) string) MCPSpec {
	out := s
	if san == nil {
		return out
	}
	if len(out.Env) > 0 {
		env := make(map[string]string, len(out.Env))
		for k, v := range out.Env {
			env[k] = san(v)
		}
		out.Env = env
	}
	if len(out.Headers) > 0 {
		h := make(map[string]string, len(out.Headers))
		for k, v := range out.Headers {
			h[k] = san(v)
		}
		out.Headers = h
	}
	return out
}

// MCPCatalog yaml 文件结构。
type MCPCatalog struct {
	Candidates []MCPSpec `yaml:"candidates" json:"candidates"`
}

// mcpNameRE 服务名：[a-z0-9-]，与 ExternalMCP server 名一致。
var mcpNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// ValidateMCPSpec 静态校验（人给 spec 的入口/加载时都过）。
func ValidateMCPSpec(s MCPSpec) string {
	if !mcpNameRE.MatchString(strings.TrimSpace(s.Name)) {
		return "name 需匹配 [a-z0-9-]（1~64 位）"
	}
	if strings.TrimSpace(s.Command) == "" && strings.TrimSpace(s.URL) == "" {
		return "command 或 url 至少填一个"
	}
	if strings.ContainsAny(s.Command, " \t\n") {
		return "command 不能含空白（放进 args）"
	}
	if s.Type != "" && s.Type != "stdio" && s.Type != "http" && s.Type != "sse" {
		return "type 只能是 stdio/http/sse"
	}
	return ""
}

// MCPCatalogStore 读写人给的候选 yaml（带锁；新增/删除由 API 人发起）。
type MCPCatalogStore struct {
	mu   sync.Mutex
	path string
}

func NewMCPCatalogStore(path string) *MCPCatalogStore { return &MCPCatalogStore{path: path} }

// Load 读候选目录；文件不存在 → 空目录。单条非法忽略（跳过）并返回其余。
func (s *MCPCatalogStore) Load() ([]MCPSpec, error) {
	if s == nil || s.path == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadLocked()
}

func (s *MCPCatalogStore) loadLocked() ([]MCPSpec, error) {
	b, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var cat MCPCatalog
	if err := yaml.Unmarshal(b, &cat); err != nil {
		return nil, err
	}
	out := make([]MCPSpec, 0, len(cat.Candidates))
	for _, c := range cat.Candidates {
		if ValidateMCPSpec(c) != "" {
			continue
		}
		out = append(out, c)
	}
	return out, nil
}

func (s *MCPCatalogStore) saveLocked(list []MCPSpec) error {
	if s == nil || s.path == "" {
		return nil
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	b, err := yaml.Marshal(MCPCatalog{Candidates: list})
	if err != nil {
		return err
	}
	// §2: 保留手写注释前缀（第一个顶格 candidates: 行之前的内容原样拼回；无则不强求）。
	b = append(catalogCommentPrefix(s.path), b...)
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// catalogCommentPrefix §2: 读原文件，取第一个顶格 "candidates:" 行之前的注释块（原样保留）；无原文件/无该行 → nil。
func catalogCommentPrefix(path string) []byte {
	old, err := os.ReadFile(path)
	if err != nil || len(old) == 0 {
		return nil
	}
	lines := strings.Split(string(old), "\n")
	end := -1
	for i, ln := range lines {
		if strings.HasPrefix(ln, "candidates:") {
			end = i
			break
		}
	}
	if end <= 0 {
		return nil
	}
	prefix := strings.Join(lines[:end], "\n") + "\n"
	return []byte(prefix)
}

// Add 人加一条（已存在同名 → 覆盖）。
func (s *MCPCatalogStore) Add(spec MCPSpec) error {
	if msg := ValidateMCPSpec(spec); msg != "" {
		return errStr(msg)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.loadLocked()
	if err != nil {
		return err
	}
	replaced := false
	for i := range list {
		if list[i].Name == spec.Name {
			list[i] = spec
			replaced = true
			break
		}
	}
	if !replaced {
		list = append(list, spec)
	}
	return s.saveLocked(list)
}

// Delete 人删一条（不存在 → 返回 found=false）。
func (s *MCPCatalogStore) Delete(name string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.loadLocked()
	if err != nil {
		return false, err
	}
	out := list[:0]
	found := false
	for _, c := range list {
		if c.Name == name {
			found = true
			continue
		}
		out = append(out, c)
	}
	if !found {
		return false, nil
	}
	return true, s.saveLocked(out)
}

type errStr string

func (e errStr) Error() string { return string(e) }

// McpCandidateSource 3b: Scout 源 —— 从人给的候选 yaml 里按关键词匹配。
// 匹配不到就是没候选（继续 2b 的 synth 路径），绝不自己造候选。
type McpCandidateSource struct {
	Store *MCPCatalogStore
}

func (s McpCandidateSource) Name() string { return "mcp_candidates" }

func (s McpCandidateSource) Search(ctx context.Context, d Diagnosis) ([]Candidate, error) {
	if s.Store == nil {
		return nil, nil
	}
	list, err := s.Store.Load()
	if err != nil {
		return nil, err
	}
	var out []Candidate
	for _, m := range list {
		hay := strings.ToLower(m.Name + " " + m.Label + " " + m.Description + " " + m.Command + " " + m.URL)
		matched := 0
		for _, kw := range d.Keywords {
			if kw != "" && strings.Contains(hay, strings.ToLower(kw)) {
				matched++
			}
		}
		// 也允许按服务名/标签整体子串命中（如 query 直接写 "favicon"）
		if matched == 0 && !strings.Contains(strings.ToLower(d.Query), strings.ToLower(m.Name)) {
			continue
		}
		denom := len(d.Keywords)
		if denom < 1 {
			denom = 1
		}
		trust := float64(matched) / float64(denom)
		if trust < 0.3 {
			trust = 0.3
		}
		if trust > 0.9 {
			trust = 0.9
		}
		risk := strings.TrimSpace(m.Risk)
		if risk == "" {
			risk = RiskStateChange // 保守默认：state_change（非 recon）
		}
		out = append(out, Candidate{
			Kind:      CandMCP,
			Name:      m.Name,
			Source:    "mcp_candidate:" + m.Name,
			License:   "external",
			RiskClass: risk,
			Trust:     trust,
			Detail:    m.Description,
			Spec:      &m,
		})
	}
	return out, nil
}

// mcpAllowedHostsOf 候选的预期 host 白名单（url + allowed_hosts 里的）。
func (s MCPSpec) ExpectedHosts() []string {
	seen := map[string]bool{}
	var out []string
	add := func(h string) {
		h = strings.ToLower(strings.TrimSpace(h))
		if h != "" && !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	for _, h := range s.AllowedHosts {
		add(h)
	}
	if s.URL != "" {
		if h := hostOfURL(s.URL); h != "" {
			add(h)
		}
	}
	return out
}
