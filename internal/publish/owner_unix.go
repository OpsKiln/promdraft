//go:build unix

package publish

import (
	"io/fs"
	"os"
	"syscall"
)

// keepOwner gives the new file the owner of the old one.
func keepOwner(root *os.Root, name string, old fs.FileInfo) bool {
	want, ok := old.Sys().(*syscall.Stat_t)
	if !ok {
		return true
	}
	info, err := root.Lstat(name)
	if err != nil {
		return false
	}
	if got, ok := info.Sys().(*syscall.Stat_t); ok && got.Uid == want.Uid && got.Gid == want.Gid {
		return true
	}
	return root.Lchown(name, int(want.Uid), int(want.Gid)) == nil
}
