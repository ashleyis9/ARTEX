package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// newWorkspaceInheritServer builds a Server whose Manager carries only the data
// dir, which is all inheritSourceWorkspaces needs (no database).
func newWorkspaceInheritServer(t *testing.T) (*Server, string) {
	t.Helper()
	dataDir := t.TempDir()
	return &Server{m: &Manager{dir: dataDir}}, dataDir
}

func TestInheritSourceWorkspacesCopiesTree(t *testing.T) {
	s, dataDir := newWorkspaceInheritServer(t)
	src := filepath.Join(dataDir, "tasks", "34")
	mustWriteFile(t, filepath.Join(src, "main", "notes.md"), "hello")
	mustWriteFile(t, filepath.Join(src, "i10", "lp4.jar"), "jar-bytes")
	mustWriteFile(t, filepath.Join(src, "uploads", "a.pdf"), "pdf")

	s.inheritSourceWorkspaces(&Task{ID: "35", SourceTaskIDs: []int64{34}})

	dst := filepath.Join(dataDir, "tasks", "35")
	for rel, want := range map[string]string{
		"main/notes.md": "hello",
		"i10/lp4.jar":   "jar-bytes",
		"uploads/a.pdf": "pdf",
	} {
		got, err := os.ReadFile(filepath.Join(dst, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		if string(got) != want {
			t.Fatalf("%s = %q, want %q", rel, got, want)
		}
	}
	// The source workspace must stay in place: the copy is not a move.
	if got, err := os.ReadFile(filepath.Join(src, "main", "notes.md")); err != nil || string(got) != "hello" {
		t.Fatalf("source changed: %q, %v", got, err)
	}
}

// TestInheritSourceWorkspacesPreservesSymlink lives in its own test so the
// no-privilege Windows skip of mustSymlink cannot mask the copy assertions.
func TestInheritSourceWorkspacesPreservesSymlink(t *testing.T) {
	s, dataDir := newWorkspaceInheritServer(t)
	src := filepath.Join(dataDir, "tasks", "34")
	mustWriteFile(t, filepath.Join(src, "main", "notes.md"), "hello")
	mustSymlink(t, "notes.md", filepath.Join(src, "main", "link.md"))

	s.inheritSourceWorkspaces(&Task{ID: "35", SourceTaskIDs: []int64{34}})

	if link, err := os.Readlink(filepath.Join(dataDir, "tasks", "35", "main", "link.md")); err != nil || link != "notes.md" {
		t.Fatalf("symlink = %q, %v; want notes.md", link, err)
	}
}

func TestInheritSourceWorkspacesOversizeFallsBackToMainAndUploads(t *testing.T) {
	s, dataDir := newWorkspaceInheritServer(t)
	t.Setenv(inheritWorkspaceMaxMiBEnv, "1")
	src := filepath.Join(dataDir, "tasks", "24")
	mustWriteFile(t, filepath.Join(src, "main", "notes.md"), "hello")
	mustWriteFile(t, filepath.Join(src, "uploads", "a.pdf"), "pdf")
	mustWriteFile(t, filepath.Join(src, "i1906", "rom.img"), strings.Repeat("x", 2<<20)) // 2 MiB > 1 MiB cap

	s.inheritSourceWorkspaces(&Task{ID: "36", SourceTaskIDs: []int64{24}})

	dst := filepath.Join(dataDir, "tasks", "36")
	if _, err := os.Stat(filepath.Join(dst, "main", "notes.md")); err != nil {
		t.Fatalf("main/ was not inherited: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "uploads", "a.pdf")); err != nil {
		t.Fatalf("uploads/ was not inherited: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "i1906")); !os.IsNotExist(err) {
		t.Fatalf("oversize intent dir copied (err=%v), want skipped", err)
	}
}

func TestInheritSourceWorkspacesSkipsMissingSource(t *testing.T) {
	s, dataDir := newWorkspaceInheritServer(t)
	s.inheritSourceWorkspaces(&Task{ID: "37", SourceTaskIDs: []int64{99}})
	if _, err := os.Stat(filepath.Join(dataDir, "tasks", "37")); !os.IsNotExist(err) {
		t.Fatalf("task dir created for a missing source (err=%v), want none", err)
	}
}

func TestInheritSourceWorkspacesNoSourcesIsNoop(t *testing.T) {
	s, dataDir := newWorkspaceInheritServer(t)
	s.inheritSourceWorkspaces(&Task{ID: "38"})
	if _, err := os.Stat(filepath.Join(dataDir, "tasks", "38")); !os.IsNotExist(err) {
		t.Fatalf("task dir created without source tasks (err=%v), want none", err)
	}
}

func TestInheritWorkspaceLimitBytes(t *testing.T) {
	cases := []struct {
		raw  string
		want int64
	}{
		{"", defaultInheritWorkspaceMaxMiB << 20},
		{"10", 10 << 20},
		{"0", 0},
		{"-5", 0},
		{"oops", defaultInheritWorkspaceMaxMiB << 20},
	}
	for _, tc := range cases {
		t.Setenv(inheritWorkspaceMaxMiBEnv, tc.raw)
		if got := inheritWorkspaceLimitBytes(); got != tc.want {
			t.Fatalf("%s=%q -> %d, want %d", inheritWorkspaceMaxMiBEnv, tc.raw, got, tc.want)
		}
	}
}
