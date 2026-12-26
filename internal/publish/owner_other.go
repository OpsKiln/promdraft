//go:build !unix

package publish

import (
	"io/fs"
	"os"
)

func keepOwner(*os.Root, string, fs.FileInfo) bool { return true }
