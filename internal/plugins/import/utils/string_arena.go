package utils

import "unsafe"

// stringArena packs detached summary strings into a single contiguous backing
// buffer so cached export syntax never aliases a SourceFile's text buffer.
type stringArena struct {
	buf []byte
}

func newStringArena(size int) stringArena {
	if size <= 0 {
		return stringArena{}
	}
	return stringArena{buf: make([]byte, 0, size)}
}

func (a *stringArena) intern(s string) string {
	if s == "" {
		return ""
	}
	if s == defaultExportName {
		return defaultExportName
	}
	if len(a.buf)+len(s) > cap(a.buf) {
		a.buf = make([]byte, 0, max(cap(a.buf)*2, len(s)))
	}
	start := len(a.buf)
	a.buf = append(a.buf, s...)
	return unsafe.String(&a.buf[start], len(s))
}
