package knowledge

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"go.uber.org/zap"
)

// Tool names exported for the artex agent tools (agent/kb_tools.go).
const (
	ToolListKnowledgeRiskTypes = "list_knowledge_risk_types"
	ToolSearchKnowledgeBase    = "search_knowledge_base"
)

// FormatRiskTypes renders the category list as the tool's text result.
func FormatRiskTypes(manager *Manager) (string, error) {
	categories, err := manager.GetCategories()
	if err != nil {
		return "", fmt.Errorf("获取风险类型列表失败: %v", err)
	}
	if len(categories) == 0 {
		return "知识库中暂无风险类型。", nil
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("知识库中共有 %d 个风险类型：\n\n", len(categories)))
	for i, category := range categories {
		b.WriteString(fmt.Sprintf("%d. %s\n", i+1, category))
	}
	b.WriteString("\n提示：在调用 " + ToolSearchKnowledgeBase + " 工具时，可以使用上述风险类型之一作为 risk_type 参数，以缩小搜索范围并提高检索效率。")
	return b.String(), nil
}

// SearchKnowledge runs one RAG search and returns the formatted tool text.
func SearchKnowledge(ctx context.Context, retriever *Retriever, manager *Manager, logger *zap.Logger, query, riskType string) (string, error) {
	if strings.TrimSpace(query) == "" {
		return "错误: 查询参数不能为空", nil
	}
	if logger == nil {
		logger = zap.NewNop()
	}
	logger.Info("执行知识库检索", zap.String("query", query), zap.String("riskType", riskType))

	topK := 3
	if retriever != nil && retriever.config != nil && retriever.config.TopK > 0 {
		topK = retriever.config.TopK
	}
	results, err := retriever.Search(ctx, &SearchRequest{Query: query, RiskType: riskType, TopK: topK})
	if err != nil {
		return "", fmt.Errorf("检索失败: %v", err)
	}
	if len(results) == 0 {
		return fmt.Sprintf("未找到与查询 '%s' 相关的知识。建议：\n1. 尝试使用不同的关键词\n2. 检查风险类型是否正确\n3. 确认知识库中是否包含相关内容", query), nil
	}

	sort.Slice(results, func(i, j int) bool { return results[i].Score > results[j].Score })

	type itemGroup struct {
		itemID   string
		results  []*RetrievalResult
		maxScore float64
	}
	itemGroups := make([]*itemGroup, 0)
	itemMap := make(map[string]*itemGroup)
	for _, result := range results {
		itemID := result.Item.ID
		group, exists := itemMap[itemID]
		if !exists {
			group = &itemGroup{itemID: itemID, results: make([]*RetrievalResult, 0), maxScore: result.Score}
			itemMap[itemID] = group
			itemGroups = append(itemGroups, group)
		}
		group.results = append(group.results, result)
		if result.Score > group.maxScore {
			group.maxScore = result.Score
		}
	}
	sort.Slice(itemGroups, func(i, j int) bool { return itemGroups[i].maxScore > itemGroups[j].maxScore })

	var resultText strings.Builder
	retrievedItemIDs := make([]string, 0, len(itemGroups))
	resultText.WriteString(fmt.Sprintf("找到 %d 条相关知识片段：\n\n", len(results)))

	for resultIndex, group := range itemGroups {
		itemResults := group.results
		mainResult := itemResults[0]
		maxScore := mainResult.Score
		for _, result := range itemResults {
			if result.Score > maxScore {
				maxScore = result.Score
				mainResult = result
			}
		}
		sort.Slice(itemResults, func(i, j int) bool { return itemResults[i].Chunk.ChunkIndex < itemResults[j].Chunk.ChunkIndex })

		resultText.WriteString(fmt.Sprintf("--- 结果 %d (相似度: %.2f%%) ---\n", resultIndex+1, mainResult.Similarity*100))
		resultText.WriteString(fmt.Sprintf("来源: [%s] %s (ID: %s)\n", mainResult.Item.Category, mainResult.Item.Title, mainResult.Item.ID))
		if len(itemResults) == 1 {
			resultText.WriteString(fmt.Sprintf("内容片段:\n%s\n", mainResult.Chunk.ChunkText))
		} else {
			resultText.WriteString("内容片段（按文档顺序）:\n")
			for i, result := range itemResults {
				marker := ""
				if result.Chunk.ID == mainResult.Chunk.ID {
					marker = " [主匹配]"
				}
				resultText.WriteString(fmt.Sprintf("  [片段 %d%s]\n%s\n", i+1, marker, result.Chunk.ChunkText))
			}
		}
		resultText.WriteString("\n")
		retrievedItemIDs = append(retrievedItemIDs, group.itemID)
	}

	if len(retrievedItemIDs) > 0 {
		metadataJSON, _ := json.Marshal(map[string]any{"_metadata": map[string]any{"retrievedItemIDs": retrievedItemIDs}})
		resultText.WriteString(fmt.Sprintf("\n<!-- METADATA: %s -->", string(metadataJSON)))
	}
	return resultText.String(), nil
}

// GetRetrievalMetadata extracts query/risk_type from tool args.
func GetRetrievalMetadata(args map[string]interface{}) (query string, riskType string) {
	if q, ok := args["query"].(string); ok {
		query = q
	}
	if rt, ok := args["risk_type"].(string); ok {
		riskType = rt
	}
	return
}
