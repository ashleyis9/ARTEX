package selfimprove

// promoter.go 2b: 人点头后激活（knowledge → CreateItem+IndexItem；skill → 写正式 skills/）+ 登记逆操作。
// 不自动重试原任务；激活后能力对下一轮自然生效。回滚失败不静默（返回 err，由上层记 ledger rollback_failed）。

import (
	"context"
	"fmt"
)

// PromoteAdapters 注入式适配（app.go 用 knowledge.Manager/Indexer、skillpackage 实现）。
type PromoteAdapters struct {
	// ActivateKnowledge: knowledgeManager.CreateItem(cat, title, content) + knowledgeIndexer.IndexItem(ctx,id)，返回 itemID。
	ActivateKnowledge func(ctx context.Context, c Candidate) (itemID string, err error)
	// RollbackKnowledge: knowledgeManager.DeleteItem(id)（级联删向量缓存+文件）。
	RollbackKnowledge func(ctx context.Context, itemID string) error
	// ActivateSkill: skillpackage.WriteCandidate(realSkillsRoot, cand, false)，返回写入的 dirName。
	ActivateSkill func(ctx context.Context, c Candidate, stagedDir string) (dirName string, err error)
	// RollbackSkill: os.RemoveAll(realSkillsRoot/dirName)。
	RollbackSkill func(ctx context.Context, dirName string) error
	// 3b: ActivateMCP 把 MCP 服务加进 ExternalMCPManager（AddOrUpdateConfig+StartClient）并持久化到 config.yaml；
	// 返回 server 名（回滚 Ref）。RollbackMCP 停掉并移除 + 持久化删除。
	ActivateMCP func(ctx context.Context, c Candidate) (name string, err error)
	RollbackMCP func(ctx context.Context, name string) error
	// 3c: 策略层（提示词）。ActivateStrategy 备份 before + 重校 before-hash + 原子写 after，返回 RollbackSpec{Aux:备份路径}。
	// RollbackStrategy 重校 after-hash 后写回备份。
	ActivateStrategy func(ctx context.Context, prop *Proposal) (*RollbackSpec, error)
	RollbackStrategy func(ctx context.Context, spec *RollbackSpec) error
}

type Promoter struct {
	ad PromoteAdapters
}

func NewPromoter(ad PromoteAdapters) *Promoter { return &Promoter{ad: ad} }

// Promote 激活候选并返回回滚描述（RollbackSpec）。失败时无副作用（返回 err）。
func (p *Promoter) Promote(ctx context.Context, prop *Proposal, stagedDir string) (*RollbackSpec, error) {
	if p == nil || prop == nil {
		return nil, fmt.Errorf("promoter/proposal nil")
	}
	switch prop.Kind {
	case CandKnowledge:
		if p.ad.ActivateKnowledge == nil {
			return nil, fmt.Errorf("ActivateKnowledge 适配器未注入")
		}
		id, err := p.ad.ActivateKnowledge(ctx, prop.Candidate)
		if err != nil {
			return nil, err
		}
		if id == "" {
			return nil, fmt.Errorf("激活未返回 itemID")
		}
		return &RollbackSpec{Kind: CandKnowledge, Ref: id}, nil
	case CandSkill:
		if p.ad.ActivateSkill == nil {
			return nil, fmt.Errorf("ActivateSkill 适配器未注入")
		}
		dir, err := p.ad.ActivateSkill(ctx, prop.Candidate, stagedDir)
		if err != nil {
			return nil, err
		}
		if dir == "" {
			return nil, fmt.Errorf("激活未返回 skill 目录名")
		}
		return &RollbackSpec{Kind: CandSkill, Ref: dir}, nil
	case CandStrategy:
		if p.ad.ActivateStrategy == nil {
			return nil, fmt.Errorf("ActivateStrategy 适配器未注入")
		}
		return p.ad.ActivateStrategy(ctx, prop)
	case CandMCP:
		if p.ad.ActivateMCP == nil {
			return nil, fmt.Errorf("ActivateMCP 适配器未注入")
		}
		ac := prop.Candidate
		if prop.MCPRawSpec != nil {
			ac.Spec = prop.MCPRawSpec
		}
		name, err := p.ad.ActivateMCP(ctx, ac)
		if err != nil {
			return nil, err
		}
		if name == "" {
			return nil, fmt.Errorf("激活未返回 MCP server 名")
		}
		return &RollbackSpec{Kind: CandMCP, Ref: name}, nil
	default:
		return nil, fmt.Errorf("promoter 不支持该类型: %s", prop.Kind)
	}
}

// Rollback 执行逆操作。失败返回 err（调用方必须记 ledger rollback_failed + 告警，不要静默）。
func (p *Promoter) Rollback(ctx context.Context, spec *RollbackSpec) error {
	if spec == nil {
		return fmt.Errorf("无回滚信息")
	}
	switch spec.Kind {
	case CandKnowledge:
		if p.ad.RollbackKnowledge == nil {
			return fmt.Errorf("RollbackKnowledge 适配器未注入")
		}
		return p.ad.RollbackKnowledge(ctx, spec.Ref)
	case CandSkill:
		if p.ad.RollbackSkill == nil {
			return fmt.Errorf("RollbackSkill 适配器未注入")
		}
		return p.ad.RollbackSkill(ctx, spec.Ref)
	case CandMCP:
		if p.ad.RollbackMCP == nil {
			return fmt.Errorf("RollbackMCP 适配器未注入")
		}
		return p.ad.RollbackMCP(ctx, spec.Ref)
	case CandStrategy:
		if p.ad.RollbackStrategy == nil {
			return fmt.Errorf("RollbackStrategy 适配器未注入")
		}
		return p.ad.RollbackStrategy(ctx, spec)
	default:
		return fmt.Errorf("未知回滚类型: %s", spec.Kind)
	}
}
