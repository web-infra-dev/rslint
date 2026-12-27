//go:build unix

// cspell:ignore Nlink

package program

import (
	"io/fs"
	"syscall"
)

func isSingleHardLink(info fs.FileInfo) bool {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return stat.Nlink == 1
	}
	return false
}
