package nodeutil

import (
	"path/filepath"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/minimatch3"
	"github.com/web-infra-dev/rslint/internal/utils/packagejson"
)

// PublicationCheck shares publication policy between import and require rules.
// Callers choose module resolution and the nodes on which to report.
type PublicationCheck struct {
	program   *program.Program
	pkg       *packagejson.Package
	converter pathConverter
	cwd       string
	allowed   []string
	globCache minimatch3.GlobMatcherCache
}

// NewPublicationCheck returns nil when the source is unpublished, belongs to an
// ignored private package, or has no usable package metadata.
func NewPublicationCheck(ctx rule.RuleContext, rawOptions []any) *PublicationCheck {
	p, fileName := program.FromContext(&ctx), ctx.SourceFile.FileName().AsString()
	if p == nil || fileName == "<input>" {
		return nil
	}
	var options map[string]any
	if len(rawOptions) > 0 {
		options, _ = rawOptions[0].(map[string]any)
	}
	pkg := packagejson.FindNearestValid(p, fileName)
	if pkg == nil || options["ignorePrivate"] != false && pkg.Field("private") == true {
		return nil
	}
	cwd := ctx.ProcessCurrentDirectory()
	if cwd == "" {
		cwd = p.CurrentDirectory()
	}
	check := &PublicationCheck{program: p, pkg: pkg, converter: resolvePathConverter(ctx, rawOptions, options), cwd: cwd}
	converted, ok := check.relativePath(fileName)
	if !ok || isUnpublished(p, pkg, tspath.ResolvePath(pkg.Directory(), converted), &check.globCache) {
		return nil
	}
	check.allowed = StringListSetting("allowModules", options, ctx.Settings)
	return check
}

func (check *PublicationCheck) relativePath(target string) (string, bool) {
	// Like Node's path.relative, unresolved targets and URL spellings use the
	// process directory. Normalize only at the filesystem boundary.
	if !IsAbsolutePath(target) {
		target = filepath.Join(filepath.FromSlash(check.cwd), target)
	}
	relative := tspath.GetRelativePathFromDirectory(check.pkg.Directory(), tspath.NormalizePath(target), check.program.FS().CaseSensitivity())
	return check.converter.convert(relative)
}

// IsUnpublishedFile checks a resolved or lexical target in the source package.
func (check *PublicationCheck) IsUnpublishedFile(target string) bool {
	relative, ok := check.relativePath(target)
	return ok && relative != "" && isUnpublished(check.program, check.pkg, tspath.ResolvePath(check.pkg.Directory(), relative), &check.globCache)
}

// IsUnpublishedDependency checks this package's own development dependencies.
// Workspace ancestors do not supply production dependencies for publication.
func (check *PublicationCheck) IsUnpublishedDependency(name string) bool {
	development, _ := check.pkg.Field("devDependencies").(map[string]any)
	if _, exists := development[name]; !exists || slices.Contains(check.allowed, name) {
		return false
	}
	for _, field := range []string{"dependencies", "peerDependencies", "optionalDependencies"} {
		dependencies, _ := check.pkg.Field(field).(map[string]any)
		if _, exists := dependencies[name]; exists {
			return false
		}
	}
	return true
}
