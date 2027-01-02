package linter

import (
	"cmp"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"unsafe"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/languages/js/estree"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/pluginscope"
	"github.com/zeebo/xxh3"
	"golang.org/x/sync/errgroup"
)

// ─── wire types — mirror packages/rslint/src/eslint-plugin/plugin/plugin-lint-protocol.ts ───
//
// Offsets (startPos/endPos, fix range) are UTF-8 BYTE offsets: the Node
// worker converts from UTF-16 before shipping, and Go's scanner / TextRange
// consume bytes. The request `files[]` element keys its path as `path`
// (the Node builder maps it to the worker's filePath); the result keys it
// as `filePath`.

type EslintPluginRuleConfig struct {
	// Options is ESLint's post-severity options array (context.options).
	// Severity is NOT sent — Go reattaches it per-file after results return.
	Options []any `json:"options"`
}

// EslintPluginScope carries Go's pre-resolved scope-analysis options for a
// linted file (TS dialect, JSX runtime, and typed Program standard libraries).
type EslintPluginScope = pluginscope.PluginScope

type EslintPluginLintFile struct {
	Path                 string                        `json:"path"`
	Frame                []byte                        `json:"frame,omitempty"`
	FrameAttachment      *uint32                       `json:"frameAttachment,omitempty"`
	ConfigKey            string                        `json:"configKey"`
	LanguageOptions      map[string]any                `json:"languageOptions,omitempty"`
	LanguageOptionsIndex *uint32                       `json:"languageOptionsIndex,omitempty"`
	Settings             map[string]any                `json:"settings,omitempty"`
	SettingsIndex        *uint32                       `json:"settingsIndex,omitempty"`
	TypeServices         *EslintPluginFileTypeServices `json:"typeServices,omitempty"`
	Scope                *EslintPluginScope            `json:"scope,omitzero"`

	languageOptionsID *lazyJSONMapID
	settingsID        *lazyJSONMapID
}

type lazyJSONMapID struct {
	value map[string]any
	once  sync.Once
	id    string
}

func (l *lazyJSONMapID) get() string {
	if l == nil || len(l.value) == 0 {
		return ""
	}
	l.once.Do(func() {
		raw, err := json.Marshal(l.value)
		if err != nil {
			return
		}
		sum := xxh3.Hash128(raw).Bytes()
		l.id = hex.EncodeToString(sum[:])
	})
	return l.id
}

type lazyRuleContextID struct {
	batchKey string
	once     sync.Once
	value    string
}

func (l *lazyRuleContextID) get() string {
	if l == nil || l.batchKey == "" {
		return ""
	}
	l.once.Do(func() {
		l.value = eslintPluginRuleContextID(l.batchKey)
	})
	return l.value
}

type EslintPluginLintRequest struct {
	// The grouping key is private to the linter. Only the native attachment
	// transport publishes its digest and deduplicated option tables, leaving
	// the editor protocol unchanged.
	batchKey             string
	ruleContextID        *lazyRuleContextID
	RuleContextID        string           `json:"ruleContextId,omitempty"`
	LanguageOptionsTable []map[string]any `json:"languageOptionsTable,omitempty"`
	LanguageOptionsIDs   []string         `json:"languageOptionsIds,omitempty"`
	SettingsTable        []map[string]any `json:"settingsTable,omitempty"`
	SettingsIDs          []string         `json:"settingsIds,omitempty"`

	RetiredTypeServices []string                          `json:"retiredTypeServices,omitempty"`
	Generation          string                            `json:"generation,omitempty"`
	Cwd                 string                            `json:"cwd,omitempty"`
	Files               []EslintPluginLintFile            `json:"files"`
	Rules               map[string]EslintPluginRuleConfig `json:"rules"`
	CollectFixes        bool                              `json:"collectFixes"`
	SuggestionsMode     string                            `json:"suggestionsMode"`
	CollectTiming       bool                              `json:"collectTiming,omitempty"`
}

func eslintPluginRuleContextID(batchKey string) string {
	sum := xxh3.HashString128(batchKey).Bytes()
	return hex.EncodeToString(sum[:])
}

func deduplicatePluginFileMaps(
	files []EslintPluginLintFile,
	getMap func(*EslintPluginLintFile) (map[string]any, *lazyJSONMapID),
	setRef func(*EslintPluginLintFile, *uint32),
) ([]map[string]any, []string) {
	if len(files) == 0 {
		return nil, nil
	}
	type mapEntry struct {
		count    int
		id       *lazyJSONMapID
		value    map[string]any
		tableIdx int
	}
	var firstPtr uintptr
	var firstEntry mapEntry
	var entries map[uintptr]*mapEntry
	hasCandidate := false

	lookup := func(ptr uintptr) *mapEntry {
		if entries != nil {
			return entries[ptr]
		}
		if ptr == firstPtr {
			return &firstEntry
		}
		return nil
	}

	for i := range files {
		m, lazyID := getMap(&files[i])
		if len(m) == 0 {
			continue
		}
		ptr := reflect.ValueOf(m).Pointer()
		if ptr == 0 {
			continue
		}
		if existing := lookup(ptr); existing != nil {
			existing.count++
			if existing.id == nil {
				existing.id = lazyID
			}
			hasCandidate = true
			continue
		}
		if firstPtr == 0 {
			firstPtr = ptr
			firstEntry = mapEntry{count: 1, id: lazyID, value: m, tableIdx: -1}
		} else {
			if entries == nil {
				entries = map[uintptr]*mapEntry{firstPtr: &firstEntry}
			}
			entries[ptr] = &mapEntry{count: 1, id: lazyID, value: m, tableIdx: -1}
		}
		if lazyID != nil {
			hasCandidate = true
		}
	}
	if !hasCandidate {
		return nil, nil
	}

	var table []map[string]any
	var ids []string
	hasAnyID := false
	for i := range files {
		m, _ := getMap(&files[i])
		if len(m) == 0 {
			continue
		}
		ptr := reflect.ValueOf(m).Pointer()
		if ptr == 0 {
			continue
		}
		entry := lookup(ptr)
		if entry == nil || (entry.count < 2 && entry.id == nil) {
			continue
		}
		if entry.tableIdx < 0 {
			entry.tableIdx = len(table)
			table = append(table, entry.value)
			idStr := entry.id.get()
			if idStr != "" {
				hasAnyID = true
			}
			ids = append(ids, idStr)
		}
		idx := uint32(entry.tableIdx)
		setRef(&files[i], &idx)
	}
	if len(table) == 0 {
		return nil, nil
	}
	if !hasAnyID {
		return table, nil
	}
	return table, ids
}

// WithFrameAttachments moves the immutable binary frames into the existing IPC
// attachment channel while keeping per-file languageOptions and settings inline
// for reversePluginLint-only peers. LSP serializes the same frames inline.
// It preserves the request and does not own storage or transport lifetimes.
func (req EslintPluginLintRequest) WithFrameAttachments() (EslintPluginLintRequest, [][]byte) {
	return req.withFrameAttachments(false)
}

// WithCompactFrameAttachments moves the immutable binary frames into the IPC
// attachment channel and deduplicates shared per-file languageOptions/settings
// maps into batch-level tables for peers advertising compactPluginBatchV1.
func (req EslintPluginLintRequest) WithCompactFrameAttachments() (EslintPluginLintRequest, [][]byte) {
	return req.withFrameAttachments(true)
}

func (req EslintPluginLintRequest) withFrameAttachments(compactEnv bool) (EslintPluginLintRequest, [][]byte) {
	if req.ruleContextID != nil {
		req.RuleContextID = req.ruleContextID.get()
	} else if req.batchKey != "" {
		req.RuleContextID = eslintPluginRuleContextID(req.batchKey)
	}
	files := make([]EslintPluginLintFile, len(req.Files))
	frames := make([][]byte, 0, len(req.Files))
	for i, file := range req.Files {
		files[i] = file
		index := uint32(len(frames))
		frames = append(frames, file.Frame)
		files[i].Frame = nil
		files[i].FrameAttachment = &index
	}
	if compactEnv {
		req.LanguageOptionsTable, req.LanguageOptionsIDs = deduplicatePluginFileMaps(
			files,
			func(f *EslintPluginLintFile) (map[string]any, *lazyJSONMapID) {
				return f.LanguageOptions, f.languageOptionsID
			},
			func(f *EslintPluginLintFile, idx *uint32) {
				f.LanguageOptions = nil
				f.LanguageOptionsIndex = idx
			},
		)
		req.SettingsTable, req.SettingsIDs = deduplicatePluginFileMaps(
			files,
			func(f *EslintPluginLintFile) (map[string]any, *lazyJSONMapID) {
				return f.Settings, f.settingsID
			},
			func(f *EslintPluginLintFile, idx *uint32) {
				f.Settings = nil
				f.SettingsIndex = idx
			},
		)
	}
	req.Files = files
	return req, frames
}

// SuggestionsMode values for EslintPluginLintRequest.SuggestionsMode — the wire
// contract the Node worker interprets. "eager" materializes each suggestion's
// fix for consumers such as Node API and LSP code actions; suggestions are never
// applied by the autofix pipeline. "off" records only their descriptors without
// running their fixers.
const (
	SuggestionsModeOff   = "off"
	SuggestionsModeEager = "eager"
)

type EslintPluginFix struct {
	Range [2]int                `json:"range"`
	Text  string                `json:"text"`
	Parts []EslintPluginFixPart `json:"parts,omitempty"`
}

type EslintPluginFixPart struct {
	SourceRange *[2]int `json:"sourceRange,omitempty"`
	Text        string  `json:"text,omitempty"`
}

type EslintPluginSuggestion struct {
	MessageId string            `json:"messageId,omitempty"`
	Desc      string            `json:"desc,omitempty"`
	Data      map[string]string `json:"data,omitempty"`
	Fixes     []EslintPluginFix `json:"fixes"`
}

type EslintPluginDiagnostic struct {
	RuleName    string                   `json:"ruleName"`
	MessageId   string                   `json:"messageId,omitempty"`
	Message     string                   `json:"message"`
	StartPos    int                      `json:"startPos"`
	EndPos      int                      `json:"endPos"`
	Fixes       []EslintPluginFix        `json:"fixes,omitempty"`
	Suggestions []EslintPluginSuggestion `json:"suggestions,omitempty"`
}

type EslintPluginRuleError struct {
	Rule    string `json:"rule"`
	Message string `json:"message"`
}

type EslintPluginFileResult struct {
	FilePath    string                   `json:"filePath"`
	Diagnostics []EslintPluginDiagnostic `json:"diagnostics"`
	ParseError  string                   `json:"parseError,omitempty"`
	Cancelled   bool                     `json:"cancelled"`
	RuleErrors  []EslintPluginRuleError  `json:"ruleErrors,omitempty"`
	RuleTimes   map[string]float64       `json:"ruleTimes,omitempty"`
}

type EslintPluginLintResult struct {
	Results []EslintPluginFileResult `json:"results"`
}

// EslintPluginDispatcher opens an output/dispatch scope for each request to the Node host
// and returns its result. It must honor ctx and return after cancellation.
// Concurrent pipeline work joins dispatch before ending its producer lease;
// source-only detached inputs need no generation borrow; typed work retains
// an explicit semantic lease. The CLI uses the generic IPC
// channel; the LSP server over an `rslint/pluginLint` request.
// Dispatch borrows owned frames until return, or consumes allocator-owned frames
// during publication. Callers do not inspect frames after entering Dispatch.
// A dispatcher retaining owned bytes after return must copy them. Already frozen
// input frames keep their independent ownership.
type EslintPluginDispatcher interface {
	OpenBatch(ctx context.Context) (*EslintPluginBatch, error)
}

// EslintPluginBatch owns the output borrow for one projection window. When both
// TryAllocate and Allocate are nil, the scheduler uses its owned output cache
// (for inline/LSP transport). TryAllocate is preferred over Allocate so
// channel-close or cancellation errors abort the batch cleanly as transport
// errors instead of panicking. Discard rolls back a failed encoding's last
// allocation. Release runs exactly once on every path; a provider may end
// producer access earlier at publication. Storage providers know bytes and
// requests, never native AST or ESTree schema.
type EslintPluginBatch struct {
	Allocate    func(int) []byte
	TryAllocate func(int) ([]byte, error)
	Discard     func([]byte)
	Dispatch    EslintPluginDispatchFunc
	Release     func()
}

func (b *EslintPluginBatch) hasAllocator() bool {
	return b != nil && (b.TryAllocate != nil || b.Allocate != nil)
}

func (b *EslintPluginBatch) allocate(size int) ([]byte, error) {
	if b.TryAllocate != nil {
		return b.TryAllocate(size)
	}
	return b.Allocate(size), nil
}

// EslintPluginDispatchFunc is the owned-frame adapter used by inline/LSP hosts.
type EslintPluginDispatchFunc func(context.Context, EslintPluginLintRequest) (*EslintPluginLintResult, error)

func (f EslintPluginDispatchFunc) OpenBatch(ctx context.Context) (*EslintPluginBatch, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f == nil {
		return nil, errors.New("plugin dispatcher is nil")
	}
	return &EslintPluginBatch{Dispatch: f}, nil
}

var errPluginWindowFull = errors.New("plugin ESTree window is full")

// EslintPluginFileInput is the linter's generation-local representation of one
// plugin-lint input before wire batching.
type EslintPluginFileInput struct {
	Path string
	// Text is the complete generation snapshot, including its original BOM.
	// It stays Go-local for projection validation and detached diagnostics.
	Text *string
	// SourceFile is the exact Program syntax root. Projection consumes this
	// borrow before dispatch; detached work freezes Frame and drops it earlier.
	SourceFile *ast.SourceFile
	// DiagnosticSource carries the existing native/plugin diagnostic identity.
	// Read-only observations use the source's independent text projection;
	// fix planning keeps the original frame until text validation completes.
	DiagnosticSource ast.SourceFileLike
	// Frame owns detached syntax bytes; FrameError freezes a projection failure.
	Frame               []byte
	FrameError          string
	ConfigKey           string
	Cwd                 string
	LanguageOptions     map[string]any
	Settings            map[string]any
	TypeServicesEnabled bool
	TypeServices        *EslintPluginFileTypeServices
	Scope               *EslintPluginScope
	// Rules are the plugin rules (IsEslintPluginRule) configured for this
	// file, carrying Name / Options / Severity.
	Rules []rule.ConfiguredRule
	// ruleSig caches the sorted rule signature and (configKey, cwd) batch
	// identity for files built from a shared PreparedRuleSet. It stores only
	// rule names and Options slice headers (never RuleEnvironment, Run
	// closures, or PreparedRuleSet).
	ruleSig           *preparedPluginRuleSignature
	languageOptionsID *lazyJSONMapID
	settingsID        *lazyJSONMapID
}

type effectiveLanguageOptionsKey struct {
	rawPtr      uintptr
	ecmaVersion int
	sourceType  string
}

type memoizedLanguageOptions struct {
	// raw strongly pins the source LanguageOptions map for the cache lifetime
	// so GC cannot recycle its address and cause a uintptr ABA hit in
	// effectiveLangCache.
	raw      map[string]any
	value    map[string]any
	firstIdx int
	lazyID   *lazyJSONMapID
}

type memoizedSettings struct {
	firstIdx int
	lazyID   *lazyJSONMapID
}

func buildEffectiveLanguageOptions(languageOptions map[string]any, ecmaVersion int, sourceType string) map[string]any {
	effectiveLanguageOptions := make(map[string]any, len(languageOptions)+2)
	for name, value := range languageOptions {
		effectiveLanguageOptions[name] = value
	}
	effectiveLanguageOptions["ecmaVersion"] = ecmaVersion
	effectiveLanguageOptions["sourceType"] = sourceType
	return effectiveLanguageOptions
}

// buildEslintPluginFileInput adds file-specific defaults and routing to an
// already prepared plugin projection. It never selects or copies rules.
func buildEslintPluginFileInput(filePath, configKey string, rules *engine.PreparedRuleSet, languageOptions, settings map[string]any, text *string, sourceFile *ast.SourceFile) EslintPluginFileInput {
	_, _, normalizedLanguageOptions := ruleruntime.ResolveLanguageDefaults(filePath, rules.PluginLanguageOptions)
	effectiveLanguageOptions := buildEffectiveLanguageOptions(
		languageOptions,
		normalizedLanguageOptions.EffectiveECMAVersion(),
		normalizedLanguageOptions.EffectiveSourceType(),
	)
	return EslintPluginFileInput{
		Path:            filePath,
		Text:            text,
		SourceFile:      sourceFile,
		ConfigKey:       configKey,
		LanguageOptions: effectiveLanguageOptions,
		Settings:        settings,
		Rules:           rules.Plugins,
	}
}

// EslintPluginFileConfig is the config projection required to dispatch one
// prepared lint target to a third-party plugin host. Integrations resolve it
// from their own config ownership model, keeping the linter independent from
// config package types and transport-specific routing identities.
type EslintPluginFileConfig struct {
	TypeServices    bool
	ConfigKey       string
	LanguageOptions map[string]any
	Settings        map[string]any
}

// EslintPluginFileConfigResolver resolves the plugin-facing config projection
// for one Program source path.
type EslintPluginFileConfigResolver func(filePath string) EslintPluginFileConfig

// BuildEslintPluginFileInputs projects third-party plugin inputs from the same
// prepared file/rule plan consumed by native linting. Pure-native targets do
// not invoke resolveConfig.
func BuildEslintPluginFileInputs(
	plan *LintPlan,
	resolveConfig EslintPluginFileConfigResolver,
) []EslintPluginFileInput {
	return buildEslintPluginFileInputs(plan, resolveConfig, true)
}

func buildEslintPluginFileInputs(
	plan *LintPlan,
	resolveConfig EslintPluginFileConfigResolver,
	cacheRuleSigs bool,
) []EslintPluginFileInput {
	if plan == nil {
		return nil
	}
	var inputs []EslintPluginFileInput
	var firstRules *engine.PreparedRuleSet
	firstIdx := -1
	var ruleFirstIdx map[*engine.PreparedRuleSet]int
	var effectiveLangCache map[effectiveLanguageOptionsKey]*memoizedLanguageOptions
	var settingsIDCache map[uintptr]*memoizedSettings
	for _, programPlan := range plan.Programs() {
		for _, filePlan := range programPlan.Files {
			if filePlan.Rules == nil || len(filePlan.Rules.Plugins) == 0 {
				continue
			}
			filePath := filePlan.File.FileName().AsString()
			var fileConfig EslintPluginFileConfig
			if resolveConfig != nil {
				fileConfig = resolveConfig(filePath)
			}
			_, _, normalizedLanguageOptions := ruleruntime.ResolveLanguageDefaults(filePath, filePlan.Rules.PluginLanguageOptions)
			ecmaVersion := normalizedLanguageOptions.EffectiveECMAVersion()
			sourceType := normalizedLanguageOptions.EffectiveSourceType()
			rawLangPtr := reflect.ValueOf(fileConfig.LanguageOptions).Pointer()
			langKey := effectiveLanguageOptionsKey{
				rawPtr:      rawLangPtr,
				ecmaVersion: ecmaVersion,
				sourceType:  sourceType,
			}
			var effectiveLangOpts map[string]any
			var langID *lazyJSONMapID
			if cached := effectiveLangCache[langKey]; cached != nil {
				effectiveLangOpts = cached.value
				if cached.lazyID == nil {
					cached.lazyID = &lazyJSONMapID{value: cached.value}
					inputs[cached.firstIdx].languageOptionsID = cached.lazyID
				}
				langID = cached.lazyID
			} else {
				effectiveLangOpts = buildEffectiveLanguageOptions(fileConfig.LanguageOptions, ecmaVersion, sourceType)
				if effectiveLangCache == nil {
					effectiveLangCache = make(map[effectiveLanguageOptionsKey]*memoizedLanguageOptions, 4)
				}
				effectiveLangCache[langKey] = &memoizedLanguageOptions{
					raw:      fileConfig.LanguageOptions,
					value:    effectiveLangOpts,
					firstIdx: len(inputs),
				}
			}

			var settingsID *lazyJSONMapID
			if len(fileConfig.Settings) > 0 {
				settingsPtr := reflect.ValueOf(fileConfig.Settings).Pointer()
				if settingsPtr != 0 {
					if cached := settingsIDCache[settingsPtr]; cached != nil {
						if cached.lazyID == nil {
							cached.lazyID = &lazyJSONMapID{value: fileConfig.Settings}
							inputs[cached.firstIdx].settingsID = cached.lazyID
						}
						settingsID = cached.lazyID
					} else {
						if settingsIDCache == nil {
							settingsIDCache = make(map[uintptr]*memoizedSettings, 4)
						}
						settingsIDCache[settingsPtr] = &memoizedSettings{firstIdx: len(inputs)}
					}
				}
			}

			input := EslintPluginFileInput{
				Path:              filePath,
				SourceFile:        filePlan.File,
				ConfigKey:         fileConfig.ConfigKey,
				LanguageOptions:   effectiveLangOpts,
				Settings:          fileConfig.Settings,
				Rules:             filePlan.Rules.Plugins,
				languageOptionsID: langID,
				settingsID:        settingsID,
			}
			if cacheRuleSigs {
				// Only allocate a shared preparedPluginRuleSignature once at least
				// two files share the same PreparedRuleSet; single-file plans never
				// hit the cache.
				if ruleFirstIdx == nil {
					if firstIdx < 0 {
						firstRules = filePlan.Rules
						firstIdx = len(inputs)
					} else if filePlan.Rules == firstRules {
						sig := inputs[firstIdx].ruleSig
						if sig == nil {
							sig = newPreparedPluginRuleSignature(filePlan.Rules.Plugins)
							inputs[firstIdx].ruleSig = sig
						}
						input.ruleSig = sig
					} else {
						ruleFirstIdx = map[*engine.PreparedRuleSet]int{
							firstRules:     firstIdx,
							filePlan.Rules: len(inputs),
						}
					}
				} else if idx, seen := ruleFirstIdx[filePlan.Rules]; seen {
					sig := inputs[idx].ruleSig
					if sig == nil {
						sig = newPreparedPluginRuleSignature(filePlan.Rules.Plugins)
						inputs[idx].ruleSig = sig
					}
					input.ruleSig = sig
				} else {
					ruleFirstIdx[filePlan.Rules] = len(inputs)
				}
			}
			input.TypeServicesEnabled = fileConfig.TypeServices
			var programOpts *core.CompilerOptions
			if programPlan.Program != nil {
				programOpts = programPlan.Program.Options()
			}
			input.Scope = pluginscope.ResolvePluginScope(programOpts, filePlan.File, false)
			inputs = append(inputs, input)
		}
	}
	return inputs
}

// eslintPluginShutdownSentinel is the sole benign worker failure during a
// graceful pool teardown. Input/decoder failures are never syntax recovery and
// must remain visible through the existing plugin failure policy.
const eslintPluginShutdownSentinel = "shutdown"

// Keep pluginWindowFiles * dispatchConcurrency() coordinated with
// desiredAdaptiveWorkers in worker-pool.ts and pluginWindowBytes aligned with
// ipc.MemorySlotSize so each normal window claims a single shared-memory slot.
const (
	pluginWindowFiles      = 32
	pluginHeavyWindowFiles = 8
	pluginGiantWindowFiles = 3
	pluginHeavyFileBytes   = 48 << 10
	pluginGiantFileBytes   = 160 << 10
	pluginWindowBytes      = 8 << 20
)

func pluginInputSortBytes(f EslintPluginFileInput) int {
	if f.Text != nil {
		return len(*f.Text)
	}
	if f.SourceFile != nil {
		return len(f.SourceFile.Text())
	}
	return len(f.Frame)
}

func pluginBatchWindowCap(sizeBytes int) int {
	if sizeBytes >= pluginGiantFileBytes {
		return pluginGiantWindowFiles
	}
	if sizeBytes >= pluginHeavyFileBytes {
		return pluginHeavyWindowFiles
	}
	return pluginWindowFiles
}

func shouldReorderPluginGroup(group []EslintPluginFileInput, uniquePaths bool) bool {
	shouldReorder := len(group) > pluginWindowFiles
	if !shouldReorder {
		for i := range group {
			if pluginInputSortBytes(group[i]) >= pluginHeavyFileBytes {
				shouldReorder = true
				break
			}
		}
	}
	if !shouldReorder || uniquePaths {
		return shouldReorder
	}
	// Preserve exact legacy result-map tie-breaking if a direct caller passes
	// duplicate file paths within the same homogeneous rule group.
	seen := make(map[string]struct{}, len(group))
	for i := range group {
		if _, dup := seen[group[i].Path]; dup {
			return false
		}
		seen[group[i].Path] = struct{}{}
	}
	return true
}

// DispatchEslintPluginRules groups files by their rule-config signature and
// dispatches each homogeneous batch to the Node host as an independent reverse
// IPC request, feeding the rebuilt diagnostics through onDiagnostic — the SAME
// sink as native rules, so they merge into the unified output / --fix pipeline.
// Intended to be called from a goroutine running in parallel with native
// linting.
//
// Batches are dispatched CONCURRENTLY (bounded by dispatchConcurrency). A serial
// loop leaves the Node worker pool idle between batches whenever the file set
// fragments into many small batches (monorepo multi-config / per-rule option
// splits) — it only saturates the pool within a single batch. Dispatching
// batches concurrently lets every batch's files share the one pool, keeping it
// saturated across batches. `dispatch` is therefore invoked from multiple
// goroutines and MUST be safe for concurrent use (the CLI IPC channel and the
// LSP reverse-request sender both are; LSP also only ever has one batch).
// Per-batch diagnostics are collected into index-keyed slots and emitted in
// batch order AFTER all batches finish, so onDiagnostic stays single-threaded
// (callers keep their lock-free collectors) and output ordering is
// deterministic. A batch failure no longer aborts the others; the first error
// in batch order is returned, preserving the previous serial error semantics
// for callers.
func DispatchEslintPluginRules(
	ctx context.Context,
	dispatch EslintPluginDispatcher,
	files []EslintPluginFileInput,
	collectFixes bool,
	suggestionsMode string,
	timing *TimingCollector,
	onDiagnostic DiagnosticHandler,
) error {
	_, err := dispatchEslintPluginRules(
		ctx,
		dispatch,
		slices.Clone(files),
		collectFixes,
		suggestionsMode,
		timing,
		onDiagnostic,
	)
	return err
}

func dispatchEslintPluginRules(
	ctx context.Context,
	dispatch EslintPluginDispatcher,
	files []EslintPluginFileInput,
	collectFixes bool,
	suggestionsMode string,
	timing *TimingCollector,
	onDiagnostic DiagnosticHandler,
) ([]EslintPluginProtocolNotice, error) {
	return newPluginDispatchResources().dispatch(ctx, dispatch, files, collectFixes, suggestionsMode, timing, false, onDiagnostic, nil, nil, nil)
}

// One observation owns one bounded set of projection and transport windows.
// Program units share both admission and reusable buffers; splitting loading
// must never multiply ESTree capacity or Node requests.
type pluginDispatchResources struct {
	slots         chan struct{}
	builders      chan *pluginProjectionBuffers
	giantSlots    chan struct{}
	giantSlotOnce sync.Once
}

func newPluginDispatchResources() *pluginDispatchResources {
	limit := dispatchConcurrency()
	return &pluginDispatchResources{
		slots:      make(chan struct{}, limit),
		builders:   make(chan *pluginProjectionBuffers, limit),
		giantSlots: make(chan struct{}, 1),
	}
}

func (resources *pluginDispatchResources) giantConcurrencySlots() chan struct{} {
	resources.giantSlotOnce.Do(func() {
		if resources.giantSlots == nil {
			resources.giantSlots = make(chan struct{}, 1)
		}
	})
	return resources.giantSlots
}

func isGiantPluginBatch(batch scheduledPluginBatch) bool {
	return pluginBatchWindowCap(batch.maxFileSize) == pluginGiantWindowFiles
}

func releasePluginInputSliceSources(files []EslintPluginFileInput, onSourcesReleased func([]*ast.SourceFile)) {
	if onSourcesReleased == nil || len(files) == 0 {
		return
	}
	var released []*ast.SourceFile
	for i := range files {
		if sf := files[i].SourceFile; sf != nil {
			if released == nil {
				released = make([]*ast.SourceFile, 0, len(files)-i)
			}
			released = append(released, sf)
		}
	}
	if len(released) > 0 {
		onSourcesReleased(released)
		clear(released)
	}
}

func (resources *pluginDispatchResources) dispatch(
	ctx context.Context, dispatch EslintPluginDispatcher, files []EslintPluginFileInput,
	collectFixes bool, suggestionsMode string, timing *TimingCollector, uniquePaths bool, onDiagnostic DiagnosticHandler,
	onBatch func(pluginBatchRange), onFailure pluginFileFailureHandler, onDispatched func(EslintPluginLintRequest),
) ([]EslintPluginProtocolNotice, error) {
	return resources.dispatchWithSourceRelease(
		ctx, dispatch, files, collectFixes, suggestionsMode, timing, uniquePaths,
		onDiagnostic, onBatch, onFailure, onDispatched, nil,
	)
}

func (resources *pluginDispatchResources) dispatchWithSourceRelease(
	ctx context.Context, dispatch EslintPluginDispatcher, files []EslintPluginFileInput,
	collectFixes bool, suggestionsMode string, timing *TimingCollector, uniquePaths bool, onDiagnostic DiagnosticHandler,
	onBatch func(pluginBatchRange), onFailure pluginFileFailureHandler, onDispatched func(EslintPluginLintRequest),
	onSourcesReleased func([]*ast.SourceFile),
) ([]EslintPluginProtocolNotice, error) {
	if resources == nil {
		resources = newPluginDispatchResources()
	}

	// Internal pipeline tasks transfer ownership of these private input slots.
	// Exported dispatch helpers clone the caller's slice before entering here.
	defer clear(files)
	if len(files) == 0 || dispatch == nil {
		releasePluginInputSliceSources(files, onSourcesReleased)
		return nil, nil
	}

	type scheduledPluginFile struct {
		input EslintPluginFileInput
		slot  int
		size  int
	}
	type groupMeta struct {
		key        string
		fileStart  int
		fileEnd    int
		batchStart int
		batchEnd   int
	}

	// Split lightweight input slices before entering the concurrency limit.
	// Within multi-window or heavy-file groups, dispatch largest ASTs first (LPT)
	// with smaller windows on heavy files to prevent end-of-run stragglers and
	// batch-level head-of-line blocking, while storing per-file outputs into
	// original file slots so diagnostics/notices publish in 100% input order.
	fileDiags := make([][]rule.RuleDiagnostic, len(files))
	fileNotices := make([][]EslintPluginProtocolNotice, len(files))
	var batches []scheduledPluginBatch
	var groupMetas []groupMeta
	nextFileSlot := 0
	parallelDispatch := cap(resources.slots) > 1
	for _, g := range groupEslintPluginFiles(files) {
		group, key := g.files, g.key
		var ruleContextID *lazyRuleContextID
		if len(group) > 1 && key != "" {
			ruleContextID = &lazyRuleContextID{batchKey: key}
		}
		fileStart := nextFileSlot
		fileEnd := fileStart + len(group)
		nextFileSlot = fileEnd
		batchStart := len(batches)
		if parallelDispatch && len(group) > 1 && shouldReorderPluginGroup(group, uniquePaths) {
			items := make([]scheduledPluginFile, len(group))
			for pos := range group {
				items[pos] = scheduledPluginFile{
					input: group[pos],
					slot:  fileStart + pos,
					size:  pluginInputSortBytes(group[pos]),
				}
			}
			clear(group)
			slices.SortStableFunc(items, func(a, b scheduledPluginFile) int {
				return cmp.Compare(b.size, a.size)
			})
			for start := 0; start < len(items); {
				winCap := pluginBatchWindowCap(items[start].size)
				end := min(start+winCap, len(items))
				bInputs := make([]EslintPluginFileInput, end-start)
				bSlots := make([]int, end-start)
				minOrig := items[start].slot
				maxSize := items[start].size
				for k := start; k < end; k++ {
					bInputs[k-start] = items[k].input
					bSlots[k-start] = items[k].slot
					if items[k].slot < minOrig {
						minOrig = items[k].slot
					}
					items[k] = scheduledPluginFile{}
				}
				batches = append(batches, scheduledPluginBatch{key: key, ruleContextID: ruleContextID, files: bInputs, slots: bSlots, minSlot: minOrig, maxFileSize: maxSize})
				start = end
			}
		} else {
			for start := 0; start < len(group); start += pluginWindowFiles {
				end := min(start+pluginWindowFiles, len(group))
				bSlots := make([]int, end-start)
				maxSize := 0
				for pos := start; pos < end; pos++ {
					bSlots[pos-start] = fileStart + pos
					if sz := pluginInputSortBytes(group[pos]); sz > maxSize {
						maxSize = sz
					}
				}
				batches = append(batches, scheduledPluginBatch{key: key, ruleContextID: ruleContextID, files: group[start:end], slots: bSlots, minSlot: fileStart + start, maxFileSize: maxSize})
			}
		}
		groupMetas = append(groupMetas, groupMeta{
			key:        key,
			fileStart:  fileStart,
			fileEnd:    fileEnd,
			batchStart: batchStart,
			batchEnd:   len(batches),
		})
	}
	clear(files)
	batchErrs := make([]error, len(batches))

	// Dispatch heaviest batches first globally across config groups so a giant
	// file in a later rule group does not straggle at the tail; groupMetas and
	// fileDiags slots reconstruct exact original group+file order after Wait.
	dispatchOrder := make([]int, len(batches))
	for i := range dispatchOrder {
		dispatchOrder[i] = i
	}
	if parallelDispatch && len(dispatchOrder) > 1 {
		slices.SortStableFunc(dispatchOrder, func(a, b int) int {
			return cmp.Compare(batches[b].maxFileSize, batches[a].maxFileSize)
		})
	}

	var g errgroup.Group
	cancelRemaining := func(indices []int) {
		for _, batchIdx := range indices {
			batch := batches[batchIdx].files
			releasePluginInputSliceSources(batch, onSourcesReleased)
			for _, f := range batch {
				onFailure.incomplete(f)
			}
			batchErrs[batchIdx] = ctx.Err()
			clear(batch)
		}
	}
	launchBatch := func(batchIdx int, releaseGiant chan struct{}) {
		scheduled := batches[batchIdx]
		g.Go(func() error {
			defer func() {
				// Release the giant-batch cap before freeing the worker slot so the
				// next wake-up on resources.slots immediately sees giantSlots free.
				if releaseGiant != nil {
					<-releaseGiant
				}
				<-resources.slots
			}()
			// Each file owns a unique slot in fileDiags / fileNotices, so
			// concurrent batches share no state; diagnostics are emitted
			// serially in exact original group & file order after Wait.
			batchErrs[batchIdx] = dispatchOneBatchWithSlots(
				ctx,
				dispatch,
				scheduled,
				resources.builders,
				collectFixes,
				suggestionsMode,
				timing,
				func(slot int, d rule.RuleDiagnostic) {
					fileDiags[slot] = append(fileDiags[slot], d)
				},
				func(slot int, notice EslintPluginProtocolNotice) {
					fileNotices[slot] = append(fileNotices[slot], notice)
				},
				onFailure,
				onDispatched,
				onSourcesReleased,
			)
			return nil
		})
	}

	var giantOrder, normalOrder []int
	if parallelDispatch {
		for _, batchIdx := range dispatchOrder {
			if isGiantPluginBatch(batches[batchIdx]) {
				giantOrder = append(giantOrder, batchIdx)
			} else {
				normalOrder = append(normalOrder, batchIdx)
			}
		}
	}

	if parallelDispatch && len(giantOrder) > 0 {
		// Start giant batches immediately at t=0 (preserving LPT anti-straggler
		// tail) while bounding concurrent in-flight giant batches to one so
		// multiple worker isolates do not promote giant ASTs into Old Space
		// simultaneously. Remaining slots pull normal batches immediately.
		giantSlots := resources.giantConcurrencySlots()
		gi, ni := 0, 0
	dispatchLoop:
		for gi < len(giantOrder) || ni < len(normalOrder) {
			if ctx.Err() != nil {
				cancelRemaining(giantOrder[gi:])
				cancelRemaining(normalOrder[ni:])
				break
			}
			if ni == len(normalOrder) {
				// Only giant batches remain: acquire giantSlots before
				// resources.slots so a waiting giant batch never holds a
				// general dispatch slot needed by another unit sharing resources.
				select {
				case giantSlots <- struct{}{}:
				case <-ctx.Done():
					cancelRemaining(giantOrder[gi:])
					break dispatchLoop
				}
				select {
				case resources.slots <- struct{}{}:
				case <-ctx.Done():
					<-giantSlots
					cancelRemaining(giantOrder[gi:])
					break dispatchLoop
				}
				batchIdx := giantOrder[gi]
				gi++
				launchBatch(batchIdx, giantSlots)
				continue
			}

			select {
			case resources.slots <- struct{}{}:
			case <-ctx.Done():
				cancelRemaining(giantOrder[gi:])
				cancelRemaining(normalOrder[ni:])
				break dispatchLoop
			}
			if gi < len(giantOrder) {
				select {
				case giantSlots <- struct{}{}:
					batchIdx := giantOrder[gi]
					gi++
					launchBatch(batchIdx, giantSlots)
					continue
				default:
				}
			}
			batchIdx := normalOrder[ni]
			ni++
			launchBatch(batchIdx, nil)
		}
	} else {
	normalLoop:
		for idx, batchIdx := range dispatchOrder {
			select {
			case resources.slots <- struct{}{}:
			case <-ctx.Done():
				cancelRemaining(dispatchOrder[idx:])
				break normalLoop
			}
			launchBatch(batchIdx, nil)
		}
	}
	_ = g.Wait()

	var notices []EslintPluginProtocolNotice
	diagnosticCount := 0
	var firstRealErr error
	var canceledErr error
	batchOrder := make([]int, 0, 16)
	for _, gm := range groupMetas {
		diagStart := diagnosticCount
		noticeStart := len(notices)
		for slot := gm.fileStart; slot < gm.fileEnd; slot++ {
			for _, d := range fileDiags[slot] {
				onDiagnostic(d)
			}
			diagnosticCount += len(fileDiags[slot])
			notices = append(notices, fileNotices[slot]...)
		}
		batchOrder = batchOrder[:0]
		for b := gm.batchStart; b < gm.batchEnd; b++ {
			batchOrder = append(batchOrder, b)
		}
		if len(batchOrder) > 1 {
			slices.SortFunc(batchOrder, func(a, b int) int {
				return cmp.Compare(batches[a].minSlot, batches[b].minSlot)
			})
		}
		var groupErr error
		for _, b := range batchOrder {
			groupErr = preferPluginError(groupErr, batchErrs[b])
		}
		if groupErr != nil {
			if !errors.Is(groupErr, context.Canceled) {
				if firstRealErr == nil {
					firstRealErr = groupErr
				}
			} else if canceledErr == nil {
				canceledErr = groupErr
			}
		}
		if onBatch != nil {
			onBatch(pluginBatchRange{
				key:             gm.key,
				diagnosticStart: diagStart,
				diagnosticEnd:   diagnosticCount,
				noticeStart:     noticeStart,
				noticeEnd:       len(notices),
				err:             groupErr,
			})
		}
	}
	if firstRealErr != nil {
		return notices, firstRealErr
	}
	return notices, canceledErr
}

// EslintPluginProtocolNoticeKind identifies an unexpected or incomplete
// plugin result. Integrations decide how to present these notices.
type EslintPluginProtocolNoticeKind uint8

const (
	EslintPluginMissingFileResult EslintPluginProtocolNoticeKind = iota
	EslintPluginUnconfiguredDiagnostic
	EslintPluginTypeServiceRetirementFailed
)

// EslintPluginProtocolNotice describes a recoverable plugin response anomaly.
// The diagnostic stream remains usable, so notices are deliberately separate
// from DispatchError and its failure policy.
type EslintPluginProtocolNotice struct {
	Kind     EslintPluginProtocolNoticeKind
	FilePath string
	RuleName string
	Err      error
}

// EslintPluginDispatchOutcome is the result of one plugin dispatch.
// DispatchError is retained for surface logging. A non-cancellation failure
// also contributes a synthetic error diagnostic so it cannot produce a false
// successful lint result.
type EslintPluginDispatchOutcome struct {
	batches       []pluginBatchRange
	failurePath   string
	fileFailures  pluginFileFailures
	Diagnostics   []rule.RuleDiagnostic
	Notices       []EslintPluginProtocolNotice
	DispatchError error
}

// DispatchEslintPluginRulesAsync is the lower-level asynchronous dispatch
// primitive. RunPipeline owns its scheduling relative to native lint in
// product entrypoints.
func DispatchEslintPluginRulesAsync(
	ctx context.Context,
	dispatch EslintPluginDispatcher,
	inputs []EslintPluginFileInput,
	collectFixes bool,
	suggestionsMode string,
	timing *TimingCollector,
) <-chan EslintPluginDispatchOutcome {
	ch := make(chan EslintPluginDispatchOutcome, 1)
	go func() {
		outcome := DispatchEslintPluginRulesWithOutcome(
			ctx,
			dispatch,
			inputs,
			collectFixes,
			suggestionsMode,
			timing,
		)
		ch <- outcome
	}()
	return ch
}

// DispatchEslintPluginRulesWithOutcome dispatches plugin rules and collects
// their diagnostics into a structured result. RunPipeline applies product
// scheduling and failure policy around this lower-level operation.
func DispatchEslintPluginRulesWithOutcome(
	ctx context.Context,
	dispatch EslintPluginDispatcher,
	inputs []EslintPluginFileInput,
	collectFixes bool,
	suggestionsMode string,
	timing *TimingCollector,
) EslintPluginDispatchOutcome {
	var diagnostics []rule.RuleDiagnostic
	notices, err := dispatchEslintPluginRules(
		ctx,
		dispatch,
		slices.Clone(inputs),
		collectFixes,
		suggestionsMode,
		timing,
		func(diagnostic rule.RuleDiagnostic) {
			diagnostics = append(diagnostics, diagnostic)
		},
	)
	if err != nil && !errors.Is(err, context.Canceled) {
		diagnostics = append(diagnostics, NewEslintPluginErrorDiagnostic(
			eslintPluginDispatchFailurePath(inputs),
			"rslint/plugin-lint-error",
			"ESLint plugin lint dispatch failed: "+err.Error(),
		))
	}
	return EslintPluginDispatchOutcome{
		Diagnostics:   diagnostics,
		Notices:       notices,
		DispatchError: err,
	}
}

func eslintPluginDispatchFailurePath(inputs []EslintPluginFileInput) string {
	if len(inputs) > 0 {
		return inputs[0].Path
	}
	return ""
}

// The scheduler owns output reuse; the language encoder owns only scratch.
// Both caches are bounded separately and contain no Program references.
type pluginProjectionBuffers struct {
	syntax         estree.Builder
	output         [][]byte
	outputCapacity int
}

func (b *pluginProjectionBuffers) reset() {
	b.syntax.Reset()
	for index := range b.output {
		b.output[index] = b.output[index][:0]
	}
}

// Pack frames in stable blocks with a bounded total capacity. Growing storage
// never copies completed frames or invalidates their views. Overflow is owned.
func (b *pluginProjectionBuffers) allocate(size int) []byte {
	const limit = 4 << 20
	previous := 0
	for index, block := range b.output {
		start := len(block)
		if size <= cap(block)-start {
			b.output[index] = block[:start+size]
			return b.output[index][start : start+size : start+size]
		}
		previous = max(previous, cap(block))
	}
	if size > limit-b.outputCapacity {
		return make([]byte, size)
	}
	capacity := min(limit-b.outputCapacity, max(size, 2*previous, 64<<10))
	block := make([]byte, size, capacity)
	b.output = append(b.output, block)
	b.outputCapacity += capacity
	return block[:size:size]
}

type scheduledPluginBatch struct {
	key           string
	ruleContextID *lazyRuleContextID
	files         []EslintPluginFileInput
	slots         []int
	minSlot       int
	maxFileSize   int
}

// dispatchOneBatch sends one batch's reverse request and rebuilds its
// diagnostics through onDiagnostic. A panic is trapped and returned as an error
// so a worker-side failure can't crash the driver process (each batch runs in
// its own goroutine, so a panic must be trapped here rather than escaping).
func dispatchOneBatch(
	ctx context.Context,
	dispatch EslintPluginDispatcher,
	batch []EslintPluginFileInput,
	builders chan *pluginProjectionBuffers,
	collectFixes bool,
	suggestionsMode string,
	timing *TimingCollector,
	onDiagnostic DiagnosticHandler,
	onNotice func(EslintPluginProtocolNotice),
	onFailure pluginFileFailureHandler,
	onDispatched func(EslintPluginLintRequest),
) error {
	var onSlotDiagnostic func(int, rule.RuleDiagnostic)
	if onDiagnostic != nil {
		onSlotDiagnostic = func(_ int, d rule.RuleDiagnostic) { onDiagnostic(d) }
	}
	var onSlotNotice func(int, EslintPluginProtocolNotice)
	if onNotice != nil {
		onSlotNotice = func(_ int, n EslintPluginProtocolNotice) { onNotice(n) }
	}
	return dispatchOneBatchWithSlots(
		ctx,
		dispatch,
		scheduledPluginBatch{files: batch},
		builders,
		collectFixes,
		suggestionsMode,
		timing,
		onSlotDiagnostic,
		onSlotNotice,
		onFailure,
		onDispatched,
		nil,
	)
}

func dispatchOneBatchWithSlots(
	ctx context.Context,
	dispatch EslintPluginDispatcher,
	scheduled scheduledPluginBatch,
	builders chan *pluginProjectionBuffers,
	collectFixes bool,
	suggestionsMode string,
	timing *TimingCollector,
	onDiagnostic func(int, rule.RuleDiagnostic),
	onNotice func(int, EslintPluginProtocolNotice),
	onFailure pluginFileFailureHandler,
	onDispatched func(EslintPluginLintRequest),
	onSourcesReleased func([]*ast.SourceFile),
) (err error) {
	batch, slots := scheduled.files, scheduled.slots
	offset := 0
	var activeWindow []EslintPluginFileInput
	var projected []*ast.SourceFile
	flushProjected := func() {
		if len(projected) > 0 {
			onSourcesReleased(projected)
			clear(projected)
			projected = nil
		}
	}
	defer func() {
		flushProjected()
		releasePluginInputSliceSources(batch, onSourcesReleased)
		clear(batch)
	}()
	defer func() {
		if r := recover(); r != nil {
			markPluginFilesIncomplete(onFailure, activeWindow, batch[offset:])
			setPluginDispatchPanicErr(&err, r)
		}
	}()
	// Output buffers stay exclusive until dispatch returns, including errors
	// and cancellation. No publication/reader lifetime enters the encoder.
	var builder *pluginProjectionBuffers
	releaseBuilder := func() {
		if builder != nil {
			builder.reset()
			select {
			case builders <- builder:
			default:
			}
			builder = nil
		}
	}
	defer releaseBuilder()
	var output *EslintPluginBatch
	releaseOutput := func() {
		current := output
		output = nil
		if current != nil && current.Release != nil {
			current.Release()
		}
	}
	defer releaseOutput()
	var windowCanceledErr error
	for offset < len(batch) {
		if err := ctx.Err(); err != nil {
			markPluginFilesIncomplete(onFailure, batch[offset:])
			return err
		}
		var outputErr error
		output, outputErr = dispatch.OpenBatch(ctx)
		if outputErr != nil {
			markPluginFilesIncomplete(onFailure, batch[offset:])
			return outputErr
		}
		if output == nil || output.Dispatch == nil {
			markPluginFilesIncomplete(onFailure, batch[offset:])
			return errors.New("plugin dispatcher returned an invalid batch")
		}
		window := make([]EslintPluginFileInput, 0, min(pluginWindowFiles, len(batch)-offset))
		activeWindow = window
		var windowSlots []int
		if slots != nil {
			windowSlots = make([]int, 0, min(pluginWindowFiles, len(batch)-offset))
		}
		bytes := 0
		for offset < len(batch) && len(window) < pluginWindowFiles {
			input := batch[offset]
			if input.Frame != nil && len(window) > 0 && bytes+len(input.Frame) > pluginWindowBytes {
				break
			}
			if input.Frame != nil && output.hasAllocator() {
				data, allocErr := output.allocate(len(input.Frame))
				if allocErr != nil {
					markPluginFilesIncomplete(onFailure, window, batch[offset:])
					activeWindow = nil
					if ctxErr := ctx.Err(); ctxErr != nil {
						return ctxErr
					}
					return allocErr
				}
				copy(data, input.Frame)
				input.Frame = data
			}
			if input.DiagnosticSource == nil && input.SourceFile != nil {
				input.DiagnosticSource = input.SourceFile
			}
			if input.Frame == nil && input.FrameError == "" {
				if builder == nil {
					select {
					case builder = <-builders:
					default:
						builder = new(pluginProjectionBuffers)
					}
				}
				var allocated []byte
				var allocErr error
				frame, projectErr := projectPluginFrame(ctx, &builder.syntax, &input, func(size int) ([]byte, error) {
					if len(window) > 0 && bytes+size > pluginWindowBytes {
						return nil, errPluginWindowFull
					}
					if output.hasAllocator() {
						data, err := output.allocate(size)
						if err != nil {
							allocErr = err
							return nil, err
						}
						allocated = data
						return allocated, nil
					}
					return builder.allocate(size), nil
				})
				if projectErr != nil {
					if allocated != nil && output.Discard != nil {
						output.Discard(allocated)
					}
					// The frame was sized before allocation. Leave this input untouched
					// and rebuild it in the next window; no transport lease crosses windows.
					if errors.Is(projectErr, errPluginWindowFull) {
						break
					}
					if allocErr != nil {
						markPluginFilesIncomplete(onFailure, window, batch[offset:])
						activeWindow = nil
						if ctxErr := ctx.Err(); ctxErr != nil {
							return ctxErr
						}
						return allocErr
					}
					if ctx.Err() != nil {
						markPluginFilesIncomplete(onFailure, window, batch[offset:])
						activeWindow = nil
						return ctx.Err()
					}
					input.FrameError = projectErr.Error()
				} else {
					input.Frame = frame
				}
			}
			// Projection has consumed the syntax borrow. Metadata keeps only its
			// diagnostic frame; no original input slot pins completed ASTs.
			if onSourcesReleased != nil && input.SourceFile != nil {
				if projected == nil {
					projected = make([]*ast.SourceFile, 0, min(pluginWindowFiles, len(batch)-offset))
				}
				projected = append(projected, input.SourceFile)
			}
			input.SourceFile = nil
			if slots != nil {
				windowSlots = append(windowSlots, slots[offset])
			}
			window = append(window, input)
			activeWindow = window
			batch[offset] = EslintPluginFileInput{}
			offset++
			if input.FrameError == "" {
				bytes += len(input.Frame)
			}
		}
		flushProjected()
		if len(window) == 0 {
			activeWindow = nil
			releaseOutput()
			continue
		}
		ready := make([]EslintPluginFileInput, 0, len(window))
		failed := make([]EslintPluginFileInput, 0)
		var failedSlots []int
		failures := &EslintPluginLintResult{}
		for wIdx, input := range window {
			if input.FrameError != "" {
				failed = append(failed, input)
				if windowSlots != nil {
					failedSlots = append(failedSlots, windowSlots[wIdx])
				}
				failures.Results = append(failures.Results, EslintPluginFileResult{FilePath: input.Path, ParseError: input.FrameError})
			} else {
				ready = append(ready, input)
			}
		}
		if len(ready) == 0 {
			releaseOutput()
			if err := applyEslintPluginResultsWithSlots(window, windowSlots, failures, timing, onDiagnostic, onNotice, onFailure); err != nil {
				markPluginFilesIncomplete(onFailure, batch[offset:])
				activeWindow = nil
				return err
			}
			activeWindow = nil
			continue
		}
		req := buildEslintPluginRequest(ready, collectFixes, suggestionsMode, timing != nil)
		req.batchKey = scheduled.key
		req.ruleContextID = scheduled.ruleContextID
		// Results use source/rule metadata. Drop their frame references and
		// oversized scratch buffers before dispatch. Owned output remains borrowed
		// until return; shared publication consumes the producer's byte access.
		for index := range window {
			window[index].Frame = nil
		}
		for index := range ready {
			ready[index].Frame = nil
		}
		if builder != nil {
			builder.reset()
		}
		if onDispatched != nil {
			onDispatched(req)
		}
		res, dispatchErr := output.Dispatch(ctx, req)
		releaseOutput()
		releaseBuilder()
		if dispatchErr != nil {
			if err := applyEslintPluginResultsWithSlots(failed, failedSlots, failures, timing, onDiagnostic, onNotice, onFailure); err != nil {
				markPluginFilesIncomplete(onFailure, ready, batch[offset:])
				activeWindow = nil
				return err
			}
			markPluginFilesIncomplete(onFailure, ready, batch[offset:])
			activeWindow = nil
			return dispatchErr
		}
		if res != nil {
			failures.Results = append(failures.Results, res.Results...)
		}
		if err := applyEslintPluginResultsWithSlots(window, windowSlots, failures, timing, onDiagnostic, onNotice, onFailure); err != nil {
			if errors.Is(err, context.Canceled) && ctx.Err() == nil {
				windowCanceledErr = err
				activeWindow = nil
				continue
			}
			markPluginFilesIncomplete(onFailure, batch[offset:])
			activeWindow = nil
			return err
		}
		activeWindow = nil
	}
	return windowCanceledErr
}

func markPluginFilesIncomplete(onFailure pluginFileFailureHandler, groups ...[]EslintPluginFileInput) {
	if onFailure == nil {
		return
	}
	for _, files := range groups {
		for _, f := range files {
			onFailure.incomplete(f)
		}
	}
}

func setPluginDispatchPanicErr(err *error, r any) {
	if cause, ok := r.(error); ok {
		*err = fmt.Errorf("eslint-plugin dispatch panicked: %w", cause)
	} else {
		*err = fmt.Errorf("eslint-plugin dispatch panicked: %v", r)
	}
}

func recoverPluginDispatchPanic(err *error) {
	if r := recover(); r != nil {
		setPluginDispatchPanicErr(err, r)
	}
}

// dispatchConcurrency bounds how many plugin-lint batches are dispatched
// concurrently. The Node worker pool defaults to up to 6 workers (capped at the
// core count; see worker-pool.ts), so to keep it saturated the in-flight batch
// count must at least match that worker count; a 1-batch buffer on top lets a
// freed worker pick up the next batch's tasks from the shared queue without
// idling during the Go↔Node round trip between batches. Capping it keeps a
// heavily fragmented file set from dispatching every batch's reverse request at
// once — Each bounded file window is one batch. Byte-heavy windows may make
// smaller sequential requests while retaining this same concurrency slot.
func dispatchConcurrency() int {
	const poolWorkers = 6 // mirrors the default Node worker pool cap (worker-pool.ts)
	const roundTripBuffer = 1
	n := max(1, runtime.GOMAXPROCS(0))
	if n > poolWorkers {
		n = poolWorkers
	}
	return n + roundTripBuffer
}

type eslintPluginGroup struct {
	key   string
	files []EslintPluginFileInput
}

type pluginRuleEntryKey struct {
	name       string
	optionsPtr *any
	optionsLen int
}

type pluginBatchCacheKey struct {
	configKey string
	cwd       string
}

// preparedPluginRuleSignature caches the sorted JSON rule-options signature
// and (configKey, cwd) -> batchKey map for files originating from a shared
// PreparedRuleSet. It retains no PreparedRuleSet, RuleEnvironment, Run
// closures, or SourceFile references.
type preparedPluginRuleSignature struct {
	entries []pluginRuleEntryKey

	sigOnce   sync.Once
	rulesJSON []byte
	sigFailed bool

	batches sync.Map // pluginBatchCacheKey -> string
}

func newPreparedPluginRuleSignature(rules []rule.ConfiguredRule) *preparedPluginRuleSignature {
	entries := make([]pluginRuleEntryKey, len(rules))
	for i, r := range rules {
		entries[i] = pluginRuleEntryKey{
			name:       r.Name,
			optionsPtr: unsafe.SliceData(r.Options),
			optionsLen: len(r.Options),
		}
	}
	return &preparedPluginRuleSignature{entries: entries}
}

func (s *preparedPluginRuleSignature) matches(rules []rule.ConfiguredRule) bool {
	if s == nil || len(s.entries) != len(rules) {
		return false
	}
	for i := range rules {
		e := s.entries[i]
		r := rules[i]
		if r.Name != e.name || len(r.Options) != e.optionsLen || unsafe.SliceData(r.Options) != e.optionsPtr {
			return false
		}
	}
	return true
}

func (s *preparedPluginRuleSignature) batchKey(configKey, cwd string, rules []rule.ConfiguredRule) (string, bool) {
	cacheKey := pluginBatchCacheKey{configKey: configKey, cwd: cwd}
	if cached, ok := s.batches.Load(cacheKey); ok {
		return cached.(string), true //nolint:forcetypeassert // Private map stores only string.
	}
	s.sigOnce.Do(func() {
		b, err := marshalEslintPluginRuleSig(rules)
		if err != nil {
			s.sigFailed = true
			return
		}
		s.rulesJSON = b
	})
	if s.sigFailed {
		return "", false
	}
	key, err := marshalEslintPluginBatchKey(configKey, cwd, s.rulesJSON)
	if err != nil {
		return "", false
	}
	actual, _ := s.batches.LoadOrStore(cacheKey, key)
	return actual.(string), true //nolint:forcetypeassert // Private map stores only string.
}

type pluginRuleSigItem struct {
	Name    string `json:"name"`
	Options []any  `json:"options"`
}

func marshalEslintPluginRuleSig(rules []rule.ConfiguredRule) ([]byte, error) {
	sig := make([]pluginRuleSigItem, len(rules))
	sorted := true
	for i, r := range rules {
		sig[i] = pluginRuleSigItem{Name: r.Name, Options: r.Options}
		if i > 0 && sig[i-1].Name > sig[i].Name {
			sorted = false
		}
	}
	if !sorted {
		slices.SortFunc(sig, func(a, b pluginRuleSigItem) int {
			return cmp.Compare(a.Name, b.Name)
		})
	}
	return json.Marshal(sig)
}

func marshalEslintPluginBatchKey(configKey, cwd string, rulesJSON []byte) (string, error) {
	b, err := json.Marshal(struct {
		ConfigKey string          `json:"configKey"`
		Cwd       string          `json:"cwd,omitempty"`
		Rules     json.RawMessage `json:"rules"`
	}{configKey, cwd, rulesJSON})
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// groupEslintPluginFiles buckets files by (configKey + cwd + rule-config
// signature). A batch shares a single `rules` map and request `cwd` on the wire, so every file
// in it must agree on the configured rules' names AND options. Severity is
// deliberately NOT part of the key: it never travels on the wire (only options
// do) and is reattached per-file in applyEslintPluginResults, so two files
// configuring the same rule at different severities produce a byte-identical
// request and SHOULD share a batch rather than needlessly fragment the pool.
func groupEslintPluginFiles(files []EslintPluginFileInput) []eslintPluginGroup {
	type sliceCacheKey struct {
		configKey  string
		cwd        string
		rulesFirst *rule.ConfiguredRule
		rulesLen   int
	}
	index := make(map[string]int)
	var sliceCache map[sliceCacheKey]string
	var groups []eslintPluginGroup
	for _, f := range files {
		var key string
		resolved := false
		if f.ruleSig != nil && f.ruleSig.matches(f.Rules) {
			if cachedKey, ok := f.ruleSig.batchKey(f.ConfigKey, f.Cwd, f.Rules); ok {
				key = cachedKey
				resolved = true
			} else {
				key = f.Path
				resolved = true
			}
		}
		if !resolved {
			sk := sliceCacheKey{
				configKey:  f.ConfigKey,
				cwd:        f.Cwd,
				rulesFirst: unsafe.SliceData(f.Rules),
				rulesLen:   len(f.Rules),
			}
			if cached, ok := sliceCache[sk]; ok {
				key = cached
			} else {
				var ok bool
				key, ok = eslintPluginBatchKeyChecked(f)
				if ok {
					if sliceCache == nil {
						sliceCache = make(map[sliceCacheKey]string)
					}
					sliceCache[sk] = key
				}
			}
		}
		i, ok := index[key]
		if !ok {
			i = len(groups)
			index[key] = i
			groups = append(groups, eslintPluginGroup{key: key})
		}
		groups[i].files = append(groups[i].files, f)
	}
	return groups
}

func eslintPluginBatchKey(f EslintPluginFileInput) string {
	key, _ := eslintPluginBatchKeyChecked(f)
	return key
}

func eslintPluginBatchKeyChecked(f EslintPluginFileInput) (string, bool) {
	rulesJSON, err := marshalEslintPluginRuleSig(f.Rules)
	if err != nil {
		// A non-serializable option value would break
		// the batch key. Fall back to a per-file key so the file lints in its own
		// batch rather than silently mis-grouping with others.
		return f.Path, false
	}
	key, err := marshalEslintPluginBatchKey(f.ConfigKey, f.Cwd, rulesJSON)
	if err != nil {
		return f.Path, false
	}
	return key, true
}

func buildEslintPluginRequest(batch []EslintPluginFileInput, collectFixes bool, suggestionsMode string, collectTiming bool) EslintPluginLintRequest {
	rules := map[string]EslintPluginRuleConfig{}
	for _, r := range batch[0].Rules {
		rules[r.Name] = EslintPluginRuleConfig{Options: r.Options}
	}
	wireFiles := make([]EslintPluginLintFile, 0, len(batch))
	for _, f := range batch {
		wireFiles = append(wireFiles, EslintPluginLintFile{
			Path:              f.Path,
			Frame:             f.Frame[:len(f.Frame):len(f.Frame)],
			ConfigKey:         f.ConfigKey,
			LanguageOptions:   f.LanguageOptions,
			Settings:          f.Settings,
			TypeServices:      f.TypeServices,
			Scope:             f.Scope,
			languageOptionsID: f.languageOptionsID,
			settingsID:        f.settingsID,
		})
	}
	return EslintPluginLintRequest{
		Cwd:             batch[0].Cwd,
		Files:           wireFiles,
		Rules:           rules,
		CollectFixes:    collectFixes,
		SuggestionsMode: suggestionsMode,
		CollectTiming:   collectTiming,
	}
}

func applyEslintPluginResultsWithSlots(
	batch []EslintPluginFileInput,
	slots []int,
	res *EslintPluginLintResult,
	timing *TimingCollector,
	onDiagnostic func(int, rule.RuleDiagnostic),
	onNotice func(int, EslintPluginProtocolNotice),
	onFailure pluginFileFailureHandler,
) error {
	byPath := map[string]*EslintPluginFileResult{}
	for i := range res.Results {
		byPath[res.Results[i].FilePath] = &res.Results[i]
	}
	var canceledErr error
	for idx, f := range batch {
		slot := idx
		if idx < len(slots) {
			slot = slots[idx]
		}
		fr, ok := byPath[f.Path]
		if !ok {
			if onNotice != nil {
				onNotice(slot, EslintPluginProtocolNotice{
					Kind:     EslintPluginMissingFileResult,
					FilePath: f.Path,
				})
			}
			onFailure.incomplete(f)
			continue
		}
		if fr.Cancelled {
			onFailure.incomplete(f)
			canceledErr = context.Canceled
			continue
		}
		if timing != nil && len(fr.RuleTimes) > 0 {
			timing.addFileRuleTimesMS(fr.FilePath, fr.RuleTimes)
		}

		tsf, ok := eslintPluginSourceFile(f)
		if !ok || fr.ParseError != "" {
			onFailure.incomplete(f)
			if onDiagnostic != nil {
				if !ok {
					onDiagnostic(slot, makeEslintPluginErrorDiagnostic(f.Path, newTextSourceFile(""),
						"rslint/plugin-lint-error", "ESLint plugin lint failed: no source frame for "+f.Path))
				} else if fr.ParseError != eslintPluginShutdownSentinel {
					onDiagnostic(slot, makeEslintPluginErrorDiagnostic(f.Path, tsf,
						"rslint/plugin-lint-error", "ESLint plugin lint failed: "+fr.ParseError))
				}
			}
			continue
		}
		sevByRule := map[string]rule.DiagnosticSeverity{}
		for _, cr := range f.Rules {
			sevByRule[cr.Name] = cr.Severity
		}
		text := tsf.Text()
		// The worker computes every offset against the BOM-stripped source (it
		// slices a leading BOM before parsing), which is the one coordinate
		// space rslint uses as well — see eslintPluginSourceFile. So worker
		// offsets land in this frame as they stand (with rebuildEslintPluginFix
		// preserving ESLint's [-1, end] BOM-removal sentinel).
		clamp := func(p int) int {
			if p < 0 {
				return 0
			}
			if p > len(text) {
				return len(text)
			}
			return p
		}

		unknownRule := false
		// Rule throws are authoritative — the editor never renders stderr,
		// so surface each as a visible diagnostic.
		var failedRules []string
		for _, re := range fr.RuleErrors {
			if onFailure != nil {
				if severity, known := sevByRule[re.Rule]; !known {
					unknownRule = true
				} else if severity == rule.SeverityError && !slices.Contains(failedRules, re.Rule) {
					failedRules = append(failedRules, re.Rule)
				}
			}
			if onDiagnostic != nil {
				onDiagnostic(slot, makeEslintPluginErrorDiagnostic(f.Path, tsf, re.Rule,
					"rule error: "+re.Message))
			}
		}

		for _, d := range fr.Diagnostics {
			sev, known := sevByRule[d.RuleName]
			start := clamp(d.StartPos)
			end := clamp(d.EndPos)
			if end < start {
				end = start
			}
			fixes, fixErr := rebuildEslintPluginFixes(d.Fixes, text, clamp)
			if fixErr != nil {
				for _, rem := range batch[idx:] {
					onFailure.incomplete(rem)
				}
				return fmt.Errorf("eslint-plugin %q fix for %q: %w", d.RuleName, f.Path, fixErr)
			}
			suggestions, suggestionErr := rebuildEslintPluginSuggestions(d.Suggestions, text, clamp)
			if suggestionErr != nil {
				for _, rem := range batch[idx:] {
					onFailure.incomplete(rem)
				}
				return fmt.Errorf("eslint-plugin %q suggestion for %q: %w", d.RuleName, f.Path, suggestionErr)
			}
			rd := rule.RuleDiagnostic{
				RuleName:    d.RuleName,
				Range:       core.NewTextRange(start, end),
				Message:     rule.RuleMessage{Id: d.MessageId, Description: d.Message},
				SourceFile:  tsf,
				FilePath:    f.Path,
				Severity:    sev,
				FixesPtr:    fixes,
				Suggestions: suggestions,
			}
			if !known {
				unknownRule = true
				if onNotice != nil {
					onNotice(slot, EslintPluginProtocolNotice{Kind: EslintPluginUnconfiguredDiagnostic, FilePath: f.Path, RuleName: d.RuleName})
				}
				rd.Severity = rule.SeverityError
				// The worker may have claimed the name of a completed native rule.
				rd.Origin = rule.DiagnosticOriginPluginFailure
			}
			if onDiagnostic != nil {
				onDiagnostic(slot, rd)
			}
		}
		if unknownRule {
			// A mislabeled finding leaves the configured plugin counts ambiguous.
			onFailure.incomplete(f)
		} else if len(failedRules) != 0 {
			onFailure(f.Path, PluginFileFailure{Rules: failedRules})
		}
	}
	return canceledErr
}

type pluginFileFailureHandler func(path string, failure PluginFileFailure)

func (report pluginFileFailureHandler) incomplete(file EslintPluginFileInput) {
	if report == nil {
		return
	}
	failure := PluginFileFailure{FileIncomplete: true}
	for _, configured := range file.Rules {
		if configured.Severity == rule.SeverityError {
			failure.Rules = append(failure.Rules, configured.Name)
		}
	}
	report(file.Path, failure)
}

// Diagnostics use the same BOM-stripped source that was frozen in the frame.
// Joined work can use its leased SourceFile; detached work owns only the text.
func eslintPluginSourceFile(f EslintPluginFileInput) (ast.SourceFileLike, bool) {
	if f.DiagnosticSource != nil {
		return f.DiagnosticSource, true
	}
	if f.SourceFile != nil {
		return f.SourceFile, true
	}
	if f.Text != nil {
		return newTextSourceFile(strings.TrimPrefix(*f.Text, utils.BOM)), true
	}
	return nil, false
}

func makeEslintPluginErrorDiagnostic(path string, sf ast.SourceFileLike, ruleName, msg string) rule.RuleDiagnostic {
	return rule.RuleDiagnostic{
		Origin:     rule.DiagnosticOriginPluginFailure,
		RuleName:   ruleName,
		Range:      core.NewTextRange(0, 0),
		Message:    rule.RuleMessage{Description: msg},
		SourceFile: sf,
		FilePath:   path,
		Severity:   rule.SeverityError,
	}
}

// NewEslintPluginErrorDiagnostic builds a synthetic error diagnostic for an
// ESLint-plugin lint failure that has no per-file source location — e.g. a
// total dispatch failure where the whole batch never ran. The CLI appends it
// to the diagnostic set so the failure affects the exit code instead of being
// a stderr-only false green; path anchors it to a file for rendering.
func NewEslintPluginErrorDiagnostic(path, ruleName, msg string) rule.RuleDiagnostic {
	return makeEslintPluginErrorDiagnostic(path, newTextSourceFile(""), ruleName, msg)
}

//nolint:nilnil // Absent fixes are represented by a nil slice pointer.
func rebuildEslintPluginFixes(fixes []EslintPluginFix, source string, clamp func(int) int) (*[]rule.RuleFix, error) {
	if len(fixes) == 0 {
		return nil, nil
	}
	out := make([]rule.RuleFix, 0, len(fixes))
	for _, fx := range fixes {
		rebuilt, err := rebuildEslintPluginFix(fx, source, clamp)
		if err != nil {
			return nil, err
		}
		out = append(out, rebuilt)
	}
	return &out, nil
}

func rebuildEslintPluginFix(fix EslintPluginFix, source string, clamp func(int) int) (rule.RuleFix, error) {
	var start, end int
	if fix.Range[0] == -1 && fix.Range[1] >= 0 {
		// Preserve ESLint's [-1, end] BOM-removal autofix sentinel (e.g.
		// [-1, 0] to strip a leading BOM without touching source bytes).
		start = -1
		end = clamp(fix.Range[1])
	} else {
		start = clamp(fix.Range[0])
		end = max(start, clamp(fix.Range[1]))
	}
	var text string
	if len(fix.Parts) > 0 {
		// A merged fix remains atomic, but its untouched gaps must come from
		// the frozen source: JSON text cannot preserve arbitrary source bytes.
		var builder strings.Builder
		for _, part := range fix.Parts {
			if part.SourceRange != nil {
				r := *part.SourceRange
				if r[0] < 0 || r[1] < r[0] || r[1] > len(source) {
					return rule.RuleFix{}, fmt.Errorf("malformed plugin fix sourceRange [%d,%d] for source length %d", r[0], r[1], len(source))
				}
				builder.WriteString(source[r[0]:r[1]])
			} else {
				builder.WriteString(part.Text)
			}
		}
		text = builder.String()
	} else {
		text = fix.Text
	}
	return rule.RuleFix{Text: text, Range: core.NewTextRange(start, end)}, nil
}

//nolint:nilnil // Absent suggestions are represented by a nil slice pointer.
func rebuildEslintPluginSuggestions(suggestions []EslintPluginSuggestion, source string, clamp func(int) int) (*[]rule.RuleSuggestion, error) {
	if len(suggestions) == 0 {
		return nil, nil
	}
	out := make([]rule.RuleSuggestion, 0, len(suggestions))
	for _, s := range suggestions {
		fixes := make([]rule.RuleFix, 0, len(s.Fixes))
		for _, fx := range s.Fixes {
			rebuilt, err := rebuildEslintPluginFix(fx, source, clamp)
			if err != nil {
				return nil, err
			}
			fixes = append(fixes, rebuilt)
		}
		out = append(out, rule.RuleSuggestion{
			Message:  rule.RuleMessage{Id: s.MessageId, Description: s.Desc, Data: s.Data},
			FixesArr: fixes,
		})
	}
	return &out, nil
}

func (input *EslintPluginFileInput) pluginSourceType() string {
	if sourceType, _ := input.LanguageOptions["sourceType"].(string); sourceType != "" {
		return sourceType
	}
	return "module"
}

func (input *EslintPluginFileInput) usesTSESTree() bool {
	return input.TypeServices != nil && !input.TypeServices.SyntaxOnly
}

func projectPluginFrame(ctx context.Context, builder *estree.Builder, input *EslintPluginFileInput, allocate func(int) ([]byte, error)) ([]byte, error) {
	if input.SourceFile == nil {
		return nil, errors.New("plugin ESTree projection requires the Program SourceFile")
	}
	if input.Text == nil {
		return nil, errors.New("plugin ESTree projection requires the source snapshot")
	}
	text := *input.Text
	hasBOM := strings.HasPrefix(text, "\ufeff")
	if strings.TrimPrefix(text, "\ufeff") != input.SourceFile.Text() {
		return nil, errors.New("plugin source snapshot does not match Program syntax")
	}
	return builder.BuildInto(ctx, input.SourceFile, estree.Options{
		SourceType: input.pluginSourceType(),
		HasBOM:     hasBOM,
		TSESTree:   input.usesTSESTree(),
	}, allocate)
}
