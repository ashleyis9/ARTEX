//go:build !unix

package server

import "os"

// preserveWorkspaceOwner is a no-op on platforms without numeric file owners.
func preserveWorkspaceOwner(string, os.FileInfo, bool) {}
