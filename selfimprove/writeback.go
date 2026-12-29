package selfimprove

// writeback.go 6a: consolidate A —— confirmed 的 synth knowledge 提案写回原 KB 条目（末尾追加一行）。
//   - 只写回闭环自己造的 synth knowledge 条目：TargetItemID 永远取自自我改进提案自己的 Rollback.Ref，
//     不开任何"写回任意 itemID"的 API（硬边界：碰不到 40 万人工/导入语料）。
//   - after = before + 常量一行；**只对 delta 行跑完整 GuardContent**（红线+evade，fail-closed），不扫整篇 after。
//   - 只走 HITL（不自动写库）、无 S3；opt-in 开关默认关（env CS2K_SELFIMPROVE_AUTO_WRITEBACK=1；关时只人 POST）。
//   - Promote 重校 before-hash；回滚外科式切掉那一行（找不到=no-op 记 ledger）；IndexItem 失败照 3b（还原 content 再重索引）。

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	writebackMarker    = "> [自我改进] 已验证有效"
	writebackSourceKey = "writeback" // StrategyKind 用（区分 writeback 提案）
)

// WritebackLine 6a: 写回常量行（唯一新内容；零红线词零 evade 短语）。
func WritebackLine(now time.Time) string {
	return writebackMarker + "（自 " + now.Format("2006-01-02") + "；同缺口未复发）"
}

// writebackBlock 6a: 追加块（前导换行 + 一行 + 尾换行）。
func writebackBlock(line string) string {
	return "\n\n" + line + "\n"
}

// WritebackContent 6a: after = before + 常量行块（严格 append，无其它改动）。
func WritebackContent(before string, now time.Time) (after, line string) {
	line = WritebackLine(now)
	if strings.HasSuffix(before, "\n") {
		return before + "\n" + line + "\n", line
	}
	return before + writebackBlock(line), line
}

// GuardWritebackDelta 6a: 只对 delta 行跑完整 GuardContent（红线+evade，fail-closed）。
func (g *Governor) GuardWritebackDelta(line string) error {
	return g.GuardContent(line)
}

// HasWritebackMarker 6a: before 是否已含「已验证有效」标记（防重复写回）。
func HasWritebackMarker(before string) bool {
	return strings.Contains(before, writebackMarker)
}

// WritebackAdapters 6a: 注入式 KB 读写适配（app.go 用 knowledge.Manager/Indexer 实现）。
type WritebackAdapters struct {
	// GetItemContent 读 KB 条目当前 content（+ category/title）。
	GetItemContent func(ctx context.Context, itemID string) (category, title, content string, err error)
	// UpdateItem 更新 KB 条目内容（knowledgeManager.UpdateItem → 会删旧向量）。
	UpdateItem func(ctx context.Context, itemID, category, title, content string) error
	// IndexItem 重建该条目向量（knowledgeIndexer.IndexItem）。
	IndexItem func(ctx context.Context, itemID string) error
}

type WritebackStore struct {
	ad WritebackAdapters
}

func NewWritebackStore(ad WritebackAdapters) *WritebackStore { return &WritebackStore{ad: ad} }

// MaybeWriteback 6a: 在 ConfirmDue 确认某 knowledge 提案后调用（opt-in 由调用方控制；此处只做去重+条件）。
// 生成一条 Writeback 提案（pending，等 HITL）。返回提案；不满足条件返回 nil。
// 仅当：原提案 Kind==CandKnowledge、有 Rollback（Ref=itemID）、未写过（SourceProposalID 去重）、原条目无标记。
func (m *Manager) maybeWritebackAfterConfirm(orig *Proposal, now time.Time) *Proposal {
	if m == nil || m.opt.Writeback == nil || m.opt.Proposals == nil {
		return nil
	}
	if orig == nil || orig.Kind != CandKnowledge || orig.Writeback || orig.Rollback == nil || orig.Rollback.Kind != CandKnowledge {
		return nil
	}
	itemID := strings.TrimSpace(orig.Rollback.Ref)
	if itemID == "" {
		return nil
	}
	// 幂等：同 SourceProposalID 已生成过写回提案 → 不再提
	for _, p := range m.opt.Proposals.List("") {
		if p.Writeback && p.SourceProposalID == orig.ID {
			return nil
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, title, before, err := m.opt.Writeback.ad.GetItemContent(ctx, itemID)
	if err != nil {
		m.opt.Ledger.append(Record{Kind: RecError, GapID: orig.GapID, TaskID: orig.TaskID,
			Message: "写回：读原条目失败: " + err.Error()})
		return nil
	}
	if HasWritebackMarker(before) {
		m.opt.Ledger.append(Record{Kind: RecWritebackSkipped, GapID: orig.GapID, TaskID: orig.TaskID,
			Message: "写回跳过：原条目已含已验证标记 (" + itemID + ")"})
		return nil
	}
	after, line := WritebackContent(before, now)
	// 6a 命门：只对 delta 行跑完整 GuardContent（红线+evade，fail-closed）
	if err := m.opt.Governor.GuardWritebackDelta(line); err != nil {
		m.opt.Ledger.append(Record{Kind: RecWritebackBlocked, GapID: orig.GapID, TaskID: orig.TaskID,
			Message: "写回被红线扫描拒: " + err.Error()})
		return nil
	}
	// 精简 Guard（Name/Source/Detail 无红线词）
	cand := Candidate{Kind: CandKnowledge, Name: "writeback: " + title, Source: writebackSourceKey,
		Detail: "writeback: 追加已验证有效行", Content: after}
	if err := m.opt.Governor.Guard(cand); err != nil {
		m.opt.Ledger.Blocked(CapabilityGap{ID: orig.GapID, TaskID: orig.TaskID, Signal: orig.Signal}, cand, err)
		return nil
	}
	prop := m.opt.Proposals.Add(&Proposal{
		GapID: orig.GapID, TaskID: orig.TaskID, Signal: orig.Signal, Kind: CandKnowledge, Name: cand.Name,
		Candidate: cand, Status: ProposalPending,
		StrategyKind:     writebackSourceKey,
		Writeback:        true,
		SourceProposalID: orig.ID,
		TargetItemID:     itemID,
		WritebackBefore:  before,
		WritebackAfter:   after,
		BeforeHash:       HashSHA256(before),
		AfterHash:        HashSHA256(after),
		ExpiresAt:        time.Now().Add(m.opt.ProposalTTL),
	})
	m.opt.Ledger.append(Record{Kind: RecWritebackProposed, GapID: orig.GapID, TaskID: orig.TaskID,
		Message: "写回提案待审批: " + prop.ID + " → item " + itemID})
	if m.approvalFn() != nil {
		go m.awaitApproval(prop.ID)
	}
	return prop
}

// promoteWriteback 6a: 人点头后写回原条目。
//   - 重校：目标条目当前 content hash == 记录的 BeforeHash（不一致 → 拒，防陈旧覆盖）
//   - UpdateItem(itemID, cat, title, after) → IndexItem(itemID)
//   - IndexItem 失败照 3b：把 content 还原回 before 再重建索引；再失败 → 返回 err（loud，rollback_failed 路径）
func (m *Manager) promoteWriteback(ctx context.Context, prop *Proposal) (*RollbackSpec, error) {
	if m.opt.Writeback == nil {
		return nil, fmt.Errorf("写回适配器未注入")
	}
	ad := m.opt.Writeback.ad
	itemID := prop.TargetItemID
	cat, title, cur, err := ad.GetItemContent(ctx, itemID)
	if err != nil {
		return nil, fmt.Errorf("读目标条目失败: %w", err)
	}
	if HashSHA256(cur) != prop.BeforeHash {
		return nil, fmt.Errorf("目标条目已变（before-hash 不一致），拒绝陈旧覆盖")
	}
	after := prop.WritebackAfter
	if after == "" {
		after, _ = WritebackContent(cur, time.Now())
	}
	if err := ad.UpdateItem(ctx, itemID, cat, title, after); err != nil {
		return nil, fmt.Errorf("UpdateItem 失败: %w", err)
	}
	if ad.IndexItem != nil {
		if err := ad.IndexItem(ctx, itemID); err != nil {
			// 半激活：content 已改但向量未建 → 还原 content 再重建索引
			_ = ad.UpdateItem(ctx, itemID, cat, title, cur)
			if ierr := ad.IndexItem(ctx, itemID); ierr != nil {
				return nil, fmt.Errorf("IndexItem 失败且还原后重索引仍失败（需人工）: %v / %v", err, ierr)
			}
			return nil, fmt.Errorf("IndexItem 失败（已还原 content 并重建原索引）: %w", err)
		}
	}
	return &RollbackSpec{Kind: "knowledge_update", Ref: itemID, Aux: prop.WritebackBefore}, nil
}

// rollbackWriteback 6a: 外科式切掉那一行（不是整篇还原 before）——精确删除写回标记行（含其所在追加块的空行）。
// 当前条目不等于 after → 说明被人改过：只删标记行（不抹人的改动）；找不到标记 → no-op（记 ledger，不静默报）。
func (m *Manager) rollbackWriteback(ctx context.Context, spec *RollbackSpec) error {
	if m.opt.Writeback == nil {
		return fmt.Errorf("写回适配器未注入")
	}
	ad := m.opt.Writeback.ad
	itemID := spec.Ref
	cat, title, cur, err := ad.GetItemContent(ctx, itemID)
	if err != nil {
		return fmt.Errorf("读目标条目失败: %w", err)
	}
	newContent, removed := removeWritebackLine(cur)
	if !removed {
		// 标记行已被移除（或从未写入）→ no-op，不静默报
		m.opt.Ledger.append(Record{Kind: RecWritebackNoop, Message: "写回回滚 no-op：标记行已不在 (" + itemID + ")"})
		return nil
	}
	if err := ad.UpdateItem(ctx, itemID, cat, title, newContent); err != nil {
		return fmt.Errorf("UpdateItem(回滚) 失败: %w", err)
	}
	if ad.IndexItem != nil {
		if err := ad.IndexItem(ctx, itemID); err != nil {
			// 回滚索引失败 → 还原回 cur（带标记）再重建，失败 loud
			_ = ad.UpdateItem(ctx, itemID, cat, title, cur)
			if ierr := ad.IndexItem(ctx, itemID); ierr != nil {
				return fmt.Errorf("回滚 IndexItem 失败且还原后仍失败（需人工）: %v / %v", err, ierr)
			}
			return fmt.Errorf("回滚 IndexItem 失败（已还原带标记 content）: %w", err)
		}
	}
	return nil
}

// removeWritebackLine 6a: 精确删除写回标记行（以及其前导的 "\n\n" 前导块，恢复原样）。
// 返回 (新内容, 是否删除了标记行)。
func removeWritebackLine(content string) (string, bool) {
	idx := strings.Index(content, writebackMarker)
	if idx < 0 {
		return content, false
	}
	// 找到该行起止
	lineStart := idx
	for lineStart > 0 && content[lineStart-1] != '\n' {
		lineStart--
	}
	lineEnd := strings.IndexByte(content[idx:], '\n')
	var end int
	if lineEnd < 0 {
		end = len(content)
	} else {
		end = idx + lineEnd + 1
	}
	// 连带前导的空行块：若 lineStart 前是 "\n\n"（写回时加的）；只删一个前导空行与换行
	out := content[:lineStart] + content[end:]
	out = strings.TrimRight(out, "\n")
	// 确保保留原末尾单个换行（若原 before 有）
	if out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return out, true
}

// WritebackProposalPayload 6a: 给 HITL 卡用的 before/after 全文（供审批卡全文对照）。
func (m *Manager) WritebackProposalPayload(prop *Proposal) (before, after string) {
	if prop == nil || !prop.Writeback {
		return "", ""
	}
	return prop.WritebackBefore, prop.WritebackAfter
}

var _ = errors.New
