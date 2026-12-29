package server

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"go.uber.org/zap"

	"github.com/Autumn-27/artex/agent"
	kb "github.com/Autumn-27/artex/kb"
)

// Settings keys for the RAG knowledge base. They live in the PG settings table
// (kb_embedding_api_key is a secret, see db/secrets.go secretSettingKeys).
const (
	settingKBEnabled        = "kb_enabled"
	settingKBBasePath       = "kb_base_path"
	settingKBEmbeddingURL   = "kb_embedding_base_url"
	settingKBEmbeddingModel = "kb_embedding_model"
	settingKBEmbeddingKey   = "kb_embedding_api_key"
	settingKBTopK           = "kb_top_k"
	settingKBMaxContextTok  = "kb_max_context_tokens"
	settingKBMaxQueries     = "kb_max_queries"
	settingKBRerankProvider = "kb_rerank_provider"
	settingKBThreshold      = "kb_similarity_threshold"
)

// runtimeKB is the live knowledge-base subsystem. nil fields = disabled.
type runtimeKB struct {
	mu       sync.RWMutex
	enabled  bool
	cfg      kb.KnowledgeConfig
	mgr      *kb.Manager
	ret      *kb.Retriever
	idx      *kb.Indexer
	basePath string
	indexing bool
}

func (k *runtimeKB) snapshot() (enabled bool, mgr *kb.Manager, ret *kb.Retriever, idx *kb.Indexer, cfg kb.KnowledgeConfig) {
	if k == nil {
		return false, nil, nil, nil, kb.KnowledgeConfig{}
	}
	k.mu.RLock()
	defer k.mu.RUnlock()
	return k.enabled, k.mgr, k.ret, k.idx, k.cfg
}

// kbSettingsFromDB loads the kb configuration from the settings table, falling
// back to the artex-tuned defaults (single query, no rerank, top-k 3, ~2k
// context tokens). Env vars ARTEX_KB_* override for testing.
func kbSettingsFromDB(s *Server) bbKnowledgeSettings {
	st := bbKnowledgeSettings{cfg: kb.DefaultKnowledgeConfig()}
	pg := s.m.pg
	if pg == nil {
		return st
	}
	cfg := st.cfg
	cfg.Enabled = pg.GetBool(settingKBEnabled, false)
	if v, ok, _ := pg.GetSetting(settingKBBasePath); ok && strings.TrimSpace(v) != "" {
		cfg.BasePath = strings.TrimSpace(v)
	}
	if v, ok, _ := pg.GetSetting(settingKBEmbeddingURL); ok && strings.TrimSpace(v) != "" {
		cfg.Embedding.BaseURL = strings.TrimSpace(v)
	}
	if v, ok, _ := pg.GetSetting(settingKBEmbeddingModel); ok && strings.TrimSpace(v) != "" {
		cfg.Embedding.Model = strings.TrimSpace(v)
	}
	if v, ok, _ := pg.GetSetting(settingKBEmbeddingKey); ok && strings.TrimSpace(v) != "" {
		cfg.Embedding.APIKey = strings.TrimSpace(v)
	}
	if v, ok, _ := pg.GetSetting(settingKBTopK); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
			cfg.Retrieval.TopK = n
		}
	}
	if v, ok, _ := pg.GetSetting(settingKBMaxContextTok); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 0 {
			cfg.Retrieval.PostRetrieve.MaxContextTokens = n
		}
	}
	if v, ok, _ := pg.GetSetting(settingKBMaxQueries); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
			cfg.Retrieval.MultiQuery.MaxQueries = n
		}
	}
	if v, ok, _ := pg.GetSetting(settingKBRerankProvider); ok && strings.TrimSpace(v) != "" {
		cfg.Retrieval.Rerank.Provider = strings.TrimSpace(v)
	}
	if v, ok, _ := pg.GetSetting(settingKBThreshold); ok {
		if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil && f > 0 {
			cfg.Retrieval.SimilarityThreshold = f
		}
	}
	// Env overrides (useful for tests / first boot before the UI is configured).
	if v := strings.TrimSpace(os.Getenv("ARTEX_KB_ENABLED")); v != "" {
		cfg.Enabled = v == "1" || strings.EqualFold(v, "true")
	}
	if v := strings.TrimSpace(os.Getenv("ARTEX_KB_BASE_PATH")); v != "" {
		cfg.BasePath = v
	}
	if v := strings.TrimSpace(os.Getenv("ARTEX_KB_EMBEDDING_URL")); v != "" {
		cfg.Embedding.BaseURL = v
	}
	if v := strings.TrimSpace(os.Getenv("ARTEX_KB_EMBEDDING_MODEL")); v != "" {
		cfg.Embedding.Model = v
	}
	if v := strings.TrimSpace(os.Getenv("ARTEX_KB_EMBEDDING_KEY")); v != "" {
		cfg.Embedding.APIKey = v
	}
	st.cfg = cfg
	return st
}

type bbKnowledgeSettings struct {
	cfg kb.KnowledgeConfig
}

// openAIFromActiveProfile derives the OpenAI-compatible config used by the
// MultiQuery query-expansion step and as the embedding key fallback: base URL
// and key come from the currently active LLM profile.
func (s *Server) openAIFromActiveProfile() *kb.OpenAIConfig {
	oc := &kb.OpenAIConfig{}
	if s.m.pg == nil {
		return oc
	}
	p, err := s.m.pg.ActiveProfile()
	if err != nil || p == nil {
		return oc
	}
	oc.BaseURL = p.BaseURL
	oc.APIKey = p.APIKey
	oc.Model = p.Model
	return oc
}

// initKB builds the knowledge-base runtime from settings and installs the
// agent-side searcher. Safe to call again after a settings change.
func (s *Server) initKB() {
	s.kb.mu.Lock()
	defer s.kb.mu.Unlock()
	s.kb.enabled = false
	s.kb.mgr, s.kb.ret, s.kb.idx = nil, nil, nil
	agent.SetKBSearcher(nil)

	settings := kbSettingsFromDB(s)
	cfg := settings.cfg
	if !cfg.Enabled {
		return
	}
	if s.m.pg == nil {
		log.Printf("[kb] enabled but PostgreSQL is not connected")
		return
	}
	basePath := strings.TrimSpace(cfg.BasePath)
	if basePath == "" {
		basePath = filepath.Join(s.m.dir, "knowledge_base")
	}
	if !filepath.IsAbs(basePath) {
		basePath = filepath.Join(s.m.dir, basePath)
	}
	cfg.BasePath = basePath
	// The corpus itself is optional: the DB may carry items without files.
	_ = os.MkdirAll(basePath, 0o755)

	logger := zap.NewNop()
	oa := s.openAIFromActiveProfile()
	if cfg.Embedding.BaseURL == "" {
		cfg.Embedding.BaseURL = oa.BaseURL
	}
	dbw := kb.NewDB(s.m.pg.DB)
	embedder, err := kb.NewEmbedder(context.Background(), &cfg, oa, logger)
	if err != nil {
		log.Printf("[kb] embedder init failed: %v", err)
		return
	}
	mgr := kb.NewManager(dbw, basePath, logger)
	ret := kb.NewRetriever(dbw, embedder, kb.RetrievalConfigFromYAML(cfg.Retrieval), logger)
	if err := kb.WireRetrieverPipeline(context.Background(), ret, oa); err != nil {
		log.Printf("[kb] retriever pipeline init failed: %v", err)
		return
	}
	idx, err := kb.NewIndexer(context.Background(), dbw, embedder, logger, &cfg)
	if err != nil {
		log.Printf("[kb] indexer init failed: %v", err)
		return
	}
	s.kb.enabled = true
	s.kb.cfg = cfg
	s.kb.basePath = basePath
	s.kb.mgr = mgr
	s.kb.ret = ret
	s.kb.idx = idx
	agent.SetKBSearcher(agent.NewKBSearcher(ret, mgr, logger))
	log.Printf("[kb] knowledge base enabled: base_path=%s model=%s", basePath, cfg.Embedding.Model)

	// Background: scan the corpus dir and index any new/changed items (mirrors
	// Tigga's startup goroutine; failures are logged, never fatal).
	go s.kbStartupIndex(mgr, idx)
}

func (s *Server) kbStartupIndex(mgr *kb.Manager, idx *kb.Indexer) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[kb] startup index panic: %v", r)
		}
	}()
	items, err := mgr.ScanKnowledgeBase()
	if err != nil {
		log.Printf("[kb] scan knowledge base: %v", err)
		return
	}
	hasIndex, err := idx.HasIndex()
	if err != nil {
		log.Printf("[kb] check index: %v", err)
		return
	}
	if !hasIndex {
		log.Printf("[kb] no index yet, building for %d scanned items", len(items))
		if err := idx.IndexMissing(context.Background()); err != nil {
			log.Printf("[kb] index missing: %v", err)
		}
		return
	}
	// A previous run may have been interrupted mid-build (hasIndex is true as
	// soon as any chunk exists): fill in every still-missing item, then apply
	// the incremental list.
	if err := idx.IndexMissing(context.Background()); err != nil {
		log.Printf("[kb] index missing (resume): %v", err)
	}
	if len(items) > 0 {
		log.Printf("[kb] incremental index for %d items", len(items))
		failed := 0
		for _, id := range items {
			if err := idx.IndexItem(context.Background(), id); err != nil {
				failed++
				log.Printf("[kb] index item %s: %v", id, err)
				if failed >= 2 {
					break
				}
				continue
			}
			failed = 0
		}
	}
}

// --- HTTP handlers ---

func (s *Server) kbGuard(w http.ResponseWriter) (*kb.Manager, *kb.Retriever, *kb.Indexer, bool) {
	enabled, mgr, ret, idx, _ := s.kb.snapshot()
	if !enabled || mgr == nil || ret == nil || idx == nil {
		writeErr(w, http.StatusServiceUnavailable, "knowledge base is disabled (enable it in settings)")
		return nil, nil, nil, false
	}
	return mgr, ret, idx, true
}

func (s *Server) kbStatus(w http.ResponseWriter, r *http.Request) {
	enabled, mgr, _, idx, cfg := s.kb.snapshot()
	resp := map[string]any{
		"enabled": enabled,
		"config": map[string]any{
			"base_path":            cfg.BasePath,
			"embedding_base_url":   cfg.Embedding.BaseURL,
			"embedding_model":      cfg.Embedding.Model,
			"embedding_key_set":    cfg.Embedding.APIKey != "",
			"top_k":                cfg.Retrieval.TopK,
			"max_context_tokens":   cfg.Retrieval.PostRetrieve.MaxContextTokens,
			"max_queries":          cfg.Retrieval.MultiQuery.MaxQueries,
			"rerank_provider":      cfg.Retrieval.Rerank.Provider,
			"similarity_threshold": cfg.Retrieval.SimilarityThreshold,
		},
	}
	if enabled && mgr != nil {
		if total, indexed, err := mgr.GetStats(); err == nil {
			resp["stats"] = map[string]any{"total_items": total, "indexed": indexed}
		}
		if ist, err := mgr.GetIndexStatus(); err == nil {
			resp["index_status"] = ist
		}
		if idx != nil {
			if has, err := idx.HasIndex(); err == nil {
				resp["has_index"] = has
			}
			if isReb, total, cur, failed, lastID, lastChunks, _ := idx.GetRebuildStatus(); true {
				resp["rebuild"] = map[string]any{
					"rebuilding": isReb, "total": total, "current": cur,
					"failed": failed, "last_item_id": lastID, "last_chunks": lastChunks,
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

type kbSettingsReq struct {
	Enabled           *bool    `json:"enabled"`
	BasePath          *string  `json:"base_path"`
	EmbeddingBaseURL  *string  `json:"embedding_base_url"`
	EmbeddingModel    *string  `json:"embedding_model"`
	EmbeddingAPIKey   *string  `json:"embedding_api_key"`
	TopK              *int     `json:"top_k"`
	MaxContextTokens  *int     `json:"max_context_tokens"`
	MaxQueries        *int     `json:"max_queries"`
	RerankProvider    *string  `json:"rerank_provider"`
	SimilarityThresh  *float64 `json:"similarity_threshold"`
}

func (s *Server) kbPutSettings(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var req kbSettingsReq
	if err := decode(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	set := func(k, v string) bool {
		if err := pg.SetSetting(k, v); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return false
		}
		return true
	}
	if req.Enabled != nil {
		if !set(settingKBEnabled, strconv.FormatBool(*req.Enabled)) {
			return
		}
	}
	if req.BasePath != nil {
		if !set(settingKBBasePath, strings.TrimSpace(*req.BasePath)) {
			return
		}
	}
	if req.EmbeddingBaseURL != nil {
		if !set(settingKBEmbeddingURL, strings.TrimSpace(*req.EmbeddingBaseURL)) {
			return
		}
	}
	if req.EmbeddingModel != nil {
		if !set(settingKBEmbeddingModel, strings.TrimSpace(*req.EmbeddingModel)) {
			return
		}
	}
	if req.EmbeddingAPIKey != nil && strings.TrimSpace(*req.EmbeddingAPIKey) != "" {
		if !set(settingKBEmbeddingKey, strings.TrimSpace(*req.EmbeddingAPIKey)) {
			return
		}
	}
	if req.TopK != nil && *req.TopK > 0 {
		if !set(settingKBTopK, strconv.Itoa(*req.TopK)) {
			return
		}
	}
	if req.MaxContextTokens != nil && *req.MaxContextTokens >= 0 {
		if !set(settingKBMaxContextTok, strconv.Itoa(*req.MaxContextTokens)) {
			return
		}
	}
	if req.MaxQueries != nil && *req.MaxQueries > 0 {
		if !set(settingKBMaxQueries, strconv.Itoa(*req.MaxQueries)) {
			return
		}
	}
	if req.RerankProvider != nil {
		if !set(settingKBRerankProvider, strings.TrimSpace(*req.RerankProvider)) {
			return
		}
	}
	if req.SimilarityThresh != nil && *req.SimilarityThresh > 0 {
		if !set(settingKBThreshold, strconv.FormatFloat(*req.SimilarityThresh, 'f', -1, 64)) {
			return
		}
	}
	s.initKB()
	enabled, _, _, _, cfg := s.kb.snapshot()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "enabled": enabled,
		"embedding_base_url": cfg.Embedding.BaseURL, "embedding_model": cfg.Embedding.Model,
	})
}

func (s *Server) kbCategories(w http.ResponseWriter, r *http.Request) {
	mgr, _, _, ok := s.kbGuard(w)
	if !ok {
		return
	}
	cats, err := mgr.GetCategories()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if cats == nil {
		cats = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"categories": cats})
}

func (s *Server) kbSearch(w http.ResponseWriter, r *http.Request) {
	mgr, ret, _, ok := s.kbGuard(w)
	if !ok {
		return
	}
	var req struct {
		Query    string `json:"query"`
		RiskType string `json:"risk_type"`
		TopK     int    `json:"top_k"`
	}
	if err := decode(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	req.Query = strings.TrimSpace(req.Query)
	if req.Query == "" {
		writeErr(w, http.StatusBadRequest, "query is required")
		return
	}
	if req.TopK <= 0 {
		req.TopK = 3
	}
	results, err := ret.Search(r.Context(), &kb.SearchRequest{Query: req.Query, RiskType: strings.TrimSpace(req.RiskType), TopK: req.TopK})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	formatted, serr := kb.SearchKnowledge(r.Context(), ret, mgr, nil, req.Query, strings.TrimSpace(req.RiskType))
	if serr != nil {
		writeErr(w, http.StatusInternalServerError, serr.Error())
		return
	}
	hits := make([]map[string]any, 0, len(results))
	for _, res := range results {
		if res == nil {
			continue
		}
		title, cat := "", ""
		if res.Item != nil {
			title, cat = res.Item.Title, res.Item.Category
		}
		hits = append(hits, map[string]any{
			"score": res.Score, "similarity": res.Similarity,
			"title": title, "category": cat,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"hits": hits, "results": formatted})
}

func (s *Server) kbScan(w http.ResponseWriter, r *http.Request) {
	mgr, _, idx, ok := s.kbGuard(w)
	if !ok {
		return
	}
	var req struct {
		Rebuild bool `json:"rebuild"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	s.kb.mu.Lock()
	if s.kb.indexing {
		s.kb.mu.Unlock()
		writeJSON(w, http.StatusAccepted, map[string]any{"accepted": true, "running": true})
		return
	}
	s.kb.indexing = true
	s.kb.mu.Unlock()
	go func() {
		defer func() {
			s.kb.mu.Lock()
			s.kb.indexing = false
			s.kb.mu.Unlock()
			if rec := recover(); rec != nil {
				log.Printf("[kb] index panic: %v", rec)
			}
		}()
		if req.Rebuild {
			if err := idx.RebuildIndex(context.Background()); err != nil {
				log.Printf("[kb] rebuild: %v", err)
			}
			return
		}
		items, err := mgr.ScanKnowledgeBase()
		if err != nil {
			log.Printf("[kb] scan: %v", err)
			return
		}
		for _, id := range items {
			if err := idx.IndexItem(context.Background(), id); err != nil {
				log.Printf("[kb] index %s: %v", id, err)
			}
		}
	}()
	writeJSON(w, http.StatusAccepted, map[string]any{"accepted": true})
}
