// Package knowledge (imported as "kb") is the RAG knowledge-base module ported
// from Tigga: embedding + cosine vector search + MultiQuery expansion +
// optional HTTP rerank + context budgeting. It backs the two agent tools
// search_knowledge_base / list_knowledge_risk_types.
package knowledge

import "strings"

// The ported code references `X`; these types were in Tigga's
// internal/ They live here so the kb package is self-contained.

type OpenAIConfig struct {
	Provider            string            `yaml:"provider,omitempty" json:"provider,omitempty"`
	APIKey              string            `yaml:"api_key" json:"api_key"`
	BaseURL             string            `yaml:"base_url" json:"base_url"`
	Model               string            `yaml:"model" json:"model"`
	Headers             map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`
	ContextWindow       int               `yaml:"context_window,omitempty" json:"context_window,omitempty"`
	ContextProfile      string            `yaml:"context_profile,omitempty" json:"context_profile,omitempty"`
	ImageInput          string            `yaml:"image_input,omitempty" json:"image_input,omitempty"`
	MaxTotalTokens      int               `yaml:"max_total_tokens,omitempty" json:"max_total_tokens,omitempty"`
	MaxCompletionTokens int               `yaml:"max_completion_tokens,omitempty" json:"max_completion_tokens,omitempty"`
}

type KnowledgeConfig struct {
	Enabled   bool            `yaml:"enabled" json:"enabled"`
	BasePath  string          `yaml:"base_path" json:"base_path"`
	Embedding EmbeddingConfig `yaml:"embedding" json:"embedding"`
	Retrieval RetrievalConfig `yaml:"retrieval" json:"retrieval"`
	Indexing  IndexingConfig  `yaml:"indexing,omitempty" json:"indexing,omitempty"`
}

type IndexingConfig struct {
	ChunkStrategy         string   `yaml:"chunk_strategy,omitempty" json:"chunk_strategy,omitempty"`
	RequestTimeoutSeconds int      `yaml:"request_timeout_seconds,omitempty" json:"request_timeout_seconds,omitempty"`
	ChunkSize             int      `yaml:"chunk_size,omitempty" json:"chunk_size,omitempty"`
	ChunkOverlap          int      `yaml:"chunk_overlap,omitempty" json:"chunk_overlap,omitempty"`
	MaxChunksPerItem      int      `yaml:"max_chunks_per_item,omitempty" json:"max_chunks_per_item,omitempty"`
	PreferSourceFile      bool     `yaml:"prefer_source_file,omitempty" json:"prefer_source_file,omitempty"`
	RateLimitDelayMs      int      `yaml:"rate_limit_delay_ms,omitempty" json:"rate_limit_delay_ms,omitempty"`
	MaxRPM                int      `yaml:"max_rpm,omitempty" json:"max_rpm,omitempty"`
	MaxRetries            int      `yaml:"max_retries,omitempty" json:"max_retries,omitempty"`
	RetryDelayMs          int      `yaml:"retry_delay_ms,omitempty" json:"retry_delay_ms,omitempty"`
	BatchSize             int      `yaml:"batch_size,omitempty" json:"batch_size,omitempty"`
	SubIndexes            []string `yaml:"sub_indexes,omitempty" json:"sub_indexes,omitempty"`
}

type EmbeddingConfig struct {
	Provider string `yaml:"provider" json:"provider"`
	Model    string `yaml:"model" json:"model"`
	BaseURL  string `yaml:"base_url" json:"base_url"`
	APIKey   string `yaml:"api_key" json:"api_key"`
}

type PostRetrieveConfig struct {
	PrefetchTopK     int `yaml:"prefetch_top_k,omitempty" json:"prefetch_top_k,omitempty"`
	MaxContextChars  int `yaml:"max_context_chars,omitempty" json:"max_context_chars,omitempty"`
	MaxContextTokens int `yaml:"max_context_tokens,omitempty" json:"max_context_tokens,omitempty"`
}

type MultiQueryConfig struct {
	MaxQueries int `yaml:"max_queries,omitempty" json:"max_queries,omitempty"`
}

func (c MultiQueryConfig) MaxQueriesEffective() int {
	if c.MaxQueries <= 0 {
		return 4
	}
	if c.MaxQueries > 8 {
		return 8
	}
	return c.MaxQueries
}

type RerankConfig struct {
	Provider string `yaml:"provider,omitempty" json:"provider,omitempty"`
	Model    string `yaml:"model,omitempty" json:"model,omitempty"`
	BaseURL  string `yaml:"base_url,omitempty" json:"base_url,omitempty"`
	APIKey   string `yaml:"api_key,omitempty" json:"api_key,omitempty"`
}

func (c RerankConfig) ProviderEffective(baseURL string) string {
	p := strings.TrimSpace(strings.ToLower(c.Provider))
	if p != "" {
		return p
	}
	u := strings.ToLower(baseURL)
	if strings.Contains(u, "dashscope") {
		return "dashscope"
	}
	return "cohere"
}

func (c RerankConfig) ModelEffective(provider string) string {
	if m := strings.TrimSpace(c.Model); m != "" {
		return m
	}
	if provider == "dashscope" {
		return "gte-rerank"
	}
	return "rerank-multilingual-v3.0"
}

type RetrievalConfig struct {
	TopK                int                 `yaml:"top_k" json:"top_k"`
	SimilarityThreshold float64             `yaml:"similarity_threshold" json:"similarity_threshold"`
	SubIndexFilter      string              `yaml:"sub_index_filter,omitempty" json:"sub_index_filter,omitempty"`
	MultiQuery          MultiQueryConfig    `yaml:"multi_query" json:"multi_query"`
	Rerank              RerankConfig        `yaml:"rerank" json:"rerank"`
	PostRetrieve        PostRetrieveConfig  `yaml:"post_retrieve,omitempty" json:"post_retrieve,omitempty"`
}

// DefaultKnowledgeConfig returns artex-tuned defaults: single-query (no LLM
// rewrite), no rerank, top-k 3, ~2000 token context cap — cheap per search.
func DefaultKnowledgeConfig() KnowledgeConfig {
	return KnowledgeConfig{
		Enabled:  false,
		BasePath: "knowledge_base",
		Embedding: EmbeddingConfig{
			Provider: "openai",
			Model:    "text-embedding-3-small",
		},
		Retrieval: RetrievalConfig{
			TopK:                3,
			SimilarityThreshold: 0.55,
			MultiQuery:          MultiQueryConfig{MaxQueries: 1},
			Rerank:              RerankConfig{Provider: "none"},
			PostRetrieve:        PostRetrieveConfig{MaxContextTokens: 2000},
		},
		Indexing: IndexingConfig{
			ChunkStrategy:    "markdown_then_recursive",
			ChunkSize:        768,
			ChunkOverlap:     50,
			MaxChunksPerItem: 20,
			BatchSize:        64,
			MaxRetries:       3,
			RetryDelayMs:     1000,
		},
	}
}
