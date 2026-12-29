package knowledge

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"


	"go.uber.org/zap"
)

// Retriever 检索器：SQLite 存向量 + Agent 嵌入，**纯向量检索**（余弦相似度、TopK、阈值），
// 实现语义与 [DocumentRetriever] 适配层 [VectorRetriever] 一致。
type Retriever struct {
	db       *DB
	embedder *Embedder
	config   *RetrievalConfig
	logger   *zap.Logger

	rerankMu sync.RWMutex
	reranker DocumentReranker

	pipeline   DocumentRetriever
	wireOpenAI *OpenAIConfig

	vecCache *vectorCache
}

// RetrievalConfig 检索配置

// NewRetriever 创建新的检索器
func NewRetriever(db *DB, embedder *Embedder, config *RetrievalConfig, logger *zap.Logger) *Retriever {
	r := &Retriever{
		db:       db,
		embedder: embedder,
		config:   config,
		logger:   logger,
	}
	if db != nil {
		r.vecCache = vectorCacheFor(db)
		r.vecCache.setLogger(logger)
	}
	return r
}

// UpdateConfig 更新检索配置并重建 Agent MultiQuery + 重排流水线。
func (r *Retriever) UpdateConfig(cfg *RetrievalConfig) {
	if cfg != nil {
		r.config = cfg
		if r.logger != nil {
			r.logger.Info("检索器配置已更新",
				zap.Int("top_k", cfg.TopK),
				zap.Float64("similarity_threshold", cfg.SimilarityThreshold),
				zap.String("sub_index_filter", cfg.SubIndexFilter),
				zap.Int("multi_query_max", cfg.MultiQuery.MaxQueriesEffective()),
				zap.Int("post_retrieve_prefetch_top_k", cfg.PostRetrieve.PrefetchTopK),
				zap.Int("post_retrieve_max_context_chars", cfg.PostRetrieve.MaxContextChars),
				zap.Int("post_retrieve_max_context_tokens", cfg.PostRetrieve.MaxContextTokens),
			)
		}
	}
	if r.wireOpenAI != nil {
		if err := WireRetrieverPipeline(context.Background(), r, r.wireOpenAI); err != nil && r.logger != nil {
			r.logger.Warn("检索流水线重建失败", zap.Error(err))
		}
	}
}

// SetDocumentReranker 注入可选重排器（并发安全）；nil 表示禁用。
func (r *Retriever) SetDocumentReranker(rr DocumentReranker) {
	if r == nil {
		return
	}
	r.rerankMu.Lock()
	defer r.rerankMu.Unlock()
	r.reranker = rr
}

func (r *Retriever) documentReranker() DocumentReranker {
	if r == nil {
		return nil
	}
	r.rerankMu.RLock()
	defer r.rerankMu.RUnlock()
	return r.reranker
}

func cosineSimilarity(a, b []float32) float64 {
	if len(a) != len(b) {
		return 0.0
	}

	var dotProduct, normA, normB float64
	for i := range a {
		dotProduct += float64(a[i] * b[i])
		normA += float64(a[i] * a[i])
		normB += float64(b[i] * b[i])
	}

	if normA == 0 || normB == 0 {
		return 0.0
	}

	return dotProduct / (math.Sqrt(normA) * math.Sqrt(normB))
}

// Search 搜索知识库（Agent MultiQuery → 向量检索 → 重排 → 后处理）。
func (r *Retriever) Search(ctx context.Context, req *SearchRequest) ([]*RetrievalResult, error) {
	if req == nil {
		return nil, fmt.Errorf("请求不能为空")
	}
	q := strings.TrimSpace(req.Query)
	if q == "" {
		return nil, fmt.Errorf("查询不能为空")
	}
	opts := r.retrievalOptionsForRequest(req)
	docs, err := r.activeRetriever().Retrieve(ctx, q, opts...)
	if err != nil {
		return nil, err
	}
	return documentsToRetrievalResults(docs)
}

func (r *Retriever) retrievalOptionsForRequest(req *SearchRequest) []RetrievalOption {
	var opts []RetrievalOption
	if req.TopK > 0 {
		opts = append(opts, WithTopK(req.TopK))
	}
	dsl := map[string]any{}
	if strings.TrimSpace(req.RiskType) != "" {
		dsl[DSLRiskType] = strings.TrimSpace(req.RiskType)
	}
	if req.Threshold > 0 {
		dsl[DSLSimilarityThreshold] = req.Threshold
	}
	if strings.TrimSpace(req.SubIndexFilter) != "" {
		dsl[DSLSubIndexFilter] = strings.TrimSpace(req.SubIndexFilter)
	}
	if len(dsl) > 0 {
		opts = append(opts, WithDSLInfo(dsl))
	}
	return opts
}

// RetrieveDocuments 直接返回 [Document]，供 Agent Graph / Chain 使用。
func (r *Retriever) RetrieveDocuments(ctx context.Context, query string, opts ...RetrievalOption) ([]*Document, error) {
	return r.activeRetriever().Retrieve(ctx, query, opts...)
}

func (r *Retriever) activeRetriever() DocumentRetriever {
	if r != nil && r.pipeline != nil {
		return r.pipeline
	}
	return NewVectorRetriever(r)
}

// AsRetriever 将知识库检索流水线暴露为 Agent [DocumentRetriever]。
func (r *Retriever) AsRetriever() DocumentRetriever {
	return r.activeRetriever()
}

func (r *Retriever) knowledgeEmbeddingSelectSQL(riskType, subIndexFilter string) (string, []interface{}) {
	q := `SELECT e.id, e.item_id, e.chunk_index, e.chunk_text, e.embedding, e.embedding_model, e.embedding_dim, i.category, i.title
FROM knowledge_embeddings e
JOIN knowledge_base_items i ON e.item_id = i.id
WHERE 1=1`
	var args []interface{}
	if strings.TrimSpace(riskType) != "" {
		q += ` AND LOWER(TRIM(i.category)) = LOWER(TRIM(?))`
		args = append(args, riskType)
	}
	if tag := strings.TrimSpace(subIndexFilter); tag != "" {
		tag = strings.ToLower(strings.ReplaceAll(tag, " ", ""))
		q += ` AND (TRIM(COALESCE(e.sub_indexes,'')) = '' OR STRPOS(',' || LOWER(REPLACE(e.sub_indexes,' ','')) || ',', ',' || ? || ',') > 0)`
		args = append(args, tag)
	}
	return q, args
}

type scoredVectorCandidate struct {
	row        *vectorRow
	similarity float64
}

// vectorSearch 纯向量检索：记忆缓存并行内积排序，按相似度阈值与 TopK 截断
// （无 BM25、无混合分、无邻块扩展）。
func (r *Retriever) vectorSearch(ctx context.Context, req *SearchRequest) ([]*RetrievalResult, error) {
	if req.Query == "" {
		return nil, fmt.Errorf("查询不能为空")
	}

	topK := req.TopK
	if topK <= 0 && r.config != nil {
		topK = r.config.TopK
	}
	if topK <= 0 {
		topK = 5
	}

	threshold := req.Threshold
	if threshold <= 0 && r.config != nil {
		threshold = r.config.SimilarityThreshold
	}
	if threshold <= 0 {
		threshold = 0.7
	}

	subIdxFilter := strings.TrimSpace(req.SubIndexFilter)
	if subIdxFilter == "" && r.config != nil {
		subIdxFilter = strings.TrimSpace(r.config.SubIndexFilter)
	}

	queryText := FormatQueryEmbeddingText(req.RiskType, req.Query)
	queryEmbedding, err := r.embedder.EmbedText(ctx, queryText)
	if err != nil {
		return nil, fmt.Errorf("向量化查询失败: %w", err)
	}

	expectedModel := ""
	if r.embedder != nil {
		expectedModel = r.embedder.EmbeddingModelName()
	}

	cache := r.vecCache
	if cache == nil {
		cache = vectorCacheFor(r.db)
		if r.vecCache == nil && cache != nil {
			r.vecCache = cache
		}
	}
	if cache != nil {
		hits, err := cache.search(ctx, queryEmbedding, expectedModel, strings.TrimSpace(req.RiskType), subIdxFilter, topK, threshold)
		if err != nil {
			return nil, err
		}
		results := make([]*RetrievalResult, 0, len(hits))
		for _, h := range hits {
			row := h.row
			results = append(results, &RetrievalResult{
				Chunk: &KnowledgeChunk{
					ID:         row.chunkID,
					ItemID:     row.itemID,
					ChunkIndex: row.chunkIndex,
					ChunkText:  row.chunkText,
				},
				Item: &KnowledgeItem{
					ID:       row.itemID,
					Category: row.category,
					Title:    row.title,
				},
				Similarity: h.similarity,
				Score:      h.similarity,
			})
		}
		return results, nil
	}
	return r.vectorSearchSQL(ctx, queryEmbedding, expectedModel, req, subIdxFilter, topK, threshold)
}

// vectorSearchSQL 兼容路径：无可用缓存时（例如未初始化 DB）退回逐行扫描。
func (r *Retriever) vectorSearchSQL(ctx context.Context, queryEmbedding []float32, expectedModel string, req *SearchRequest, subIdxFilter string, topK int, threshold float64) ([]*RetrievalResult, error) {
	queryDim := len(queryEmbedding)
	sqlStr, sqlArgs := r.knowledgeEmbeddingSelectSQL(strings.TrimSpace(req.RiskType), subIdxFilter)
	rows, err := r.db.QueryContext(ctx, sqlStr, sqlArgs...)
	if err != nil {
		return nil, fmt.Errorf("查询向量失败: %w", err)
	}
	defer rows.Close()

	candidates := make([]scoredVectorCandidate, 0)
	rowNum := 0
	for rows.Next() {
		rowNum++
		if rowNum%48 == 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			default:
			}
		}

		var chunkID, itemID, chunkText, embeddingJSON, category, title, rowModel string
		var chunkIndex, rowDim int

		if err := rows.Scan(&chunkID, &itemID, &chunkIndex, &chunkText, &embeddingJSON, &rowModel, &rowDim, &category, &title); err != nil {
			r.logger.Warn("扫描向量失败", zap.Error(err))
			continue
		}

		var embedding []float32
		if err := json.Unmarshal([]byte(embeddingJSON), &embedding); err != nil {
			r.logger.Warn("解析向量失败", zap.Error(err))
			continue
		}

		if rowDim > 0 && len(embedding) != rowDim {
			r.logger.Debug("跳过维度不一致的向量行", zap.String("chunkId", chunkID), zap.Int("rowDim", rowDim), zap.Int("got", len(embedding)))
			continue
		}
		if queryDim > 0 && len(embedding) != queryDim {
			r.logger.Debug("跳过与查询维度不一致的向量", zap.String("chunkId", chunkID), zap.Int("queryDim", queryDim), zap.Int("got", len(embedding)))
			continue
		}
		if expectedModel != "" && strings.TrimSpace(rowModel) != "" && strings.TrimSpace(rowModel) != expectedModel {
			r.logger.Debug("跳过嵌入模型不一致的行", zap.String("chunkId", chunkID), zap.String("rowModel", rowModel), zap.String("expected", expectedModel))
			continue
		}

		similarity := cosineSimilarity(queryEmbedding, embedding)
		candidates = append(candidates, scoredVectorCandidate{
			row: &vectorRow{
				chunkID:    chunkID,
				itemID:     itemID,
				chunkIndex: chunkIndex,
				chunkText:  chunkText,
				category:   category,
				title:      title,
			},
			similarity: similarity,
		})
	}

	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].similarity > candidates[j].similarity
	})

	filtered := make([]scoredVectorCandidate, 0, len(candidates))
	for _, c := range candidates {
		if c.similarity >= threshold {
			filtered = append(filtered, c)
		}
	}

	if len(filtered) > topK {
		filtered = filtered[:topK]
	}

	results := make([]*RetrievalResult, len(filtered))
	for i, c := range filtered {
		results[i] = &RetrievalResult{
			Chunk: &KnowledgeChunk{
				ID:         c.row.chunkID,
				ItemID:     c.row.itemID,
				ChunkIndex: c.row.chunkIndex,
				ChunkText:  c.row.chunkText,
			},
			Item: &KnowledgeItem{
				ID:       c.row.itemID,
				Category: c.row.category,
				Title:    c.row.title,
			},
			Similarity: c.similarity,
			Score:      c.similarity,
		}
	}
	return results, nil
}

// RetrievalConfigFromYAML maps API/YAML retrieval settings into the knowledge package.
func RetrievalConfigFromYAML(r RetrievalConfig) *RetrievalConfig {
	return &r
}
