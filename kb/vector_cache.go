package knowledge

import (
	"context"
	"encoding/json"
	"math"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	"go.uber.org/zap"
)

// vectorRow 是一条驻留内存的 chunk 向量（已 L2 归一化，相似度 = 内积）。
type vectorRow struct {
	chunkID    string
	itemID     string
	chunkIndex int
	chunkText  string
	category   string
	title      string
	model      string
	subIndexes string
	vec        []float32
}

type vectorHit struct {
	row        *vectorRow
	similarity float64
}

// vectorCache 把 knowledge_embeddings 全量向量常驻进程内存，
// 替代每次查询都全表扫描 SQLite + 逐行 JSON 反序列化的做法。
type vectorCache struct {
	db     *DB
	logger *zap.Logger

	mu       sync.RWMutex
	rows     []*vectorRow // nil 为已被替换/删除的墓碑
	byItem   map[string][]int
	loaded   bool
	loadErr  error
	deleted  int
	loadedCh chan struct{} // 关闭后表示首轮加载已结束（成功或失败）
	closed   bool
	once     sync.Once
	pending  map[string]bool // 首轮加载完成前被更新的 item，加载完后重放
	loadMu   sync.Mutex      // 串行化失败后的重试加载
}

var vectorCacheRegistry sync.Map // *sql.DB -> *vectorCache

// vectorCacheFor 获取或创建 db 对应的向量缓存；新建时会后台全量加载。
func vectorCacheFor(db *DB) *vectorCache {
	if db == nil {
		return nil
	}
	if v, ok := vectorCacheRegistry.Load(db); ok {
		return v.(*vectorCache)
	}
	c := &vectorCache{
		db:       db,
		logger:   zap.NewNop(),
		byItem:   map[string][]int{},
		loadedCh: make(chan struct{}),
		pending:  map[string]bool{},
	}
	actual, loaded := vectorCacheRegistry.LoadOrStore(db, c)
	if loaded {
		return actual.(*vectorCache)
	}
	go c.warmup()
	return c
}

// existingVectorCache 仅查询已存在的缓存（索引/管理写入路径用，不主动创建）。
func existingVectorCache(db *DB) *vectorCache {
	if db == nil {
		return nil
	}
	if v, ok := vectorCacheRegistry.Load(db); ok {
		return v.(*vectorCache)
	}
	return nil
}

func (c *vectorCache) setLogger(l *zap.Logger) {
	if l != nil && c != nil {
		c.logger = l
	}
}

func (c *vectorCache) warmup() {
	err := c.loadAllOnce(context.Background())
	if err != nil {
		c.mu.Lock()
		c.loadErr = err
		c.mu.Unlock()
		c.logger.Warn("知识库向量缓存首次加载失败（请求时会重试）", zap.Error(err))
		c.finishFirstLoad()
		return
	}
	c.mu.RLock()
	n := len(c.rows)
	c.mu.RUnlock()
	c.logger.Info("知识库向量缓存加载完成", zap.Int("chunks", n))
}

func (c *vectorCache) finishFirstLoad() {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	c.once.Do(func() { close(c.loadedCh) })
}

// ensureLoaded 确保缓存可用；首次加载进行中时等待，失败后按需重试。
func (c *vectorCache) ensureLoaded(ctx context.Context) error {
	c.mu.RLock()
	loaded := c.loaded
	c.mu.RUnlock()
	if loaded {
		return nil
	}
	select {
	case <-c.loadedCh:
	case <-ctx.Done():
		return ctx.Err()
	}
	c.mu.RLock()
	loaded = c.loaded
	c.mu.RUnlock()
	if loaded {
		return nil
	}

	c.loadMu.Lock()
	defer c.loadMu.Unlock()
	c.mu.RLock()
	loaded = c.loaded
	c.mu.RUnlock()
	if loaded {
		return nil
	}
	if err := c.loadAllOnce(ctx); err != nil {
		c.mu.Lock()
		c.loadErr = err
		c.mu.Unlock()
		return err
	}
	return nil
}

func (c *vectorCache) loadAllOnce(ctx context.Context) error {
	rows, err := c.fetchRows(ctx, "")
	if err != nil {
		return err
	}
	byItem := indexVectorRows(rows)

	c.mu.Lock()
	c.rows = rows
	c.byItem = byItem
	c.deleted = 0
	c.loaded = true
	c.loadErr = nil
	// 原子地取走加载期间到达的更新，加载完成后的更新会直接走 loaded 分支
	pending := make([]string, 0, len(c.pending))
	for id := range c.pending {
		pending = append(pending, id)
	}
	c.pending = map[string]bool{}
	c.mu.Unlock()

	for _, id := range pending {
		if err := c.replaceItem(ctx, id); err != nil {
			c.logger.Warn("重放待更新知识项向量失败", zap.String("item_id", id), zap.Error(err))
		}
	}
	return nil
}

func indexVectorRows(rows []*vectorRow) map[string][]int {
	byItem := make(map[string][]int, len(rows)/4+1)
	for i, r := range rows {
		if r == nil {
			continue
		}
		byItem[r.itemID] = append(byItem[r.itemID], i)
	}
	return byItem
}

type rawVecRow struct {
	chunkID, itemID, chunkText, embeddingJSON, subIndexes, model, category, title string
	chunkIndex, dim                                                               int
}

// fetchRows 从 DB 拉取并并行解码（JSON 解析 + 归一化）；itemID 为空表示全量。
func (c *vectorCache) fetchRows(ctx context.Context, itemID string) ([]*vectorRow, error) {
	q := `SELECT e.id, e.item_id, e.chunk_index, e.chunk_text, e.embedding, e.sub_indexes, e.embedding_model, e.embedding_dim, i.category, i.title
FROM knowledge_embeddings e
JOIN knowledge_base_items i ON e.item_id = i.id`
	var args []interface{}
	if itemID != "" {
		q += ` WHERE e.item_id = ?`
		args = append(args, itemID)
	}
	sqlRows, err := c.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer sqlRows.Close()

	workers := runtime.GOMAXPROCS(0)
	if workers < 2 {
		workers = 2
	}
	const batchSize = 256
	in := make(chan []rawVecRow, workers)
	out := make(chan []*vectorRow, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for batch := range in {
				dec := make([]*vectorRow, 0, len(batch))
				for _, rr := range batch {
					if vr := decodeVectorRow(rr); vr != nil {
						dec = append(dec, vr)
					}
				}
				out <- dec
			}
		}()
	}
	go func() {
		wg.Wait()
		close(out)
	}()

	produceErr := make(chan error, 1)
	go func() {
		defer close(in)
		batch := make([]rawVecRow, 0, batchSize)
		flush := func() {
			if len(batch) == 0 {
				return
			}
			in <- batch
			batch = make([]rawVecRow, 0, batchSize)
		}
		for sqlRows.Next() {
			if ctx.Err() != nil {
				produceErr <- ctx.Err()
				return
			}
			var rr rawVecRow
			if err := sqlRows.Scan(&rr.chunkID, &rr.itemID, &rr.chunkIndex, &rr.chunkText, &rr.embeddingJSON, &rr.subIndexes, &rr.model, &rr.dim, &rr.category, &rr.title); err != nil {
				continue
			}
			batch = append(batch, rr)
			if len(batch) >= batchSize {
				flush()
			}
		}
		flush()
		produceErr <- sqlRows.Err()
	}()

	var rows []*vectorRow
	for dec := range out {
		rows = append(rows, dec...)
	}
	if err := <-produceErr; err != nil {
		return nil, err
	}
	return rows, nil
}

func decodeVectorRow(r rawVecRow) *vectorRow {
	var vec []float32
	if err := json.Unmarshal([]byte(r.embeddingJSON), &vec); err != nil {
		return nil
	}
	if len(vec) == 0 || (r.dim > 0 && len(vec) != r.dim) {
		return nil
	}
	var norm float64
	for _, v := range vec {
		norm += float64(v) * float64(v)
	}
	if norm == 0 {
		return nil
	}
	inv := float32(1 / math.Sqrt(norm))
	for i := range vec {
		vec[i] *= inv
	}
	return &vectorRow{
		chunkID:    r.chunkID,
		itemID:     r.itemID,
		chunkIndex: r.chunkIndex,
		chunkText:  r.chunkText,
		category:   r.category,
		title:      r.title,
		model:      r.model,
		subIndexes: r.subIndexes,
		vec:        vec,
	}
}

// replaceItem 索引器提交某个 item 的新向量后调用：从 DB 重新加载该 item 并替换缓存。
func (c *vectorCache) replaceItem(ctx context.Context, itemID string) error {
	c.mu.RLock()
	loaded := c.loaded
	c.mu.RUnlock()
	if !loaded {
		c.mu.Lock()
		if !c.loaded {
			c.pending[itemID] = true
			c.mu.Unlock()
			return nil
		}
		c.mu.Unlock()
	}
	rows, err := c.fetchRows(ctx, itemID)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.loaded {
		c.pending[itemID] = true
		return nil
	}
	for _, idx := range c.byItem[itemID] {
		if c.rows[idx] != nil {
			c.rows[idx] = nil
			c.deleted++
		}
	}
	newIdx := make([]int, 0, len(rows))
	for _, r := range rows {
		c.rows = append(c.rows, r)
		newIdx = append(newIdx, len(c.rows)-1)
	}
	if len(newIdx) == 0 {
		delete(c.byItem, itemID)
	} else {
		c.byItem[itemID] = newIdx
	}
	c.compactLocked()
	return nil
}

// removeItem 知识项被删除或向量被清空时调用（更新后重新索引前也会先 remove）。
func (c *vectorCache) removeItem(itemID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.loaded {
		c.pending[itemID] = true
		return
	}
	for _, idx := range c.byItem[itemID] {
		if c.rows[idx] != nil {
			c.rows[idx] = nil
			c.deleted++
		}
	}
	delete(c.byItem, itemID)
	c.compactLocked()
}

func (c *vectorCache) compactLocked() {
	if c.deleted < 4096 || c.deleted*5 < len(c.rows) {
		return
	}
	kept := make([]*vectorRow, 0, len(c.rows)-c.deleted)
	byItem := make(map[string][]int, len(c.byItem))
	for _, r := range c.rows {
		if r == nil {
			continue
		}
		idx := len(kept)
		kept = append(kept, r)
		byItem[r.itemID] = append(byItem[r.itemID], idx)
	}
	c.rows = kept
	c.byItem = byItem
	c.deleted = 0
}

// search 在内存向量上并行做余弦相似度暴力检索（向量均已归一化，相似度=内积）。
func (c *vectorCache) search(ctx context.Context, queryEmbedding []float32, expectedModel, riskType, subIndexFilter string, topK int, threshold float64) ([]vectorHit, error) {
	if err := c.ensureLoaded(ctx); err != nil {
		return nil, err
	}
	if len(queryEmbedding) == 0 {
		return nil, nil
	}
	q := make([]float32, len(queryEmbedding))
	var qNorm float64
	for _, v := range queryEmbedding {
		qNorm += float64(v) * float64(v)
	}
	if qNorm == 0 {
		return nil, nil
	}
	inv := float32(1 / math.Sqrt(qNorm))
	for i, v := range queryEmbedding {
		q[i] = v * inv
	}

	// 检索期间持有读锁：阻止 replaceItem/removeItem 修改 rows 槽位（写操作只会短暂等待）
	c.mu.RLock()
	defer c.mu.RUnlock()
	rows := c.rows
	if len(rows) == 0 || topK <= 0 {
		return nil, nil
	}

	riskTrim := strings.TrimSpace(riskType)
	tag := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(subIndexFilter), " ", ""))

	workers := runtime.GOMAXPROCS(0)
	if workers > len(rows) {
		workers = len(rows)
	}
	if workers < 1 {
		workers = 1
	}
	partSize := (len(rows) + workers - 1) / workers

	results := make([][]vectorHit, workers)
	var canceled atomic.Bool
	var wg sync.WaitGroup
	for wi := 0; wi < workers; wi++ {
		start := wi * partSize
		end := start + partSize
		if end > len(rows) {
			end = len(rows)
		}
		if start >= end {
			continue
		}
		wg.Add(1)
		go func(wi, start, end int) {
			defer wg.Done()
			local := make([]vectorHit, 0, topK)
			for i := start; i < end; i++ {
				if i&2047 == 0 && ctx.Err() != nil {
					canceled.Store(true)
					return
				}
				r := rows[i]
				if r == nil || len(r.vec) != len(q) {
					continue
				}
				if expectedModel != "" && strings.TrimSpace(r.model) != "" && strings.TrimSpace(r.model) != expectedModel {
					continue
				}
				if riskTrim != "" && !strings.EqualFold(strings.TrimSpace(r.category), riskTrim) {
					continue
				}
				if tag != "" {
					stored := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(r.subIndexes), " ", ""))
					if stored != "" && !strings.Contains(","+stored+",", ","+tag+",") {
						continue
					}
				}
				var sim float64
				for j := range q {
					sim += float64(q[j]) * float64(r.vec[j])
				}
				if sim < threshold {
					continue
				}
				if len(local) < topK {
					local = append(local, vectorHit{row: r, similarity: sim})
					continue
				}
				minIdx := 0
				for k := 1; k < len(local); k++ {
					if local[k].similarity < local[minIdx].similarity {
						minIdx = k
					}
				}
				if sim > local[minIdx].similarity {
					local[minIdx] = vectorHit{row: r, similarity: sim}
				}
			}
			results[wi] = local
		}(wi, start, end)
	}
	wg.Wait()
	if canceled.Load() {
		return nil, ctx.Err()
	}

	var merged []vectorHit
	for _, part := range results {
		merged = append(merged, part...)
	}
	for i := 1; i < len(merged); i++ {
		cur := merged[i]
		j := i - 1
		for j >= 0 && merged[j].similarity < cur.similarity {
			merged[j+1] = merged[j]
			j--
		}
		merged[j+1] = cur
	}
	if len(merged) > topK {
		merged = merged[:topK]
	}
	return merged, nil
}
