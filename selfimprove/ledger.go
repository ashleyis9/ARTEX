package selfimprove

// ledger.go 审计留痕（append-only，无删改方法）。

import (
	"encoding/json"
	"os"
	"sync"
	"time"
)

type RecordKind string

const (
	RecSuggest      RecordKind = "suggest"        // L1: 诊断+找到候选，摆给人的建议
	RecBlocked      RecordKind = "blocked"        // governor 硬拒（红线/规避）
	RecNoCandidate  RecordKind = "no_candidate"   // 查找为空
	RecStrategyHit  RecordKind = "strategy_hit"   // tool not allowed：被策略挡（非能力缺口，只记账）
	RecGate         RecordKind = "gate"           // 去重/退避/黑名单/速率闸抑制
	RecScan         RecordKind = "scan"           // 扫描器一轮摘要（可选）
	RecError        RecordKind = "error"          // 异常路径
	RecObserve      RecordKind = "observe"        // 手动 observe 测试
	// 2b 闭环
	RecSynth         RecordKind = "synth"          // synth 生成新候选
	RecStaged        RecordKind = "staged"         // acquirer 暂存
	RecProved        RecordKind = "proved"         // prover 结论（通过/不过/基建错）
	RecProposal      RecordKind = "proposal"       // 待审批提案已建
	RecPromoted      RecordKind = "promoted"       // 已激活
	RecRejected      RecordKind = "rejected"       // 人工拒绝
	RecExpired       RecordKind = "expired"        // TTL 过期自动丢弃
	RecRolledBack    RecordKind = "rolled_back"    // 已回滚
	RecRollbackFailed RecordKind = "rollback_failed" // 回滚失败（需人工）
	RecIneffective   RecordKind = "ineffective"    // 纳入后同 gap 复发 → 纳入无效+拉黑
	RecConfirmed     RecordKind = "confirmed"      // 3a-3: promoted 过确认窗未复发 → 确认有效（只记账，不写库）
	// 3c 策略层
	RecStrategySuggested RecordKind = "strategy_suggested" // S1 只建议：已过 GuardStrategyContent，只记 ledger（不建提案）
	RecStrategyBlocked   RecordKind = "strategy_blocked"   // 策略被 Guard/GuardStrategyContent/白名单 硬拒
	RecStrategyApplied   RecordKind = "strategy_applied"   // 策略已激活（写文件 + 备份）
	RecStrategyRolledBack RecordKind = "strategy_rolled_back"
	RecStrategyAuto       RecordKind = "strategy_auto" // 4a: 启发式自动提策略（提了/跳过/失败）
	// 6a consolidate A 写回
	RecWritebackProposed RecordKind = "writeback_proposed"
	RecWritebackSkipped  RecordKind = "writeback_skipped"
	RecWritebackBlocked  RecordKind = "writeback_blocked"
	RecWritebackNoop     RecordKind = "writeback_noop"
	// 7a skill 自动合成
	RecSkillSynth   RecordKind = "skill_synth"
	RecSkillSkipped RecordKind = "skill_skipped"
	RecSkillBlocked RecordKind = "skill_blocked"
	// 7b skill LLM 润色
	RecSkillLLMUsed     RecordKind = "skill_llm_used"
	RecSkillLLMFallback RecordKind = "skill_llm_fallback"
	// 7c 外部查找源
	RecExternal RecordKind = "external"
)

// Record 一条审计记录。
type Record struct {
	Seq     uint64     `json:"seq"`
	At      time.Time  `json:"at"`
	Kind    RecordKind `json:"kind"`
	GapID   string     `json:"gap_id,omitempty"`
	TaskID  string     `json:"task_id,omitempty"`
	Message string     `json:"message"`
	Cand    *Candidate `json:"candidate,omitempty"`
}

// Sink 可选的持久化后端。
type Sink interface{ Append(Record) }

// Ledger 线程安全的 append-only 审计账本 + 内存环形缓冲。
type Ledger struct {
	mu   sync.Mutex
	seq  uint64
	cap  int
	ring []Record
	sink Sink
}

func NewLedger(capacity int) *Ledger {
	if capacity <= 0 {
		capacity = 1024
	}
	return &Ledger{cap: capacity, ring: make([]Record, 0, capacity)}
}

func (l *Ledger) SetSink(s Sink) {
	l.mu.Lock()
	l.sink = s
	l.mu.Unlock()
}

func (l *Ledger) append(r Record) Record {
	l.mu.Lock()
	l.seq++
	r.Seq = l.seq
	if r.At.IsZero() {
		r.At = time.Now()
	}
	if len(l.ring) >= l.cap {
		copy(l.ring, l.ring[1:])
		l.ring = l.ring[:len(l.ring)-1]
	}
	l.ring = append(l.ring, r)
	sink := l.sink
	l.mu.Unlock()
	if sink != nil {
		sink.Append(r)
	}
	return r
}

func (l *Ledger) Suggest(gap CapabilityGap, d Diagnosis, c Candidate) {
	cc := c
	l.append(Record{Kind: RecSuggest, GapID: gap.ID, TaskID: gap.TaskID,
		Message: "建议: [" + d.Kind + "] " + d.Want, Cand: &cc})
}

func (l *Ledger) Blocked(gap CapabilityGap, c Candidate, err error) {
	cc := c
	l.append(Record{Kind: RecBlocked, GapID: gap.ID, TaskID: gap.TaskID,
		Message: "governor 硬拒: " + err.Error(), Cand: &cc})
}

func (l *Ledger) NoCandidate(gap CapabilityGap, query string) {
	l.append(Record{Kind: RecNoCandidate, GapID: gap.ID, TaskID: gap.TaskID,
		Message: "查找为空（信号 " + gap.Signal + "；查询: " + query + "）"})
}

func (l *Ledger) StrategyHit(gap CapabilityGap, tool string) {
	l.append(Record{Kind: RecStrategyHit, GapID: gap.ID, TaskID: gap.TaskID,
		Message: "tool not allowed（被策略/scope/toolguard 挡，≠缺能力，不进采购）: " + tool})
}

func (l *Ledger) Gate(gap CapabilityGap, why string) {
	l.append(Record{Kind: RecGate, GapID: gap.ID, TaskID: gap.TaskID, Message: "抑制: " + why})
}

func (l *Ledger) Errorf(gap CapabilityGap, msg string) {
	l.append(Record{Kind: RecError, GapID: gap.ID, TaskID: gap.TaskID, Message: msg})
}

func (l *Ledger) Scan(gapID, taskID, msg string) {
	l.append(Record{Kind: RecScan, GapID: gapID, TaskID: taskID, Message: msg})
}

func (l *Ledger) Observe(gap CapabilityGap) {
	l.append(Record{Kind: RecObserve, GapID: gap.ID, TaskID: gap.TaskID,
		Message: "手动 observe: 信号 " + gap.Signal + " — " + gap.Reason})
}

// LoadTail 从 JSONL 账本文件尾部回放最近 n 条进内存环（重启后 /ledger 仍能查到历史）。
// 从文件尾往前按块读（不 os.ReadFile 整文件），跨块拼接半截行，凑够 n 条即停；最后反转成升序。
// 也只用于启动时调用一次（并发安全）。
func (l *Ledger) LoadTail(path string, n int) error {
	if l == nil || path == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	size := st.Size()
	if size == 0 {
		return nil
	}
	if n <= 0 {
		n = l.cap
	}
	const chunk = 64 * 1024
	var recs []Record // 倒序（新→旧）
	var carry []byte  // 下一块（更早的块）尾部拼上来的"不完整行"
	pos := size
	for pos > 0 && len(recs) < n {
		readSize := int64(chunk)
		if pos < readSize {
			readSize = pos
		}
		pos -= readSize
		buf := make([]byte, readSize)
		if _, err := f.ReadAt(buf, pos); err != nil {
			return err
		}
		buf = append(buf, carry...)
		// 从后往前切行
		end := len(buf)
		for end > 0 && len(recs) < n {
			i := bytesLastIndexByte(buf[:end], '\n')
			if i < 0 {
				break // 本块内没有完整行，整块留作 carry 等上一块
			}
			line := buf[i+1 : end]
			end = i
			if len(line) == 0 {
				continue
			}
			var r Record
			if json.Unmarshal(line, &r) == nil && r.Kind != "" {
				recs = append(recs, r)
			}
		}
		if end > 0 && len(recs) >= n {
			break
		}
		// 剩余未处理的前缀留作 carry，与更早的块拼接
		carry = append([]byte(nil), buf[:end]...)
	}
	if len(carry) > 0 && len(recs) < n {
		// 文件第一行（无前导换行）：最后尝试解析一次
		var r Record
		if json.Unmarshal(carry, &r) == nil && r.Kind != "" {
			recs = append(recs, r)
		}
	}
	if len(recs) == 0 {
		return nil
	}
	// 反转成升序（旧→新）
	for i, j := 0, len(recs)-1; i < j; i, j = i+1, j-1 {
		recs[i], recs[j] = recs[j], recs[i]
	}
	l.mu.Lock()
	l.ring = recs
	if len(l.ring) > l.cap {
		l.ring = l.ring[len(l.ring)-l.cap:]
	}
	if recs[len(recs)-1].Seq > l.seq {
		l.seq = recs[len(recs)-1].Seq
	}
	l.mu.Unlock()
	return nil
}

// Records 返回最近 limit 条（limit<=0 返回全部），复制切片。
func (l *Ledger) Records(limit int) []Record {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := len(l.ring)
	if limit > 0 && limit < n {
		out := make([]Record, limit)
		copy(out, l.ring[n-limit:])
		return out
	}
	out := make([]Record, n)
	copy(out, l.ring)
	return out
}

// bytesLastIndexByte 简单的从后往前找字节（避免 import bytes 只是为这个）。
func bytesLastIndexByte(b []byte, c byte) int {
	for i := len(b) - 1; i >= 0; i-- {
		if b[i] == c {
			return i
		}
	}
	return -1
}
