//go:build linux

package repo

import (
	"os"
	"syscall"
)

// openStudyInRoot opens rel under root without blocking on FIFOs/special nodes.
func openStudyInRoot(root *os.Root, rel string) (*os.File, error) {
	return root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}
