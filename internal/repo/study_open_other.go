//go:build !linux

package repo

import "os"

// openStudyInRoot opens rel under root for platforms without FIFO hang risk in CI.
func openStudyInRoot(root *os.Root, rel string) (*os.File, error) {
	return root.Open(rel)
}
