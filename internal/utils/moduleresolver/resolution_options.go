package moduleresolver

import (
	"encoding/binary"
	"maps"
	"reflect"
	"slices"
	"unsafe"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/zeebo/xxh3"
)

type optionsDigest = xxh3.Uint128

// OptionsDigest is the canonical 128-bit hash identity of a PreparedOptions snapshot.
type OptionsDigest = optionsDigest

// PreparedOptions is an immutable snapshot of runtime resolution options. It
// owns its lists and maps and can be shared across requests and goroutines.
// It retains no Program or filesystem state.
type PreparedOptions struct {
	options          Options
	raw              Options
	key              optionsDigest
	aliases          *compiledAliasMatcher
	fallbacks        *compiledAliasMatcher
	dirInvariant     bool
	hasRelativePaths bool
}

// PrepareOptions copies options and encodes their cache identity once. Nil
// and empty lists retain distinct identities, including when defaults apply.
// Later mutations to the caller's options do not change this snapshot.
func PrepareOptions(options Options) *PreparedOptions {
	options.prepared = nil
	options.Extensions = slices.Clone(options.Extensions)
	options.Modules = slices.Clone(options.Modules)
	options.Paths = slices.Clone(options.Paths)
	options.Conditions = slices.Clone(options.Conditions)
	options.MainFiles = slices.Clone(options.MainFiles)
	options.ExtensionAliases = maps.Clone(options.ExtensionAliases)
	for name, extensions := range options.ExtensionAliases {
		options.ExtensionAliases[name] = slices.Clone(extensions)
	}
	options.Aliases = cloneAliases(options.Aliases)
	options.Fallbacks = cloneAliases(options.Fallbacks)
	options.MainFields = slices.Clone(options.MainFields)
	for i := range options.MainFields {
		options.MainFields[i].Name = slices.Clone(options.MainFields[i].Name)
	}
	options.AliasFields = slices.Clone(options.AliasFields)
	for i := range options.AliasFields {
		options.AliasFields[i] = slices.Clone(options.AliasFields[i])
	}
	key := encodeOptionsDigest(options)
	defaulted := defaultOptions(options)
	aliases := compileAliasMatcher(defaulted.Aliases)
	fallbacks := compileAliasMatcher(defaulted.Fallbacks)
	aliasesCanMatchAbs := aliases != nil && aliases.canMatchAbsolute
	return &PreparedOptions{
		options:          defaulted,
		raw:              options,
		key:              key,
		aliases:          aliases,
		fallbacks:        fallbacks,
		dirInvariant:     isDirectoryInvariant(defaulted, aliasesCanMatchAbs),
		hasRelativePaths: pathsHaveRelativeEntry(defaulted.Paths),
	}
}

// encodeOptionsDigest hashes every field of Options canonically without
// encoding/json reflection, preserving nil-vs-empty distinctions.
func encodeOptionsDigest(options Options) optionsDigest {
	var stackBuf [512]byte
	buf := stackBuf[:0]
	buf = appendStringSlice(buf, options.Extensions)
	buf = appendStringSlice(buf, options.Modules)
	buf = appendStringSlice(buf, options.Paths)
	buf = appendStringSlice(buf, options.Conditions)
	buf = appendStringSliceMap(buf, options.ExtensionAliases)
	buf = appendAliases(buf, options.Aliases)
	buf = appendAliases(buf, options.Fallbacks)
	buf = appendMainFields(buf, options.MainFields)
	buf = appendStringSlice(buf, options.MainFiles)
	buf = appendStringSliceSlice(buf, options.AliasFields)

	var flags uint16
	if options.FullySpecified {
		flags |= 1 << 0
	}
	if options.IgnoreExports {
		flags |= 1 << 1
	}
	if options.LiteralPaths {
		flags |= 1 << 2
	}
	if options.PreserveSymlinks {
		flags |= 1 << 3
	}
	if options.NoDirectory {
		flags |= 1 << 4
	}
	if options.NodeMain {
		flags |= 1 << 5
	}
	if options.NodeExports {
		flags |= 1 << 6
	}
	if options.AliasPackageTargets {
		flags |= 1 << 7
	}
	if options.NoSelfReference {
		flags |= 1 << 8
	}
	buf = binary.LittleEndian.AppendUint16(buf, flags)
	return xxh3.Hash128(buf)
}

func appendLenString(buf []byte, s string) []byte {
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(s)))
	return append(buf, s...)
}

func appendStringSlice(buf []byte, ss []string) []byte {
	if ss == nil {
		return append(buf, 0)
	}
	buf = append(buf, 1)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(ss)))
	for _, s := range ss {
		buf = appendLenString(buf, s)
	}
	return buf
}

func appendStringSliceSlice(buf []byte, sss [][]string) []byte {
	if sss == nil {
		return append(buf, 0)
	}
	buf = append(buf, 1)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(sss)))
	for _, ss := range sss {
		buf = appendStringSlice(buf, ss)
	}
	return buf
}

func appendStringSliceMap(buf []byte, m map[string][]string) []byte {
	if m == nil {
		return append(buf, 0)
	}
	buf = append(buf, 1)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(m)))
	if len(m) == 0 {
		return buf
	}
	if len(m) == 1 {
		for k, v := range m {
			buf = appendLenString(buf, k)
			buf = appendStringSlice(buf, v)
		}
		return buf
	}
	var stackKeys [16]string
	var keys []string
	if len(m) <= len(stackKeys) {
		keys = stackKeys[:0]
	} else {
		keys = make([]string, 0, len(m))
	}
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		buf = appendLenString(buf, k)
		buf = appendStringSlice(buf, m[k])
	}
	return buf
}

func appendAliases(buf []byte, aliases []Alias) []byte {
	if aliases == nil {
		return append(buf, 0)
	}
	buf = append(buf, 1)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(aliases)))
	for _, alias := range aliases {
		buf = appendLenString(buf, alias.Name)
		buf = appendStringSlice(buf, alias.Targets)
		var flags byte
		if alias.OnlyModule {
			flags |= 1 << 0
		}
		if alias.Ignore {
			flags |= 1 << 1
		}
		buf = append(buf, flags)
	}
	return buf
}

func appendMainFields(buf []byte, fields []MainField) []byte {
	if fields == nil {
		return append(buf, 0)
	}
	buf = append(buf, 1)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(fields)))
	for _, field := range fields {
		buf = appendStringSlice(buf, field.Name)
		if field.ForceRelative {
			buf = append(buf, 1)
		} else {
			buf = append(buf, 0)
		}
	}
	return buf
}

func cloneAliases(aliases []Alias) []Alias {
	aliases = slices.Clone(aliases)
	for i := range aliases {
		aliases[i].Targets = slices.Clone(aliases[i].Targets)
	}
	return aliases
}

func defaultOptions(options Options) Options {
	if options.Extensions == nil {
		options.Extensions = DefaultExtensions()
	}
	if options.Modules == nil {
		options.Modules = []string{"node_modules"}
	}
	if options.Conditions == nil {
		options.Conditions = []string{"node", "require", "import"}
	}
	return options
}

// PreserveSymlinks reports the snapshot's importer and target path policy.
func (options *PreparedOptions) PreserveSymlinks() bool {
	return options != nil && options.options.PreserveSymlinks
}

// Extensions returns the snapshot's effective runtime lookup extensions.
// Callers must not mutate the returned slice.
func (options *PreparedOptions) Extensions() []string {
	if options == nil {
		return nil
	}
	return options.options.Extensions
}

// HasExplicitAliases reports whether the snapshot was constructed with a
// non-nil Aliases list (including an explicit empty list that suppresses
// tsconfig path alias fallback).
func (options *PreparedOptions) HasExplicitAliases() bool {
	return options != nil && options.raw.Aliases != nil
}

// Digest returns the canonical hash identity of this prepared snapshot.
func (options *PreparedOptions) Digest() OptionsDigest {
	if options == nil {
		return OptionsDigest{}
	}
	return options.key
}

// SnapshotOptions returns a read-only Options value bound to this snapshot so
// callers that pass Options by value into Resolve skip option hashing and
// alias compilation. Callers must not mutate the elements of returned slices
// or maps in place; replacing any field value invalidates the binding.
func (options *PreparedOptions) SnapshotOptions() Options {
	if options == nil {
		return Options{}
	}
	snapshot := options.raw
	snapshot.prepared = options
	return snapshot
}

// Prepared returns the bound *PreparedOptions snapshot when options still
// matches the snapshot's field headers, or nil otherwise.
func (options Options) Prepared() *PreparedOptions {
	if options.prepared == nil || !options.matchesPrepared() {
		return nil
	}
	return options.prepared
}

func sameSliceHeader[T any](a, b []T) bool {
	if (a == nil) != (b == nil) || len(a) != len(b) {
		return false
	}
	return len(a) == 0 || unsafe.SliceData(a) == unsafe.SliceData(b)
}

func sameExtensionAliasesHeader(a, b map[string][]string) bool {
	if (a == nil) != (b == nil) || len(a) != len(b) {
		return false
	}
	if len(a) == 0 {
		return true
	}
	return reflect.ValueOf(a).Pointer() == reflect.ValueOf(b).Pointer()
}

func (options Options) matchesPrepared() bool {
	raw := &options.prepared.raw
	return options.FullySpecified == raw.FullySpecified &&
		options.IgnoreExports == raw.IgnoreExports &&
		options.LiteralPaths == raw.LiteralPaths &&
		options.PreserveSymlinks == raw.PreserveSymlinks &&
		options.NoDirectory == raw.NoDirectory &&
		options.NodeMain == raw.NodeMain &&
		options.NodeExports == raw.NodeExports &&
		options.AliasPackageTargets == raw.AliasPackageTargets &&
		options.NoSelfReference == raw.NoSelfReference &&
		sameSliceHeader(options.Extensions, raw.Extensions) &&
		sameSliceHeader(options.Modules, raw.Modules) &&
		sameSliceHeader(options.Paths, raw.Paths) &&
		sameSliceHeader(options.Conditions, raw.Conditions) &&
		sameSliceHeader(options.Aliases, raw.Aliases) &&
		sameSliceHeader(options.Fallbacks, raw.Fallbacks) &&
		sameSliceHeader(options.MainFields, raw.MainFields) &&
		sameSliceHeader(options.MainFiles, raw.MainFiles) &&
		sameSliceHeader(options.AliasFields, raw.AliasFields) &&
		sameExtensionAliasesHeader(options.ExtensionAliases, raw.ExtensionAliases)
}

// Resolve uses the same generation cache and resolution semantics as Resolve,
// without encoding options again. A nil snapshot returns an empty result.
func (options *PreparedOptions) Resolve(p *program.Program, name, containingFile string) Result {
	if options == nil || p.FS() == nil {
		return Result{}
	}
	return resolveWithOptions(p, name, containingFile, options.options, options.key, options)
}

// ResolveWithFS runs the same resolution semantics against a custom filesystem
// view without reading or populating the generation cache.
func (options *PreparedOptions) ResolveWithFS(p *program.Program, fsys vfs.FS, name, containingFile string) Result {
	if options == nil || p == nil || fsys == nil {
		return Result{}
	}
	resolverFile := containingFile
	if options.dirInvariant && len(options.options.MainFields) != 0 && len(options.options.Aliases) == 0 && len(options.options.Fallbacks) == 0 {
		dir := tspath.ResolvePath(p.CurrentDirectory(), tspath.GetDirectoryPath(containingFile))
		resolverFile = tspath.ResolvePath(dir, "__import__.js")
	}
	resolver := nodeResolver{
		program:   p,
		fs:        fsys,
		fileName:  resolverFile,
		options:   options.options,
		aliases:   options.aliases,
		fallbacks: options.fallbacks,
	}
	return resolver.resolve(name)
}
