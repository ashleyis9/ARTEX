package server

// Workspace inheritance for source tasks.
//
// A task created with source_task_ids inherits the source tasks' exploration
// data (facts, findings, activity) through the store, but its workers could
// not see the source tasks' *files*: a worker container mounts only its own
// task directory as /workspace, so data/tasks/<source> is unreachable from
// inside. This copies each source task's workspace into the new task's own
// workspace directory before the first worker starts (see launchTask), so a
// continuation task can read the previous artifacts directly.
//
// The copy is a plain recursive copy made by the panel process (the panel and
// the runner share the same data directory). It never fails task creation:
// every error is logged and the task starts with whatever was copied. Large
// workspaces are trimmed to main/ + uploads/ so continuing a multi-GB task
// (e.g. one with an unpacked ROM) neither stalls creation nor doubles disk
// usage; the per-source cap is ARTEX_INHERIT_WORKSPACE_MAX_MIB (default 2048,
// 0 = unlimited).

import (
	"errors"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	inheritWorkspaceMaxMiBEnv     = "ARTEX_INHERIT_WORKSPACE_MAX_MIB"
	defaultInheritWorkspaceMaxMiB = 2048
)

// runDirNames are the workspace directories a continuation task needs even
// when the source workspace is too large to copy whole: the main agent's run
// directory (main) and the chat uploads (uploads). Both sit at the top level
// of a task workspace (see agent.EnsureRunDir and chatUpload).
var inheritOversizeDirs = []string{"main", "uploads"}

// inheritWorkspaceLimitBytes returns the per-source copy budget in bytes.
// Empty or invalid values fall back to the default; <= 0 means unlimited.
func inheritWorkspaceLimitBytes() int64 {
	raw := strings.TrimSpace(os.Getenv(inheritWorkspaceMaxMiBEnv))
	if raw == "" {
		return defaultInheritWorkspaceMaxMiB << 20
	}
	mib, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		log.Printf("[inherit] %s=%q is not a number; using default %d MiB", inheritWorkspaceMaxMiBEnv, raw, defaultInheritWorkspaceMaxMiB)
		return defaultInheritWorkspaceMaxMiB << 20
	}
	if mib <= 0 {
		return 0
	}
	return mib << 20
}

// inheritSourceWorkspaces copies the workspace files of every source task
// named in t.SourceTaskIDs into t's own workspace directory. Sources are
// applied in the order they were given, so a later source overwrites a file
// of the same name an earlier one left. Errors are logged per source and
// never abort the task.
func (s *Server) inheritSourceWorkspaces(t *Task) {
	if s == nil || s.m == nil || t == nil || len(t.SourceTaskIDs) == 0 {
		return
	}
	base := s.m.dir
	if base == "" {
		return
	}
	dstRoot := filepath.Join(base, "tasks", t.ID)
	limit := inheritWorkspaceLimitBytes()
	for _, srcID := range t.SourceTaskIDs {
		if srcID <= 0 {
			continue
		}
		srcRoot := filepath.Join(base, "tasks", strconv.FormatInt(srcID, 10))
		fi, err := os.Stat(srcRoot)
		if err != nil || !fi.IsDir() {
			log.Printf("[inherit] task %s: source task #%d has no workspace at %s: %v", t.ID, srcID, srcRoot, err)
			continue
		}
		start := time.Now()
		copied, err := inheritWorkspaceTree(srcRoot, dstRoot, limit)
		if err != nil {
			log.Printf("[inherit] task %s: inherit workspace of source task #%d: %v", t.ID, srcID, err)
			continue
		}
		log.Printf("[inherit] task %s: inherited %s from source task #%d in %s", t.ID, copied, srcID, time.Since(start).Round(time.Millisecond))
	}
}

// inheritWorkspaceTree copies srcRoot into dstRoot. When the source tree is
// larger than limit (> 0) it copies only the directories listed in
// inheritOversizeDirs instead of the whole workspace. It returns a short
// description of what was copied, for the log.
func inheritWorkspaceTree(srcRoot, dstRoot string, limit int64) (string, error) {
	if limit > 0 && workspaceSizeExceeds(srcRoot, limit) {
		var names []string
		for _, name := range inheritOversizeDirs {
			src := filepath.Join(srcRoot, name)
			if fi, err := os.Stat(src); err != nil || !fi.IsDir() {
				continue
			}
			if err := copyWorkspaceTree(src, filepath.Join(dstRoot, name)); err != nil {
				return strings.Join(names, ","), err
			}
			names = append(names, name+"/")
		}
		if len(names) == 0 {
			return "nothing (oversize workspace without main/ or uploads/)", nil
		}
		return strings.Join(names, "+") + " only (workspace exceeds the inherit size cap)", nil
	}
	if err := copyWorkspaceTree(srcRoot, dstRoot); err != nil {
		return "", err
	}
	return "the full workspace", nil
}

// workspaceSizeExceeds reports whether the regular files under root add up to
// more than limit bytes. It stops as soon as the limit is crossed. Symlinks
// are not followed and unreadable entries are skipped (best effort: the size
// only chooses between a full and a trimmed copy).
func workspaceSizeExceeds(root string, limit int64) bool {
	var total int64
	exceeded := false
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil || !info.Mode().IsRegular() {
			return nil
		}
		total += info.Size()
		if total > limit {
			exceeded = true
			return fs.SkipAll
		}
		return nil
	})
	return exceeded
}

// copyWorkspaceTree copies the tree at src into dst, creating dst when it does
// not exist. Existing files in dst are overwritten and directories merged, like
// `cp -a src/. dst/`. File modes and (on Unix) ownership are preserved so the
// unprivileged worker user can still read files the source worker created.
func copyWorkspaceTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := dst
		if rel != "." {
			target = filepath.Join(dst, rel)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.Type()&os.ModeSymlink != 0:
			link, err := os.Readlink(p)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o775); err != nil {
				return err
			}
			if err := removeExisting(target); err != nil {
				return err
			}
			if err := os.Symlink(link, target); err != nil {
				return err
			}
			preserveWorkspaceOwner(target, info, true)
			return nil
		case info.IsDir():
			if err := os.MkdirAll(target, 0o775); err != nil {
				return err
			}
			_ = os.Chmod(target, info.Mode().Perm())
			preserveWorkspaceOwner(target, info, false)
			return nil
		case info.Mode().IsRegular():
			return copyWorkspaceFile(p, target, info)
		default:
			return nil // sockets, named pipes and devices are not copied
		}
	})
}

// removeExisting deletes target if present so a stale file or symlink left by
// an earlier copy cannot block (or redirect) the write. A missing target is fine.
func removeExisting(target string) error {
	if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func copyWorkspaceFile(src, dst string, info os.FileInfo) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o775); err != nil {
		return err
	}
	if err := removeExisting(dst); err != nil {
		// A directory where a file is expected (or a non-empty one) is not a
		// blocker for the copy: replace it like cp -a would.
		if rmErr := os.RemoveAll(dst); rmErr != nil {
			return err
		}
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, info.Mode().Perm()|0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	_ = os.Chmod(dst, info.Mode().Perm())
	preserveWorkspaceOwner(dst, info, false)
	_ = os.Chtimes(dst, info.ModTime(), info.ModTime())
	return nil
}
