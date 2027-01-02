//go:build unix

package server

import (
	"os"
	"syscall"
)

// preserveWorkspaceOwner copies the source file's uid/gid onto dst after an
// inherited-workspace copy. Worker containers run as an unprivileged uid
// (10001), so a file that keeps its original owner stays readable to them
// even when its mode is owner-only. Best effort: a non-root panel process may
// not be allowed to chown to another uid, and that is not an error.
func preserveWorkspaceOwner(dst string, info os.FileInfo, symlink bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return
	}
	if symlink {
		_ = os.Lchown(dst, int(st.Uid), int(st.Gid))
		return
	}
	_ = os.Chown(dst, int(st.Uid), int(st.Gid))
}
