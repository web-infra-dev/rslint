package output

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// TestOutputDependencyBoundary protects output as a presentation-only module.
// Lint-domain and compiler-owned values must be projected before they reach it.
func TestOutputDependencyBoundary(t *testing.T) {
	// go test runs in the package directory. Unlike runtime.Caller, this stays
	// absolute under -trimpath.
	outputDirectory, wdErr := os.Getwd()
	if wdErr != nil {
		t.Fatalf("locate output architecture test: %v", wdErr)
	}
	repositoryRoot := filepath.Clean(filepath.Join(outputDirectory, "..", ".."))

	var violations []string
	err := filepath.WalkDir(outputDirectory, func(filePath string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}

		fileSet := token.NewFileSet()
		file, err := parser.ParseFile(fileSet, filePath, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		relativePath, err := filepath.Rel(repositoryRoot, filePath)
		if err != nil {
			return err
		}
		relativePath = filepath.ToSlash(relativePath)

		for _, imported := range file.Imports {
			importPath, err := strconv.Unquote(imported.Path.Value)
			if err != nil {
				return err
			}
			if prohibitedOutputDependency(importPath) {
				violations = append(violations, relativePath+": imports lint-domain dependency "+importPath)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan internal/output: %v", err)
	}

	if len(violations) > 0 {
		sort.Strings(violations)
		t.Fatalf("output architecture boundary violations:\n%s", strings.Join(violations, "\n"))
	}
}

func isPackageOrSubpackage(importPath, pkg string) bool {
	return importPath == pkg || strings.HasPrefix(importPath, pkg+"/")
}

func prohibitedOutputDependency(importPath string) bool {
	return isPackageOrSubpackage(importPath, "github.com/web-infra-dev/rslint/internal/rule") ||
		isPackageOrSubpackage(importPath, "github.com/web-infra-dev/rslint/internal/linter") ||
		strings.HasPrefix(importPath, "github.com/web-infra-dev/rslint/internal/config") ||
		strings.HasPrefix(importPath, "github.com/web-infra-dev/rslint/internal/program") ||
		strings.HasPrefix(importPath, "github.com/microsoft/TypeScript/tsc/shim/ast") ||
		strings.HasPrefix(importPath, "github.com/microsoft/TypeScript/tsc/shim/core") ||
		strings.HasPrefix(importPath, "github.com/microsoft/TypeScript/tsc/shim/scanner") ||
		strings.HasPrefix(importPath, "github.com/microsoft/TypeScript/tsc/shim/vfs")
}
