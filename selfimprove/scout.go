package selfimprove

// scout.go 查找源聚合：两源（知识库 + 本地 skills）并发查、合并去重、按 Trust 排序；单源失败不阻断。

import (
	"context"
	"sort"
	"sync"
)

// Source 一个查找源适配器。
type Source interface {
	Name() string
	Search(ctx context.Context, d Diagnosis) ([]Candidate, error)
}

type Scout struct {
	mu      sync.RWMutex
	sources []Source
	onErr   func(src string, err error)
}

func NewScout() *Scout { return &Scout{} }

func (s *Scout) Register(src Source) {
	if src == nil {
		return
	}
	s.mu.Lock()
	s.sources = append(s.sources, src)
	s.mu.Unlock()
}

func (s *Scout) SetErrHandler(fn func(string, error)) {
	s.mu.Lock()
	s.onErr = fn
	s.mu.Unlock()
}

// Search 并发查全部源，合并去重排序。单源失败不阻断（走 onErr）。
func (s *Scout) Search(ctx context.Context, d Diagnosis) []Candidate {
	s.mu.RLock()
	srcs := make([]Source, len(s.sources))
	copy(srcs, s.sources)
	onErr := s.onErr
	s.mu.RUnlock()

	var wg sync.WaitGroup
	var mu sync.Mutex
	var all []Candidate

	for _, src := range srcs {
		wg.Add(1)
		go func(src Source) {
			defer wg.Done()
			cands, err := src.Search(ctx, d)
			if err != nil {
				if onErr != nil {
					onErr(src.Name(), err)
				}
				return
			}
			mu.Lock()
			all = append(all, cands...)
			mu.Unlock()
		}(src)
	}
	wg.Wait()
	return dedupRank(all)
}

// OriginName 用于区分两源同名候选的去重键（kind|name|source 已含 source）。
func dedupRank(in []Candidate) []Candidate {
	seen := map[string]bool{}
	out := make([]Candidate, 0, len(in))
	for _, c := range in {
		key := c.Kind + "|" + c.Name + "|" + c.Source
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Trust > out[j].Trust })
	return out
}
