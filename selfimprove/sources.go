package selfimprove

// sources.go 原生两源适配器（通过注入函数拿数据，不直接 import knowledge/skillpackage）。

import (
	"context"
	"strings"
)

// ── 知识库源（注入 knowledge.Retriever 的检索） ──

type KnowledgeHit struct {
	Title   string
	Snippet string
	Path    string
	Score   float64 // 0~1
}

type KnowledgeSearchFunc func(ctx context.Context, query string, topK int) ([]KnowledgeHit, error)

type KnowledgeSource struct {
	Fn   KnowledgeSearchFunc
	TopK int
}

func (s KnowledgeSource) Name() string { return "knowledge" }

func (s KnowledgeSource) Search(ctx context.Context, d Diagnosis) ([]Candidate, error) {
	if s.Fn == nil {
		return nil, nil
	}
	topK := s.TopK
	if topK <= 0 {
		topK = 5
	}
	q := strings.TrimSpace(d.Query + " " + strings.Join(d.Keywords, " "))
	if q == "" {
		return nil, nil
	}
	hits, err := s.Fn(ctx, q, topK)
	if err != nil {
		return nil, err
	}
	out := make([]Candidate, 0, len(hits))
	for _, h := range hits {
		trust := h.Score
		if trust < 0 {
			trust = 0
		}
		if trust > 1 {
			trust = 1
		}
		out = append(out, Candidate{
			Kind:      CandKnowledge,
			Name:      h.Title,
			Source:    "knowledge:" + h.Path,
			License:   "local",
			RiskClass: RiskRecon,
			Trust:     trust,
			Detail:    h.Snippet,
		})
	}
	return out, nil
}

// ── 本地 skills 源（注入 skillpackage.ListSkillSummaries） ──

type SkillSummaryLite struct {
	ID          string
	Name        string
	Description string
}

type SkillListFunc func() ([]SkillSummaryLite, error)

type LocalSkillSource struct {
	List SkillListFunc
}

func (s LocalSkillSource) Name() string { return "local_skills" }

func (s LocalSkillSource) Search(ctx context.Context, d Diagnosis) ([]Candidate, error) {
	if s.List == nil {
		return nil, nil
	}
	skills, err := s.List()
	if err != nil {
		return nil, err
	}
	var out []Candidate
	for _, sk := range skills {
		hay := strings.ToLower(sk.Name + " " + sk.Description + " " + sk.ID)
		matched := 0
		for _, kw := range d.Keywords {
			if kw != "" && strings.Contains(hay, kw) {
				matched++
			}
		}
		if matched == 0 {
			continue
		}
		denom := len(d.Keywords)
		if denom < 1 {
			denom = 1
		}
		trust := float64(matched) / float64(denom)
		// 技能源分数压到 0.9 以内，避免与知识库高相似度互相压制
		if trust > 0.9 {
			trust = 0.9
		}
		out = append(out, Candidate{
			Kind:      CandSkill,
			Name:      sk.Name,
			Source:    "local:skills/" + sk.ID,
			License:   "local",
			RiskClass: RiskRecon,
			Trust:     trust,
			Detail:    sk.Description,
		})
	}
	return out, nil
}
