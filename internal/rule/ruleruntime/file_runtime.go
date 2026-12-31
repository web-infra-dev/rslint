package ruleruntime

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/rule"
)

// FileRuntime owns all per-file lazy runtime stores and their rule handles in
// a single contiguous allocation so lintFile performs one heap allocation per
// file instead of allocating each store and handle separately.
type FileRuntime struct {
	comments         CommentStore
	disableManager   DisableManager
	inlineDirectives InlineDirectiveLoader
	refs             RefStore
	bom              SourceBOM
	state            rule.FileState
}

// NewFileRuntime initializes all per-file lazy stores, handles, and language
// defaults in one allocation.
func NewFileRuntime(
	file *ast.SourceFile,
	fileSystem vfs.FS,
	compilerOptions *core.CompilerOptions,
	tc *checker.Checker,
	cwd string,
	environment *rule.RuleEnvironment,
	options *rule.OptionCache,
) (*FileRuntime, rule.LanguageOptions, rule.Globals, rule.Exported) {
	var configuredLanguageOptions rule.LanguageOptions
	var configuredGlobals map[string]rule.GlobalAccess
	if environment != nil {
		// Read immutable configuration fields directly rather than copying
		// *environment by value, which would race with concurrent lazy
		// atomic initialization of RuleEnvironment.cache.
		configuredLanguageOptions = environment.LanguageOptions
		configuredGlobals = environment.Globals
	}
	globalsInit, refsInit, languageOptions := ResolveLanguageDefaults(
		file.FileName().AsString(),
		configuredLanguageOptions,
	)

	rt := &FileRuntime{}
	rt.comments.sourceFile = file
	rt.disableManager.sourceFile = file
	rt.disableManager.comments = &rt.state.Comments
	rt.inlineDirectives.sourceFile = file
	rt.inlineDirectives.comments = &rt.state.Comments
	rt.inlineDirectives.firstBlockOffset = -1
	rt.refs.sourceFile = file
	rt.refs.resolver = newBinderNameResolver(file, compilerOptions)
	rt.refs.tc = tc
	rt.refs.init = refsInit
	rt.bom.fs = fileSystem
	rt.bom.file = file

	globals, exported := rt.state.Init(
		&rt.comments,
		&rt.disableManager,
		&rt.refs,
		&rt.bom,
		cwd,
		environment,
		options,
		languageOptions,
		globalsInit,
		configuredGlobals,
		&rt.inlineDirectives,
		&rt.inlineDirectives,
	)
	return rt, languageOptions, globals, exported
}

func (rt *FileRuntime) Comments() *rule.CommentStore         { return &rt.state.Comments }
func (rt *FileRuntime) DisableManager() *rule.DisableManager { return &rt.state.DisableManager }
func (rt *FileRuntime) Refs() *rule.RefStore                 { return &rt.state.Refs }
func (rt *FileRuntime) BOM() *rule.SourceBOM                 { return &rt.state.BOM }
func (rt *FileRuntime) FileCache() *rule.FileCache           { return &rt.state.FileCache }
