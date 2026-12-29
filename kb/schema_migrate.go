package knowledge

// EnsureKnowledgeEmbeddingsSchema is a no-op: the knowledge tables are created
// by artex's versioned migration db/migrations/0044_knowledge_base.sql.
func EnsureKnowledgeEmbeddingsSchema(db any) error { return nil }

func ensureKnowledgeEmbeddingsSubIndexesColumn(db any) error {
	return EnsureKnowledgeEmbeddingsSchema(db)
}
