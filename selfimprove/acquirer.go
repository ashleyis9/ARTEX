package selfimprove

// acquirer.go 2b: 候选进暂存区（不激活）。knowledge 写暂存 md；skill 走 skillpackage 暂存目录。

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Staged 一个已进暂存区、尚未激活的候选。
type Staged struct {
	ID     string
	GapID  string
	Kind   string
	Name   string
	Dir    string // 暂存目录（Discard 时整目录删）
	Cand   Candidate
}

// StagingAdapters 注入式适配（app.go 用真实 skillpackage 实现 StageSkill）。
type StagingAdapters struct {
	// StageSkill 由 app.go 注入：skillpackage.PlanImport → WriteCandidate(stagingSkillsRoot, cand, false)。
	// 返回暂存目录路径（供 Discard 与 Prover 用）。
	StageSkill func(ctx context.Context, dir string, c Candidate) error
}

type Acquirer struct {
	root string // data/selfimprove/staging
	ad   StagingAdapters
	san  func(string) string // 3b: env/header 值落盘前脱敏（logs an）
}

func NewAcquirer(stagingRoot string, ad StagingAdapters) *Acquirer {
	return &Acquirer{root: stagingRoot, ad: ad}
}

// SetSanitizer 3b: 注入脱敏函数（app.go 用 logsan）。
func (a *Acquirer) SetSanitizer(fn func(string) string) { a.san = fn }

// Stage 把候选写入暂存区（<root>/<gapID>/）。不碰正式库/skills。
func (a *Acquirer) Stage(ctx context.Context, gapID string, c Candidate) (*Staged, error) {
	if a == nil || a.root == "" {
		return nil, fmt.Errorf("acquirer 未配置暂存目录")
	}
	if gapID == "" {
		return nil, fmt.Errorf("gapID 必填")
	}
	dir := filepath.Join(a.root, gapID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	st := &Staged{ID: gapID, GapID: gapID, Kind: c.Kind, Name: c.Name, Dir: dir, Cand: c}
	switch c.Kind {
	case CandKnowledge:
		body := c.Content
		if body == "" {
			body = c.Detail
		}
		if err := os.WriteFile(filepath.Join(dir, "knowledge.md"), []byte(body), 0o600); err != nil {
			_ = os.RemoveAll(dir)
			return nil, err
		}
	case CandSkill:
		if a.ad.StageSkill == nil {
			_ = os.RemoveAll(dir)
			return nil, fmt.Errorf("StageSkill 适配器未注入")
		}
		skillsRoot := filepath.Join(dir, "skills")
		if err := a.ad.StageSkill(ctx, skillsRoot, c); err != nil {
			_ = os.RemoveAll(dir)
			return nil, err
		}
	case CandMCP:
		// 3b: 把 spec 落到暂存目录（mcp.json）；不碰 ExternalMCPManager（Stage 不连进程）。
		if c.Spec == nil {
			_ = os.RemoveAll(dir)
			return nil, fmt.Errorf("MCP 候选缺 spec")
		}
		spec := *c.Spec
		if a.san != nil {
			spec = spec.Sanitized(a.san) // 3b: env/header 值脱敏后才落盘/展露
		}
		b, err := json.MarshalIndent(spec, "", "  ")
		if err != nil {
			_ = os.RemoveAll(dir)
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dir, "mcp.json"), b, 0o600); err != nil {
			_ = os.RemoveAll(dir)
			return nil, err
		}
	case CandStrategy:
		// 3c: 策略 after 原文落暂存（proposal 只存 hash/len/diff 统计；HITL 卡从文件读全文）。
		after := c.Content
		if after == "" {
			after = c.Detail
		}
		if err := os.WriteFile(filepath.Join(dir, "after.txt"), []byte(after), 0o600); err != nil {
			_ = os.RemoveAll(dir)
			return nil, err
		}
	default:
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("acquirer 不支持该候选类型: %s", c.Kind)
	}
	return st, nil
}

// Discard 删暂存目录。
func (a *Acquirer) Discard(ctx context.Context, s *Staged) error {
	if s == nil || s.Dir == "" {
		return nil
	}
	return os.RemoveAll(s.Dir)
}

// Root 暂存根目录（janitor 清孤儿用）。
func (a *Acquirer) Root() string {
	if a == nil {
		return ""
	}
	return a.root
}
