//go:build linux

package httpapi

import (
	"errors"
	"syscall"

	"golang.org/x/sys/unix"
)

// renameatNoReplaceSys is renameat2 with RENAME_NOREPLACE.
// errNoReplaceUnsupported stands for a filesystem (or a kernel) without it.
func renameatNoReplaceSys(oldDir int, oldName string, newDir int, newName string) error {
	err := unix.Renameat2(oldDir, oldName, newDir, newName, unix.RENAME_NOREPLACE)
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOSYS) || errors.Is(err, syscall.EOPNOTSUPP) {
		return errNoReplaceUnsupported
	}
	return err
}
