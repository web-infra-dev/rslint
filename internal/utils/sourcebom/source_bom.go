package sourcebom

import (
	"errors"
	"io"
	"os"
	"runtime"
	"syscall"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/nativepath"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
)

// BOM is U+FEFF encoded in the UTF-8 strings rslint uses for source text.
const BOM = "\uFEFF"

// BOMSource is implemented by a VFS layer that knows whether the text it hands
// out for a path began with a byte order mark. Source text always reaches the
// linter with the mark already removed — ts-go's file reader decodes it away,
// and hostfs.OverlayVFS strips it from caller-supplied content so both shapes
// agree — which leaves the layer that removed it as the only one able to answer.
//
// A wrapping VFS must forward this explicitly. Wrappers embed the vfs.FS
// interface, and interface embedding promotes only that interface's own
// methods.
type BOMSource interface {
	ReadSourceBOM(path string) (bool, error)
}

// SourceHasBOM supplies native rules with their boolean view of the source.
func SourceHasBOM(fileSystem vfs.FS, path string) bool {
	has, err := ReadSourceBOM(fileSystem, path)
	return err == nil && has
}

// SourceFileHasBOM reports whether file's original source began with a Unicode
// byte order mark. Explicit [BOMSource] providers always take precedence
// without touching disk or scanning file.Text(). For filesystems not
// implementing [BOMSource], it avoids reopening unchanged, unmarked ASCII disk
// files whose VFS and disk identity and metadata agree with the decoded text
// length before falling back to reading the file header from disk.
func SourceFileHasBOM(fileSystem vfs.FS, file *ast.SourceFile) bool {
	return sourceFileHasBOM(fileSystem, file, os.Open)
}

func sourceFileHasBOM(fileSystem vfs.FS, file *ast.SourceFile, openFile func(string) (*os.File, error)) bool {
	if fileSystem == nil || file == nil {
		return false
	}
	name := file.FileName()
	path := name.AsString()
	if source, ok := fileSystem.(BOMSource); ok {
		has, err := source.ReadSourceBOM(path)
		return err == nil && has
	}
	if isNetworkPath(path) {
		return false
	}
	if canSkipDiskBOMRead(fileSystem, name.AsPath(), path, file.Text()) {
		return false
	}
	has, err := readDiskBOM(path, openFile)
	return err == nil && has
}

func isNetworkPath(path string) bool {
	return nativepath.IsNetworkPath(path) || nativepath.IsNetworkPath(tspath.NormalizePath(path))
}

func canSkipDiskBOMRead(fileSystem vfs.FS, rootedPath tspath.RootedPath, path string, text string) bool {
	if rootedPath == "" {
		return false
	}
	vfsInfo := fileSystem.Stat(rootedPath)
	if vfsInfo == nil || vfsInfo.Sys() == nil || vfsInfo.Size() != int64(len(text)) {
		return false
	}
	if !sourceIsASCII(text) {
		return false
	}
	diskInfo, err := os.Stat(path)
	return err == nil &&
		os.SameFile(vfsInfo, diskInfo) &&
		vfsInfo.Size() == diskInfo.Size() &&
		vfsInfo.ModTime().Equal(diskInfo.ModTime())
}

func sourceIsASCII(text string) bool {
	for i := range len(text) {
		if text[i] >= 0x80 {
			return false
		}
	}
	return true
}

// ReadSourceBOM asks the VFS layer that supplied the text, or probes the
// original file when its text came from disk. Missing files and headers too
// short to contain a mark return false. Other file errors reach the caller.
func ReadSourceBOM(fileSystem vfs.FS, path string) (bool, error) {
	if source, ok := fileSystem.(BOMSource); ok {
		return source.ReadSourceBOM(path)
	}
	return readDiskBOM(path, os.Open)
}

func readDiskBOM(path string, openFile func(string) (*os.File, error)) (bool, error) {
	if isNetworkPath(path) {
		return false, nil
	}
	file, err := openFile(path)
	if isFileDescriptorLimit(err) {
		// Allow concurrent reads to release descriptors, without depending on
		// another request finishing. Only failed opens enter this recovery window.
		deadline := time.Now().Add(time.Second)
		for isFileDescriptorLimit(err) {
			delay := min(10*time.Millisecond, time.Until(deadline))
			if delay <= 0 {
				break
			}
			time.Sleep(delay)
			file, err = openFile(path)
		}
	}
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	has, readErr := readBOMHeader(file)
	closeErr := file.Close()
	if readErr != nil {
		return false, readErr
	}
	return has && closeErr == nil, closeErr
}

func isFileDescriptorLimit(err error) bool {
	// CreateFile returns the native Windows ERROR_TOO_MANY_OPEN_FILES (4).
	// syscall.EMFILE on Windows is a separate, synthetic errno.
	const windowsTooManyOpenFiles = syscall.Errno(4)
	return errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) ||
		runtime.GOOS == "windows" && errors.Is(err, windowsTooManyOpenFiles)
}

// RestoreSourceBOM reconstructs the complete source text after a VFS or parser
// has removed its encoding byte order mark. It deliberately does not inspect
// text for a leading U+FEFF: a source can contain both an encoding mark and a
// real U+FEFF as its first character, in which case both must be preserved.
func RestoreSourceBOM(fileSystem vfs.FS, path string, text string) (string, error) {
	has, err := ReadSourceBOM(fileSystem, path)
	if err != nil {
		return "", err
	}
	if has {
		return BOM + text, nil
	}
	return text, nil
}

// A short file can still consist of a complete two-byte UTF-16 mark.
func readBOMHeader(reader io.Reader) (bool, error) {
	var head [3]byte
	n, err := io.ReadFull(reader, head[:])
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return false, err
	}
	if n == 3 && head == [3]byte{0xEF, 0xBB, 0xBF} {
		return true, nil
	}
	return n >= 2 && ((head[0] == 0xFF && head[1] == 0xFE) || (head[0] == 0xFE && head[1] == 0xFF)), nil
}
