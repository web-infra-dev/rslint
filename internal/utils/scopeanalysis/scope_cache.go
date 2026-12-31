package scopeanalysis

import (
	"slices"
	"strconv"
	"strings"

	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
)

const maxSelectiveBuilds = 2

type fileStateKey struct{}

type managerKey struct {
	collectReferences bool
	includeJSDoc      bool
	filtered          bool
	names             string
}

type fileState struct {
	managers           map[managerKey]*scope.Manager
	declarations       *scope.Manager
	completeReferences *scope.Manager
	nonJSDocBuilds     int
}

// Provider owns scope analysis state for one file.
type Provider struct {
	ctx   rule.RuleContext
	state *fileState
}

// For returns a provider backed by the RuleContext's file cache.
func For(ctx rule.RuleContext) Provider {
	return Provider{ctx: ctx, state: stateFor(ctx)}
}

// Context returns a file-scoped RuleContext backed by this provider's file
// cache without triggering scope construction.
func (provider Provider) Context() rule.RuleContext {
	return provider.ctx.FileScoped()
}

// Get shares read-only scope graphs without widening filtered reference requests.
func Get(ctx rule.RuleContext, options scope.Options) *scope.Manager {
	return For(ctx).Get(options)
}

// CachedCompleteReferences returns the cached complete-reference scope manager
// for ctx if an earlier consumer already built one without JSDoc, or nil
// without building a scope graph.
func CachedCompleteReferences(ctx rule.RuleContext) *scope.Manager {
	return stateFor(ctx).completeReferences
}

// Get returns the graph for the exact options.
func (provider Provider) Get(options scope.Options) *scope.Manager {
	return provider.getWithKey(options, keyFor(options))
}

func (provider Provider) getWithKey(options scope.Options, key managerKey) *scope.Manager {
	if manager := provider.state.managers[key]; manager != nil {
		return manager
	}
	manager := scope.Build(provider.ctx.SourceFile, options) //nolint:forbidigo // scopeanalysis is the sole authorized caller of scope.Build.
	if provider.state.managers == nil {
		provider.state.managers = make(map[managerKey]*scope.Manager)
	}
	provider.state.managers[key] = manager
	if !options.IncludeJSDoc {
		provider.state.nonJSDocBuilds++
		if options.CollectReferences && options.ReferenceNames == nil {
			provider.state.completeReferences = manager
			provider.state.declarations = manager
		} else if provider.state.declarations == nil {
			provider.state.declarations = manager
		}
	}
	return manager
}

// References returns a graph containing at least the requested names.
func References(ctx rule.RuleContext, names map[string]struct{}) *scope.Manager {
	return For(ctx).References(names)
}

// References returns a graph containing at least the requested names.
// Up to maxSelectiveBuilds distinct non-JSDoc scope builds on a file stay
// narrow so 1- or 2-rule runs avoid collecting unrelated references. Once a
// file hits a third distinct non-JSDoc build miss, References promotes directly
// to the complete reference graph so later Declarations, References,
// CachedCompleteReferences, and complete Get queries share one graph with no
// further scope.Build walks.
func (provider Provider) References(names map[string]struct{}) *scope.Manager {
	if provider.state.completeReferences != nil {
		return provider.state.completeReferences
	}
	if names == nil {
		return provider.Get(scope.Options{CollectReferences: true})
	}
	opts := scope.Options{CollectReferences: true, ReferenceNames: names}
	key := keyFor(opts)
	if manager := provider.state.managers[key]; manager != nil {
		return manager
	}
	if provider.state.nonJSDocBuilds >= maxSelectiveBuilds {
		return provider.Get(scope.Options{CollectReferences: true})
	}
	return provider.getWithKey(opts, key)
}

// Declarations returns a graph whose declaration tree is complete.
// Its reference slices may be absent or filtered and must not be inspected.
func Declarations(ctx rule.RuleContext) *scope.Manager {
	return For(ctx).Declarations()
}

// Declarations returns a graph whose declaration tree is complete.
// Its reference slices may be absent or filtered and must not be inspected.
func (provider Provider) Declarations() *scope.Manager {
	if provider.state.declarations != nil {
		return provider.state.declarations
	}
	return provider.Get(scope.Options{})
}

func stateFor(ctx rule.RuleContext) *fileState {
	return rule.CachedByFile(ctx, fileStateKey{}, newFileState)
}

func newFileState() *fileState {
	return &fileState{}
}

func keyFor(options scope.Options) managerKey {
	key := managerKey{
		collectReferences: options.CollectReferences,
		includeJSDoc:      options.IncludeJSDoc,
	}
	if !options.CollectReferences || options.ReferenceNames == nil {
		return key
	}
	key.filtered = true
	switch len(options.ReferenceNames) {
	case 0:
		return key
	case 1:
		for name := range options.ReferenceNames {
			key.names = strconv.Quote(name)
		}
		return key
	}
	names := make([]string, 0, len(options.ReferenceNames))
	for name := range options.ReferenceNames {
		names = append(names, name)
	}
	slices.Sort(names)
	var encoded strings.Builder
	for _, name := range names {
		encoded.WriteString(strconv.Quote(name))
	}
	key.names = encoded.String()
	return key
}
