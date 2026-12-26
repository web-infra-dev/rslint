//go:build !unix

package program

import "io/fs"

func isSingleHardLink(fs.FileInfo) bool {
	return false
}
