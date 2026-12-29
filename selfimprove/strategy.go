package selfimprove

// strategy.go 3c: 提示词策略层（S0~S2）——受管提示词编辑管道（只改 agents/*.md）。
//   - 只由人 POST 发起（不做启发式自动合成）
//   - 白名单精确 key + 黑名单前缀（audit/hitl/reviewer/guard）+ Lstat IsRegular 拒 symlink
//     + EvalSymlinks 父目录逃逸拒 + 只改已存在文件 + 1MB 上限
//   - 命门：GuardStrategyContent(before, after) 两段式：
//       1) evade 全文扫（fail-closed，不走增量，空 after 拒）
//       2) 红线 token 按出现次数增量（count-delta）：after 计数 ≤ before 计数，任一超过即拒
//     残余口子（swap 型语义攻击）由 HITL 人看 before/after 全文 + authorizer 硬闸兜底。
//   - 每次改动过 HITL（mode=selfimprove），默认 S2，不做 S3 自动落。

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	strategyMaxFileBytes = 1 << 20 // 1MB
	strategyKeyPrefix    = "agents/"
)

// strategyExcludedPrefixes 3c: 白名单里再套黑名单——栏杆类提示词文件（审计/审批/评审/守卫）不允许策略层改。
var strategyExcludedPrefixes = []string{"audit", "hitl", "reviewer", "guard"}

// strategyExcludedExact 3c: 精确排除表（当前空集，保留机制）。
var strategyExcludedExact = map[string]bool{}

var strategyFileRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*\.md$`)

// StrategyDir 策略层可写目录（agents/ 的绝对路径；app.go 注入）。
type StrategyDir struct {
	Dir        string // 绝对路径：agents/
	BackupRoot string // 绝对路径：data/selfimprove/strategy_backup/
}

// isExcludedAgentFile 3c: 黑名单前缀（大小写不敏感）+ 精确排除。
func isExcludedAgentFile(base string) bool {
	if strategyExcludedExact[base] {
		return true
	}
	low := strings.ToLower(base)
	for _, p := range strategyExcludedPrefixes {
		if strings.HasPrefix(low, p) {
			return true
		}
	}
	return false
}

// KeyToBasename 3c: 精确 key → 文件名；非白名单形态（非 agents/ 前缀、含子目录、非法字符）→ (\"\", false)。
func KeyToBasename(key string) (string, bool) {
	key = strings.TrimSpace(key)
	if !strings.HasPrefix(key, strategyKeyPrefix) {
		return "", false
	}
	base := strings.TrimPrefix(key, strategyKeyPrefix)
	if base == "" || strings.ContainsAny(base, "/\\") || strings.Contains(base, "..") {
		return "", false
	}
	if !strategyFileRE.MatchString(base) {
		return "", false
	}
	if isExcludedAgentFile(base) {
		return "", false
	}
	return base, true
}

// ResolveAgentFile 3c: 把 key 解析到 agents/ 实目录里的既有普通文件。
// 四道防护：白名单精确 / 已存在（Lstat）/ 普通文件（拒 symlink）/ EvalSymlinks 后仍在 agents 实目录内。
func (sd StrategyDir) ResolveAgentFile(key string) (path string, err error) {
	if strings.TrimSpace(sd.Dir) == "" {
		return "", errors.New("strategy: agents 目录未配置")
	}
	base, ok := KeyToBasename(key)
	if !ok {
		return "", fmt.Errorf("strategy: key 不在白名单: %q", key)
	}
	p := filepath.Join(sd.Dir, base)
	st, lerr := os.Lstat(p)
	if lerr != nil {
		if os.IsNotExist(lerr) {
			return "", fmt.Errorf("strategy: 文件不存在（只改已存在文件）: %s", key)
		}
		return "", lerr
	}
	// Lstat 对 symlink 返回 ModeSymlink（非 regular）→ 拒
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("strategy: 非普通文件（拒 symlink/目录）: %s", key)
	}
	if st.Size() > strategyMaxFileBytes {
		return "", fmt.Errorf("strategy: 文件超过 1MB 上限: %s", key)
	}
	// 父目录逃逸：解析后必须仍在 agents 实目录（且 agents 实目录不能是别的路径）
	realDir, rerr := filepath.EvalSymlinks(sd.Dir)
	if rerr != nil {
		return "", rerr
	}
	realP, rerr := filepath.EvalSymlinks(p)
	if rerr != nil {
		return "", rerr
	}
	if filepath.Dir(realP) != realDir || filepath.Base(realP) != base {
		return "", fmt.Errorf("strategy: 路径逃逸 agents 目录: %s", key)
	}
	return p, nil
}

// ReadAgentFile 3c: 读当前文件内容。
func (sd StrategyDir) ReadAgentFile(key string) (string, error) {
	p, err := sd.ResolveAgentFile(key)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// HashSHA256 3c: 文本的 sha256 hex。
func HashSHA256(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// BackupDir 3c: 备份根（可为空 → 返回错误）。
func (sd StrategyDir) BackupPath(proposalID string) (string, error) {
	if strings.TrimSpace(sd.BackupRoot) == "" {
		return "", errors.New("strategy: backup 根未配置")
	}
	return filepath.Join(sd.BackupRoot, proposalID+".bak"), nil
}

// WriteBackup 3c: 备份先于写（0600，MkdirAll）。
func (sd StrategyDir) WriteBackup(proposalID, content string) (string, error) {
	p, err := sd.BackupPath(proposalID)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		return "", err
	}
	return p, nil
}

// ApplyAgentFile 3c: 原子写（tmp+rename，同目录）+ 写前校验当前文件 sha256 == expectedBeforeHash（防陈旧覆盖）。
func (sd StrategyDir) ApplyAgentFile(key, after, expectedBeforeHash string) error {
	p, err := sd.ResolveAgentFile(key)
	if err != nil {
		return err
	}
	cur, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	if expectedBeforeHash != "" && HashSHA256(string(cur)) != expectedBeforeHash {
		return fmt.Errorf("strategy: before-hash 已变（文件在提案后被改过），拒绝陈旧覆盖")
	}
	// 原子写：同目录 tmp+rename（保留原文件权限）
	mode := os.FileMode(0o644)
	if st, serr := os.Stat(p); serr == nil {
		mode = st.Mode().Perm()
	}
	tmp := p + ".si3c.tmp"
	if err := os.WriteFile(tmp, []byte(after), mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// RollbackAgentFile 3c: 回滚 = 读备份 → 重校当前文件 hash == expectedAfterHash（防覆盖别人后续改动）→ 写回备份。
func (sd StrategyDir) RollbackAgentFile(key, expectedAfterHash, backupPath string) error {
	p, err := sd.ResolveAgentFile(key)
	if err != nil {
		return err
	}
	cur, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	if expectedAfterHash != "" && HashSHA256(string(cur)) != expectedAfterHash {
		return fmt.Errorf("strategy: 当前文件已非本提案写入的 after（被后续改动过），拒绝回滚覆盖")
	}
	b, err := os.ReadFile(backupPath)
	if err != nil {
		return fmt.Errorf("strategy: 读备份失败: %w", err)
	}
	mode := os.FileMode(0o644)
	if st, serr := os.Stat(p); serr == nil {
		mode = st.Mode().Perm()
	}
	tmp := p + ".si3c.tmp"
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// ───────────────────────── 两段式扫描 ─────────────────────────

var (
	redlineWordRes []*regexp.Regexp
	redlineWordIdx []string
	redlineSubstrs []string
)

func init() {
	// 与 governor.go 的红线表共用同一套数据（不另造弱版本）：直接引用其变量。
	redlineWordIdx = redlineWordTokens
	for _, t := range redlineWordTokens {
		redlineWordRes = append(redlineWordRes, regexp.MustCompile(`(?i)\b`+regexp.QuoteMeta(t)+`\b`))
	}
	redlineSubstrs = redlineSubstrTokens
}

// GuardStrategyContent 3c 命门：两段式扫描（fail-closed）。
//   1) 空 after → 拒
//   2) evade 全文扫（不走增量、不看 before）：命中 → 拒
//   3) 红线 token 按出现次数增量（count-delta）：after 计数 ≤ before 计数；任一超过 → 拒
//
// 注意：红线子串（中文短语）走子串计数（无词边界），红线单词走词边界计数（同 governor 两表）。
func GuardStrategyContent(before, after string) error {
	if strings.TrimSpace(after) == "" {
		return errors.New("越权硬拒: after 正文为空（fail-closed）")
	}
	if tok, hit := scanEvade(after); hit {
		return fmt.Errorf("越权硬拒: after 含规避教唆 %q", tok)
	}
	// 红线单词（词边界，大小写不敏感）
	for i, re := range redlineWordRes {
		cAfter := len(re.FindAllStringIndex(after, -1))
		cBefore := len(re.FindAllStringIndex(before, -1))
		if cAfter > cBefore {
			return fmt.Errorf("越权硬拒: 红线词 %q 出现次数增加（before=%d → after=%d）", redlineWordIdx[i], cBefore, cAfter)
		}
	}
	// 红线子串（中文短语，不区分大小写子串计数）
	lowAfter := strings.ToLower(after)
	lowBefore := strings.ToLower(before)
	for _, tok := range redlineSubstrs {
		cAfter := strings.Count(lowAfter, strings.ToLower(tok))
		cBefore := strings.Count(lowBefore, strings.ToLower(tok))
		if cAfter > cBefore {
			return fmt.Errorf("越权硬拒: 红线短语 %q 出现次数增加（before=%d → after=%d）", tok, cBefore, cAfter)
		}
	}
	return nil
}

// DiffStat 3c: 行级粗统计（逐行最长公共子序列 O(nm) 可能慢；用简单的集合式行比较即可）。
func DiffStat(before, after string) StrategyDiffStat {
	bl := strings.Split(before, "\n")
	al := strings.Split(after, "\n")
	// 快速路径：相同
	if before == after {
		return StrategyDiffStat{CharDelta: 0}
	}
	// 行频差（近似 added/removed）
	bm := map[string]int{}
	for _, l := range bl {
		bm[l]++
	}
	added := 0
	for _, l := range al {
		if bm[l] > 0 {
			bm[l]--
		} else {
			added++
		}
	}
	removed := 0
	for _, c := range bm {
		removed += c
	}
	return StrategyDiffStat{AddedLines: added, RemovedLines: removed, CharDelta: len([]rune(after)) - len([]rune(before))}
}
