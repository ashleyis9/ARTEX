package selfimprove

// file_sink.go 账本的持久化后端：追加写 JSONL 文件（append-only，进程重启后账本不丢）。
// 写失败只记日志不阻塞主流程（自我改进的留痕不能反过来拖垮流水线）。

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"go.uber.org/zap"
)

// fileSinkMaxBytes 账本文件轮转阈值（默认 10MB）：超过后写满时把文件截断为「最近一半」。
// 解决心跳/扫描每轮写一条导致文件无限增长的问题（只保留较新的记录；内存环形账本另有上限）。
const fileSinkMaxBytes = 10 << 20

// FileSink 把每条 Record 作为一行 JSON 追加到文件。
type FileSink struct {
	mu   sync.Mutex
	path string
	f    *os.File
	log  *zap.Logger
	// size 当前文件大小（我们自己写时递增；启动时由 Stat 初始化）。
	size int64
	// maxBytes 轮转阈值；<=0 用 fileSinkMaxBytes。
	maxBytes int64
}

// NewFileSink 打开（不存在则创建）JSONL 账本文件；失败返回 nil（调用方可忽略）。
func NewFileSink(path string, logger *zap.Logger) *FileSink {
	if logger == nil {
		logger = zap.NewNop()
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		_ = os.MkdirAll(dir, 0o755)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		logger.Warn("selfimprove 账本文件打开失败，账本仅保留内存", zap.String("path", path), zap.Error(err))
		return nil
	}
	var size int64
	if st, serr := f.Stat(); serr == nil {
		size = st.Size()
	}
	return &FileSink{path: path, f: f, log: logger, size: size, maxBytes: fileSinkMaxBytes}
}

// Append 写一条记录（一行 JSON）。
func (s *FileSink) Append(r Record) {
	if s == nil || s.f == nil {
		return
	}
	b, err := json.Marshal(r)
	if err != nil {
		return
	}
	b = append(b, '\n')
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f == nil {
		return
	}
	if n, err := s.f.Write(b); err != nil {
		if s.log != nil {
			s.log.Warn("selfimprove 账本写入失败", zap.String("path", s.path), zap.Error(err))
		}
	} else {
		s.size += int64(n)
	}
	if s.maxBytes > 0 && s.size > s.maxBytes {
		s.rotateLocked()
	}
}

// rotateLocked 轮转：把文件截断为「最近 maxBytes/2 字节」（从某个换行处开始，保证仍是合法 JSONL）。
// 调用方已持锁。
func (s *FileSink) rotateLocked() {
	keep := s.maxBytes / 2
	data, err := os.ReadFile(s.path)
	if err != nil || int64(len(data)) <= keep {
		return
	}
	tail := data[int64(len(data))-keep:]
	// 跳到下一个完整行的开头（保证第一行是完整 JSON 记录）
	if i := bytes.IndexByte(tail, '\n'); i >= 0 && i+1 < len(tail) {
		tail = tail[i+1:]
	} else {
		tail = nil
	}
	if err := s.f.Close(); err != nil {
		if s.log != nil {
			s.log.Warn("selfimprove 账本轮转关闭失败", zap.Error(err))
		}
	}
	nf, err := os.OpenFile(s.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		if s.log != nil {
			s.log.Warn("selfimprove 账本轮转重开失败", zap.Error(err))
		}
		s.f = nil
		return
	}
	s.f = nf
	// 先把保留的尾部写回；然后重新打开为追加模式（复用原 fd 以 O_TRUNC 打开后是偏移 0，写入 tail 后继续追加）
	if len(tail) > 0 {
		_, _ = s.f.Write(tail)
	}
	s.size = int64(len(tail))
	if s.log != nil {
		s.log.Info("selfimprove 账本已轮转（截断保留最近一半）", zap.String("path", s.path), zap.Int64("keep_bytes", s.size))
	}
}

// Close 关闭文件。
func (s *FileSink) Close() {
	if s == nil || s.f == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.f.Close()
	s.f = nil
}
