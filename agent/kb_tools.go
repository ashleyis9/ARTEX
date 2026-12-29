package agent

import (
	"context"
	"encoding/json"
	"strings"

	actool "github.com/Autumn-27/norma/tool"
	"go.uber.org/zap"

	kb "github.com/Autumn-27/artex/kb"
)

// KBSearcher is the knowledge-base search surface the agent tools use.
// Implemented by *kb.Retriever via kbSearcher (see server wiring); nil hides
// the knowledge tools entirely (kb disabled).
type KBSearcher interface {
	SearchKnowledge(ctx context.Context, query, riskType string) (string, error)
	RiskTypes() (string, error)
}

// KB is the active knowledge-base searcher; nil = disabled. Set once at
// server startup (before tasks run) via SetKBSearcher.
var activeKB KBSearcher

// SetKBSearcher installs the process-wide knowledge-base searcher. Called by
// the server when kb.enabled is on.
func SetKBSearcher(s KBSearcher) { activeKB = s }

type kbSearcher struct {
	r   *kb.Retriever
	mgr *kb.Manager
	log *zap.Logger
}

// NewKBSearcher builds a KBSearcher over the ported kb package.
func NewKBSearcher(r *kb.Retriever, mgr *kb.Manager, log *zap.Logger) KBSearcher {
	return &kbSearcher{r: r, mgr: mgr, log: log}
}

func (s *kbSearcher) SearchKnowledge(ctx context.Context, query, riskType string) (string, error) {
	return kb.SearchKnowledge(ctx, s.r, s.mgr, s.log, query, riskType)
}

func (s *kbSearcher) RiskTypes() (string, error) {
	return kb.FormatRiskTypes(s.mgr)
}

// hasKB reports whether the knowledge tools should be registered.
func (t *ToolSet) hasKB() bool { return activeKB != nil }

// searchKnowledgeBase is the RAG tool: semantic search over the security
// knowledge base (CVE write-ups / PoC index / taxonomy). Read-only.
func (t *ToolSet) searchKnowledgeBase() actool.CoreTool {
	return readTool("search_knowledge_base",
		"Search the security knowledge base (vector semantic search over vulnerability write-ups, CVE/PoC index and testing notes). Use it when you meet a specific product/framework/version/error keyword and want PoC links, reproduction steps or known exploit techniques before testing. Returns the most similar knowledge chunks with source category/title and similarity. Optional risk_type narrows the search (see list_knowledge_risk_types).",
		obj(map[string]any{
			"query":     str("what you want to know, in natural language (e.g. 'Apache Struts2 OGNL RCE payload')"),
			"risk_type": str("optional category filter, e.g. SQL注入 / XSS / 文件上传; call list_knowledge_risk_types first to see available ones"),
		}, "query"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			if activeKB == nil {
				return actool.Errorf("knowledge base is not enabled"), nil
			}
			var a struct {
				Query    string `json:"query"`
				RiskType string `json:"risk_type"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf("invalid input: " + err.Error()), nil
			}
			a.Query = strings.TrimSpace(a.Query)
			if a.Query == "" {
				return actool.Errorf("query is required"), nil
			}
			out, err := activeKB.SearchKnowledge(ctx, a.Query, strings.TrimSpace(a.RiskType))
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return actool.Text(out), nil
		})
}

// listKnowledgeRiskTypes lists the knowledge-base categories usable as the
// risk_type filter of search_knowledge_base. Read-only.
func (t *ToolSet) listKnowledgeRiskTypes() actool.CoreTool {
	return readTool("list_knowledge_risk_types",
		"List the available risk_type categories of the security knowledge base. Call before search_knowledge_base when you want to narrow a search to one category (SQL注入, XSS, 文件上传, ...).",
		obj(map[string]any{}),
		func(ctx context.Context, _ json.RawMessage) (actool.Result, error) {
			if activeKB == nil {
				return actool.Errorf("knowledge base is not enabled"), nil
			}
			out, err := activeKB.RiskTypes()
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return actool.Text(out), nil
		})
}

// kbTools returns the two knowledge tools when the KB is enabled.
func (t *ToolSet) kbTools() []actool.CoreTool {
	if activeKB == nil {
		return nil
	}
	return []actool.CoreTool{t.searchKnowledgeBase(), t.listKnowledgeRiskTypes()}
}

// kbGuidance is the system-prompt hint appended when the knowledge base is on.
// Kept short: the tools' own descriptions carry the detail.
func kbGuidance() string {
	if activeKB == nil {
		return ""
	}
	return "\n\n**Knowledge base (RAG)**: when you meet a concrete product/framework/version/CVE/error keyword, call `search_knowledge_base` first for PoC links, reproduction steps and known exploit techniques before crafting payloads; optional `risk_type` narrows the search (use `list_knowledge_risk_types` to see the categories)."
}
