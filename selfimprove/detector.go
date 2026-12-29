package selfimprove

// detector.go 去重 + 指数退避 + 尝试上限黑名单 + 速率闸。
// 事后扫与手动 observe 都走这里，指纹 = (taskID, signal, 归一化 reason)。

import (
	"sync"
	"time"
)

type DetectorConfig struct {
	BackoffBase time.Duration
	BackoffMax  time.Duration
	MaxAttempts int
	RateMax     int
	RateWindow  time.Duration
}

func DefaultDetectorConfig() DetectorConfig {
	return DetectorConfig{
		BackoffBase: 10 * time.Minute,
		BackoffMax:  2 * time.Hour,
		MaxAttempts: 3,
		RateMax:     10,
		RateWindow:  10 * time.Minute,
	}
}

type gapState struct {
	attempts     int
	nextEligible time.Time
	blacklisted  bool
	lastSeen     time.Time
}

// Detector 检测器。并发安全。
type Detector struct {
	mu          sync.Mutex
	cfg         DetectorConfig
	states      map[string]*gapState
	windowStart time.Time
	windowCount int
}

func NewDetector(cfg DetectorConfig) *Detector {
	if cfg.BackoffBase <= 0 || cfg.MaxAttempts <= 0 {
		cfg = DefaultDetectorConfig()
	}
	return &Detector{cfg: cfg, states: make(map[string]*gapState)}
}

// OnSignal 返回要处理的 gap，或 nil（非能力信号 / 退避中 / 黑名单 / 速率超限）。
// second 为 true 表示被抑制（供账本记录原因）。
func (d *Detector) OnSignal(taskID, signal, reason string) (gap *CapabilityGap, suppressed string) {
	if !IsCapabilitySignal(signal) {
		return nil, ""
	}
	id := Fingerprint(taskID, signal, reason)
	now := time.Now()

	d.mu.Lock()
	defer d.mu.Unlock()

	st := d.states[id]
	if st == nil {
		st = &gapState{}
		d.states[id] = st
	}
	st.lastSeen = now

	if st.blacklisted {
		return nil, "blacklist"
	}
	if now.Before(st.nextEligible) {
		return nil, "backoff"
	}
	if !d.allowRateLocked(now) {
		return nil, "rate"
	}
	st.attempts++
	st.nextEligible = now.Add(d.backoffFor(st.attempts))
	if st.attempts > d.cfg.MaxAttempts {
		st.blacklisted = true
		return nil, "blacklist"
	}
	return &CapabilityGap{ID: id, TaskID: taskID, Signal: signal, Reason: reason, At: now}, ""
}

// IsBlacklisted 4a: 只读查询该 gap 是否已被 detector 拉黑（尝试上限用尽）。
func (d *Detector) IsBlacklisted(id string) bool {
	if d == nil {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.states[id]
	return st != nil && st.blacklisted
}

// MarkResult 处理结束后回报结果。成功=该缺口已补上，清状态。
func (d *Detector) MarkResult(id string, success bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if success {
		delete(d.states, id)
	}
}

func (d *Detector) backoffFor(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	b := d.cfg.BackoffBase
	for i := 1; i < attempts; i++ {
		b *= 2
		if b >= d.cfg.BackoffMax {
			return d.cfg.BackoffMax
		}
	}
	if b > d.cfg.BackoffMax {
		b = d.cfg.BackoffMax
	}
	return b
}

func (d *Detector) allowRateLocked(now time.Time) bool {
	if d.windowStart.IsZero() || now.Sub(d.windowStart) >= d.cfg.RateWindow {
		d.windowStart = now
		d.windowCount = 0
	}
	if d.windowCount >= d.cfg.RateMax {
		return false
	}
	d.windowCount++
	return true
}

// Blacklisted 返回当前黑名单里的缺口指纹。
func (d *Detector) Blacklisted() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]string, 0)
	for id, st := range d.states {
		if st.blacklisted {
			out = append(out, id)
		}
	}
	return out
}

// States 返回抑制状态概况（给 status/UI 看）。
func (d *Detector) States() map[string]string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make(map[string]string, len(d.states))
	for id, st := range d.states {
		switch {
		case st.blacklisted:
			out[id] = "blacklist"
		case time.Now().Before(st.nextEligible):
			out[id] = "backoff"
		default:
			out[id] = "ok"
		}
	}
	return out
}
