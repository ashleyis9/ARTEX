package selfimprove

// external.go 7c: 外部查找源（MCP registry / 通用网搜）—— 只 suggest，不进提案/不写库/不计 coverage。
// 硬门槛：
//   - 默认关（env CS2K_SELFIMPROVE_EXTERNAL=1 才发外网）；只 GET；5s；≤256KB；关重定向；Proxy=nil。
//   - 🔴 SSRF 私网封堵：解析 host→IP，逐个拒私网/环回/链路本地/保留段；解析不出/命中→不发；
//     DialContext 固定已校验 IP（防 DNS rebinding）。
//   - 出站 query：keywords(≤8) + logsan + StripHostTokens + 截 200 + QueryEscape。
//   - 外部返回 title/snippet 是**不可信文本**：logs an + 截断 ≤300；**永不回流 agent**（只进 Advice+ledger）。
//   - 每 gap 每源 1 次 + 10min 缓存 + 整体出站速率闸（6 次/分钟）。

import (
	"context"
	"encoding/json"
	"os"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	externalMaxPerMinute = 6
	externalCacheTTL     = 10 * time.Minute
	externalMaxBody      = 256 << 10
	externalQueryCap     = 200
	externalSnippetCap   = 300
)

// ExternalKind 7c: 外部源类型。
type ExternalKind string

const (
	ExtMCPRegistry ExternalKind = "mcp_registry"
	ExtWeb         ExternalKind = "web"
)

// ExternalSourceConfig 7c: 一个外部源配置（yaml / app.go 注入）。
type ExternalSourceConfig struct {
	Kind         ExternalKind `yaml:"kind" json:"kind"` // mcp_registry | web
	Name         string       `yaml:"name" json:"name"` // 例：mcp_registry / searxng / bing
	URLTemplate  string       `yaml:"url_template" json:"url_template"` // 含 {query}
	APIKeyEnv    string       `yaml:"api_key_env" json:"api_key_env"`
	MaxResults   int          `yaml:"max_results" json:"max_results"`
	TimeoutSec   int          `yaml:"timeout_seconds" json:"timeout_seconds"`
	Hosts        []string     `yaml:"hosts" json:"hosts"` // 固定 host 白名单（含 endpoint host）
}

// ExternalSourcesConfig 7c: yaml 顶层。
type ExternalSourcesConfig struct {
	Enabled  bool                   `yaml:"enabled" json:"enabled"`
	Sources  []ExternalSourceConfig `yaml:"sources" json:"sources"`
	RatePerMin int                  `yaml:"rate_per_min" json:"rate_per_min"`
}

// IsPublicIP 7c: 非私网/环回/链路本地/保留段 → true（SSRF 封堵）。
func IsPublicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() || ip.IsMulticast() {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		// 100.64.0.0/10 (CGNAT) / 0.0.0.0/8 / 240.0.0.0/4
		if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
			return false
		}
		if v4[0] == 0 || v4[0] >= 240 {
			return false
		}
		return true
	}
	// IPv6：fc00::/7、fe80::/10 已被 IsPrivate/IsLinkLocalUnicast 覆盖；额外拒 ::ffff:内网 (To4 已处理) 与文档段 2001:db8::/32
	if ip[0] == 0x20 && ip[1] == 0x01 && ip[2] == 0x0d && ip[3] == 0xb8 {
		return false
	}
	return true
}

// hostAllowed 7c: host 精确在白名单（小写）。
func hostAllowed(host string, hosts []string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	for _, w := range hosts {
		if strings.ToLower(strings.TrimSpace(w)) == h {
			return true
		}
	}
	return false
}

// SafeGet 7c: 带 SSRF 私网封堵的 GET。
//   - host 必须在 hosts 白名单；
//   - 解析 host → IP，逐个 IsPublicIP（任一命中私网 → 不发）；
//   - DialContext 固定已校验 IP（防 DNS rebinding）；Proxy=nil；CheckRedirect=stop；5s；≤256KB。
func SafeGet(ctx context.Context, rawURL string, hosts []string, timeout time.Duration) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("url 解析失败: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("scheme 只允许 http/https: %q", u.Scheme)
	}
	host := u.Hostname()
	if host == "" {
		return nil, fmt.Errorf("url 缺 host")
	}
	if !hostAllowed(host, hosts) {
		return nil, fmt.Errorf("host 不在白名单: %s", host)
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	// 解析 host → IP（用 ctx 限时）
	rctx, rcancel := context.WithTimeout(ctx, timeout)
	defer rcancel()
	addrs, err := net.DefaultResolver.LookupIPAddr(rctx, host)
	if err != nil || len(addrs) == 0 {
		return nil, fmt.Errorf("解析 host 失败: %v", err)
	}
	for _, a := range addrs {
		if !IsPublicIP(a.IP) {
			return nil, fmt.Errorf("host 解析到私网/保留地址: %s -> %s", host, a.IP.String())
		}
	}
	pinned := addrs[0].IP
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	dialer := &net.Dialer{Timeout: timeout}
	tr := &http.Transport{
		Proxy: nil, // 不走任何 localhost 代理
		DialContext: func(dctx context.Context, network, addr string) (net.Conn, error) {
			// 固定已校验 IP；port 用 url 的 port
			return dialer.DialContext(dctx, network, net.JoinHostPort(pinned.String(), port))
		},
	}
	client := &http.Client{
		Timeout:   timeout,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse // 关重定向
		},
	}
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "cs2k-selfimprove/1")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, fmt.Errorf("收到重定向（已关闭跟随）: %d -> %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("http %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, externalMaxBody+1))
	if err != nil {
		return nil, err
	}
	if len(b) > externalMaxBody {
		b = b[:externalMaxBody]
	}
	return b, nil
}

// buildExternalQuery 7c: 出站 query = keywords(≤8) → logsan → StripHostTokens → 截 200。
func buildExternalQuery(d Diagnosis, san func(string) string) string {
	kws := d.Keywords
	if len(kws) > 8 {
		kws = kws[:8]
	}
	q := strings.Join(kws, " ")
	q = strings.TrimSpace(q)
	if q == "" {
		q = strings.TrimSpace(d.Query)
	}
	if san != nil {
		q = san(q)
	}
	q = StripHostTokens(q)
	q = strings.ReplaceAll(strings.ReplaceAll(q, "\n", " "), "\r", " ")
	if len([]rune(q)) > externalQueryCap {
		q = string([]rune(q)[:externalQueryCap])
	}
	return q
}

// sanitizeExternalText 7c: 外部不可信文本 → logsan + 截断 ≤300。
func sanitizeExternalText(s string, san func(string) string) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\n", " "), "\r", " "))
	if san != nil {
		s = san(s)
	}
	if len([]rune(s)) > externalSnippetCap {
		s = string([]rune(s)[:externalSnippetCap])
	}
	return s
}

// externalSource 7c: 一个外部 Source 实现（既满足 Source 接口）。
type externalSource struct {
	cfg ExternalSourceConfig
	san func(string) string
}

func (e externalSource) Name() string {
	if e.cfg.Name != "" {
		return "external:" + e.cfg.Name
	}
	return "external:" + string(e.cfg.Kind)
}

// Search 7c: 查外部源 → []Candidate(CandExternal)；失败返回 err（Scout/manager 走 onErr 不阻断）。
func (e externalSource) Search(ctx context.Context, d Diagnosis) ([]Candidate, error) {
	q := buildExternalQuery(d, e.san)
	if q == "" {
		return nil, nil
	}
	if e.cfg.URLTemplate == "" {
		return nil, nil
	}
	rawURL := strings.ReplaceAll(e.cfg.URLTemplate, "{query}", url.QueryEscape(q))
	timeout := time.Duration(e.cfg.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	body, err := SafeGet(ctx, rawURL, e.cfg.Hosts, timeout)
	if err != nil {
		return nil, err
	}
	maxN := e.cfg.MaxResults
	if maxN <= 0 {
		maxN = 5
	}
	switch e.cfg.Kind {
	case ExtMCPRegistry:
		return parseMCPRegistry(body, maxN, e.san, e.Name()), nil
	case ExtWeb:
		return parseWebResults(body, maxN, e.san, e.Name()), nil
	default:
		return parseWebResults(body, maxN, e.san, e.Name()), nil
	}
}

// parseMCPRegistry 7c: MCP registry JSON → 候选（name/description）。
func parseMCPRegistry(body []byte, maxN int, san func(string) string, src string) []Candidate {
	var resp struct {
		Servers []struct {
			Server struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Version     string `json:"version"`
			} `json:"server"`
		} `json:"servers"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil
	}
	var out []Candidate
	for _, s := range resp.Servers {
		if len(out) >= maxN {
			break
		}
		if strings.TrimSpace(s.Server.Name) == "" {
			continue
		}
		out = append(out, Candidate{
			Kind: CandExternal, Name: sanitizeExternalText(s.Server.Name, san),
			Source: src, License: "external", RiskClass: RiskStateChange, Trust: 0.6,
			Detail: sanitizeExternalText(s.Server.Description, san),
		})
	}
	return out
}

// parseWebResults 7c: 通用网搜 JSON（SearXNG: results[{title,url,content}]；也容忍 [{title,url,snippet}]）。
func parseWebResults(body []byte, maxN int, san func(string) string, src string) []Candidate {
	var raw struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
			Snippet string `json:"snippet"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil
	}
	var out []Candidate
	for _, r := range raw.Results {
		if len(out) >= maxN {
			break
		}
		if strings.TrimSpace(r.Title) == "" {
			continue
		}
		sn := r.Content
		if sn == "" {
			sn = r.Snippet
		}
		out = append(out, Candidate{
			Kind: CandExternal, Name: sanitizeExternalText(r.Title, san),
			Source: src, License: "external", RiskClass: RiskStateChange, Trust: 0.5,
			Detail: sanitizeExternalText(sn, san),
		})
	}
	return out
}

// externalState 7c: 全局速率闸 + 10min 缓存（按 query hash）。
type externalState struct {
	mu      sync.Mutex
	times   []time.Time
	cache   map[string]time.Time
	rateMax int
}

func newExternalState(rateMax int) *externalState {
	if rateMax <= 0 {
		rateMax = externalMaxPerMinute
	}
	return &externalState{cache: map[string]time.Time{}, rateMax: rateMax}
}

func (e *externalState) allow(now time.Time) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	cut := now.Add(-time.Minute)
	keep := e.times[:0]
	for _, t := range e.times {
		if t.After(cut) {
			keep = append(keep, t)
		}
	}
	e.times = keep
	if len(e.times) >= e.rateMax {
		return false
	}
	e.times = append(e.times, now)
	return true
}

func (e *externalState) seen(q string, now time.Time) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	t, ok := e.cache[q]
	if ok && now.Sub(t) < externalCacheTTL {
		return true
	}
	return false
}

func (e *externalState) mark(q string, now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.cache) > 256 {
		e.cache = map[string]time.Time{}
	}
	e.cache[q] = now
}

// searchExternal 7c: manager 侧调用（仅 !covered 时）：每源 1 次、10min 缓存、全局速率闸。
func (m *Manager) searchExternal(ctx context.Context, gap CapabilityGap, diag Diagnosis) []Candidate {
	if m == nil || len(m.opt.External) == 0 {
		return nil
	}
	if m.extState == nil {
		m.extState = newExternalState(externalMaxPerMinute)
	}
	q := buildExternalQuery(diag, m.opt.San)
	if q == "" {
		return nil
	}
	now := time.Now()
	if m.extState.seen(q, now) {
		return nil
	}
	var out []Candidate
	anyAttempt := false
	for _, src := range m.opt.External {
		if src == nil {
			continue
		}
		if !m.extState.allow(now) {
			m.opt.Ledger.append(Record{Kind: RecExternal, GapID: gap.ID, TaskID: gap.TaskID,
				Message: "外部源被整体速率闸限流（" + src.Name() + "），不查"})
			break
		}
		anyAttempt = true
		cands, err := src.Search(ctx, diag)
		if err != nil {
			m.opt.Ledger.append(Record{Kind: RecExternal, GapID: gap.ID, TaskID: gap.TaskID,
				Message: "外部源失败（不阻断）: " + src.Name() + ": " + err.Error()})
			continue
		}
		out = append(out, cands...)
	}
	if anyAttempt {
		m.extState.mark(q, now)
	}
	return out
}

// extSnippetCapRE（保留以便将来扩展；当前未用）
var _ = regexp.MustCompile

// ─────────────── 7c: 构造 & 配置加载 ───────────────

// NewExternalSources 7c: 按配置构造外部 Source 列表（只保留 enabled 的；未配 URLTemplate 的跳过）。
// app.go 在 env CS2K_SELFIMPROVE_EXTERNAL=1 时才调用并注入 Options.External（默认关）。
func NewExternalSources(cfg ExternalSourcesConfig, san func(string) string) []Source {
	var out []Source
	for _, sc := range cfg.Sources {
		if strings.TrimSpace(sc.URLTemplate) == "" || len(sc.Hosts) == 0 {
			continue
		}
		out = append(out, externalSource{cfg: sc, san: san})
	}
	return out
}

// ExternalEnabled 7c: 出口总开关（env CS2K_SELFIMPROVE_EXTERNAL=1）。
func ExternalEnabled() bool {
	return strings.TrimSpace(os.Getenv("CS2K_SELFIMPROVE_EXTERNAL")) == "1"
}

// LoadExternalSourcesConfig 7c: 读 enhanced/config/selfimprove_sources.yaml（不存在 → 空配置）。
func LoadExternalSourcesConfig(path string) ExternalSourcesConfig {
	var cfg ExternalSourcesConfig
	b, err := os.ReadFile(path)
	if err != nil {
		return cfg
	}
	_ = yaml.Unmarshal(b, &cfg)
	return cfg
}
