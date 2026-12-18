//go:build darwin

package httpapi

import (
	"errors"
	"syscall"

	"golang.org/x/sys/unix"
)

// renameatNoReplaceSys is renameatx_np with RENAME_EXCL.
// errNoReplaceUnsupported stands for a filesystem without it.
func renameatNoReplaceSys(oldDir int, oldName string, newDir int, newName string) error {
	err := unix.RenameatxNp(oldDir, oldName, newDir, newName, unix.RENAME_EXCL)
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOTSUP) {
		return errNoReplaceUnsupported
	}
	return err
}
