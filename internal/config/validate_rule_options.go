package config

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"runtime"
	"slices"
	"sort"
	"sync"

	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	ruleschema "github.com/web-infra-dev/rslint/internal/rule/schema"
)

// RuleOptionsError describes one configured rule whose options failed
// validation against the rule's declared schema (or whose schema itself
// failed to compile — an authoring bug surfaced the same way).
type RuleOptionsError struct {
	// RuleName is the configured rule, e.g. "no-console".
	RuleName string
	// Err is the schema compile or validation failure.
	Err error
}

func (e RuleOptionsError) Error() string {
	return fmt.Sprintf("invalid options for rule %q: %v", e.RuleName, e.Err)
}

// ResolvedRuleOptionsError adds the owning config directory when validation is
// performed over a multi-config catalog. Single-config validation leaves the
// directory empty and retains the ordinary RuleOptionsError message.
type ResolvedRuleOptionsError struct {
	RuleOptionsError
	ConfigDirectory string
}

func (e ResolvedRuleOptionsError) Error() string {
	message := e.RuleOptionsError.Error()
	if e.ConfigDirectory == "" {
		return message
	}
	return fmt.Sprintf("%s (config at %s)", message, e.ConfigDirectory)
}

type validatedOptionsKey struct {
	schema     *rule.Schema
	optionsKey string
}

type validatedOptionsOutcome struct {
	normalizedOptions []any
	err               error
}

type validatedOptionsCache struct {
	compileErrors map[*rule.Schema]error
	emptyOptions  map[*rule.Schema]error
	options       map[validatedOptionsKey]validatedOptionsOutcome
}

func newValidatedOptionsCache() *validatedOptionsCache {
	return &validatedOptionsCache{
		compileErrors: make(map[*rule.Schema]error),
		emptyOptions:  make(map[*rule.Schema]error),
		options:       make(map[validatedOptionsKey]validatedOptionsOutcome),
	}
}

// ValidateResolvedRuleOptions validates either one invocation-wide config or
// every owner in a multi-config catalog. A nil configsByOwner selects
// single-config mode; a non-nil empty map remains multi-config mode. Owner
// validation order is deterministic, and the inputs are never mutated.
func ValidateResolvedRuleOptions(
	configsByOwner map[string]RslintConfig,
	config RslintConfig,
	catalog *ruleruntime.Catalog,
) (map[string]RslintConfig, RslintConfig, []ResolvedRuleOptionsError) {
	if configsByOwner == nil {
		normalized, optionErrors := validateRuleOptions(config, catalog, nil)
		resolvedErrors := make([]ResolvedRuleOptionsError, 0, len(optionErrors))
		for _, optionError := range optionErrors {
			resolvedErrors = append(resolvedErrors, ResolvedRuleOptionsError{RuleOptionsError: optionError})
		}
		return nil, normalized, resolvedErrors
	}

	ownerDirectories := make([]string, 0, len(configsByOwner))
	for directory := range configsByOwner {
		ownerDirectories = append(ownerDirectories, directory)
	}
	slices.Sort(ownerDirectories)
	normalizedByOwner := make(map[string]RslintConfig, len(configsByOwner))
	var cache *validatedOptionsCache
	if len(ownerDirectories) > 1 {
		cache = newValidatedOptionsCache()
	}
	var resolvedErrors []ResolvedRuleOptionsError
	for _, directory := range ownerDirectories {
		normalized, optionErrors := validateRuleOptions(configsByOwner[directory], catalog, cache)
		normalizedByOwner[directory] = normalized
		for _, optionError := range optionErrors {
			resolvedErrors = append(resolvedErrors, ResolvedRuleOptionsError{
				RuleOptionsError: optionError,
				ConfigDirectory:  directory,
			})
		}
	}
	return normalizedByOwner, config, resolvedErrors
}

// ValidateRuleOptions validates every enabled rule's options in config against
// the rule's declared schema and returns a normalized config plus every failure
// (not just the first) sorted by rule name for deterministic output. The input
// config is never mutated. The returned config owns each entry's Rules map and
// its JSON-shaped rule values; successful options contain schema defaults,
// while failed options remain an unmodified copy of their input value.
//
// It is meant to run as a separate step right after configuration is
// resolved and before linting starts, so a bad config fails fast instead of
// surfacing mid-lint. Validation is skipped for rules not present in the
// catalog (unknown names are not an error here — making them fatal is
// planned separately) and for disabled ("off") entries. ESLint-plugin rules
// mounted via the config's object-form `plugins` have catalog entries without a Go
// schema (rule.Rule.Schema == nil) and are skipped too; the Node worker's
// own ESLint validates their options.
//
// Each entry's options are validated independently, mirroring ESLint, which
// validates every config array element's options rather than only the final
// merged value. Unique schemas are compiled first with bounded parallelism;
// options are then normalized and validated by a second bounded worker pool.
// Separating the phases keeps repeated entries from occupying every worker
// while they wait on the same [rule.Schema] compile.
//
// Validation is also where schema-declared `default` values are filled in,
// exactly like ajv's `useDefaults` in ESLint. [ruleschema.Validate] mutates
// maps and slices in place, so every options-bearing work item receives a deep
// copy of its complete raw rule value first. This makes arbitrary aliases
// between entries safe without serializing independent schema validation.
func ValidateRuleOptions(config RslintConfig, catalog *ruleruntime.Catalog) (RslintConfig, []RuleOptionsError) {
	return validateRuleOptions(config, catalog, nil)
}

func validateRuleOptions(
	config RslintConfig,
	catalog *ruleruntime.Catalog,
	cache *validatedOptionsCache,
) (RslintConfig, []RuleOptionsError) {
	if catalog == nil {
		panic("rule catalog is required")
	}
	type workItem struct {
		entryIndex    int
		ruleName      string
		schema        *rule.Schema
		schemaIndex   int
		ruleValue     any
		hasOptions    bool
		optionTaskIdx int
		cached        bool
		cachedOutcome validatedOptionsOutcome
	}
	type optionTask struct {
		schema    *rule.Schema
		schemaIdx int
		cacheKey  validatedOptionsKey
		cacheable bool
		ruleValue any
		useCount  int
		outcome   validatedOptionsOutcome
	}

	normalized := slices.Clone(config)
	schemaIndexes := make(map[*rule.Schema]int)
	var schemas []*rule.Schema
	var schemaNeedsEmptyOptionsValidation []bool
	var items []workItem
	var optionTasks []optionTask
	pendingOptions := make(map[validatedOptionsKey]int)
	var keyBuf []byte

	ensureSchemaIndex := func(schema *rule.Schema) int {
		if idx, exists := schemaIndexes[schema]; exists {
			return idx
		}
		idx := len(schemas)
		schemaIndexes[schema] = idx
		schemas = append(schemas, schema)
		schemaNeedsEmptyOptionsValidation = append(schemaNeedsEmptyOptionsValidation, false)
		return idx
	}

	for entryIndex, entry := range config {
		if entry.Rules == nil {
			continue
		}
		normalizedRules := make(Rules, len(entry.Rules))
		normalized[entryIndex].Rules = normalizedRules
		for ruleName, ruleValue := range entry.Rules {
			ruleConfig, hasOptions, err := parseRuleConfigValue(ruleValue)
			// Malformed rule values (bad severity etc.) are rejected at config
			// ingress by ValidateConfig; they are not this step's concern.
			if err != nil || !ruleConfig.IsEnabled() {
				normalizedRules[ruleName] = cloneConfigValue(ruleValue)
				continue
			}
			ruleImpl, exists := catalog.Lookup(ruleName)
			if !exists || ruleImpl.Schema == nil {
				normalizedRules[ruleName] = cloneConfigValue(ruleValue)
				continue
			}
			// Schemas explicitly verified to compile cleanly and accept empty
			// options need neither compilation nor validation for severity-only
			// entries (top-level tuple defaults are never published onto them).
			if !hasOptions && ruleImpl.Schema.AllowsEmptyOptions() {
				normalizedRules[ruleName] = cloneConfigValue(ruleValue)
				continue
			}

			if !hasOptions {
				if cache != nil {
					if emptyErr, ok := cache.emptyOptions[ruleImpl.Schema]; ok {
						items = append(items, workItem{
							entryIndex:    entryIndex,
							ruleName:      ruleName,
							schema:        ruleImpl.Schema,
							schemaIndex:   -1,
							ruleValue:     ruleValue,
							hasOptions:    false,
							optionTaskIdx: -1,
							cached:        true,
							cachedOutcome: validatedOptionsOutcome{err: emptyErr},
						})
						continue
					}
				}
				schemaIndex := ensureSchemaIndex(ruleImpl.Schema)
				schemaNeedsEmptyOptionsValidation[schemaIndex] = true
				items = append(items, workItem{
					entryIndex:    entryIndex,
					ruleName:      ruleName,
					schema:        ruleImpl.Schema,
					schemaIndex:   schemaIndex,
					ruleValue:     ruleValue,
					hasOptions:    false,
					optionTaskIdx: -1,
				})
				continue
			}

			ruleArray, isArray := ruleValue.([]any)
			var optKey validatedOptionsKey
			cacheable := false
			if isArray && len(ruleArray) > 1 {
				var ok bool
				keyBuf, ok = appendCanonicalConfigKey(keyBuf[:0], ruleArray[1:])
				if ok {
					cacheable = true
					optKey = validatedOptionsKey{
						schema:     ruleImpl.Schema,
						optionsKey: string(keyBuf),
					}
				}
			}

			if cache != nil && cacheable {
				if outcome, ok := cache.options[optKey]; ok {
					items = append(items, workItem{
						entryIndex:    entryIndex,
						ruleName:      ruleName,
						schema:        ruleImpl.Schema,
						schemaIndex:   -1,
						ruleValue:     ruleValue,
						hasOptions:    true,
						optionTaskIdx: -1,
						cached:        true,
						cachedOutcome: outcome,
					})
					continue
				}
			}

			taskIdx := -1
			if cacheable {
				if existingIdx, ok := pendingOptions[optKey]; ok {
					taskIdx = existingIdx
					optionTasks[taskIdx].useCount++
				}
			}
			if taskIdx < 0 {
				schemaIndex := ensureSchemaIndex(ruleImpl.Schema)
				taskIdx = len(optionTasks)
				optionTasks = append(optionTasks, optionTask{
					schema:    ruleImpl.Schema,
					schemaIdx: schemaIndex,
					cacheKey:  optKey,
					cacheable: cacheable,
					ruleValue: ruleValue,
					useCount:  1,
				})
				if cacheable {
					pendingOptions[optKey] = taskIdx
				}
			}
			items = append(items, workItem{
				entryIndex:    entryIndex,
				ruleName:      ruleName,
				schema:        ruleImpl.Schema,
				schemaIndex:   optionTasks[taskIdx].schemaIdx,
				ruleValue:     ruleValue,
				hasOptions:    true,
				optionTaskIdx: taskIdx,
			})
		}
	}

	// entry.Rules is a map, so collection order is random per process; fix an
	// order up front so the returned errors are deterministic.
	sort.Slice(items, func(i, j int) bool {
		if items[i].ruleName != items[j].ruleName {
			return items[i].ruleName < items[j].ruleName
		}
		return items[i].entryIndex < items[j].entryIndex
	})

	compileErrors := make([]error, len(schemas))
	emptyOptionsErrors := make([]error, len(schemas))
	parallelRuleOptionsWork(len(schemas), func(index int) {
		schema := schemas[index]
		if cache != nil {
			if compileErr, ok := cache.compileErrors[schema]; ok {
				compileErrors[index] = compileErr
				if compileErr == nil && schemaNeedsEmptyOptionsValidation[index] {
					emptyOptionsErrors[index] = ruleschema.Validate(schema, nil)
				}
				return
			}
		}
		_, compileErrors[index] = ruleschema.Compile(schema)
		if compileErrors[index] == nil && schemaNeedsEmptyOptionsValidation[index] {
			emptyOptionsErrors[index] = ruleschema.Validate(schema, nil)
		}
	})

	var activeOptionTasks []int
	for taskIdx := range optionTasks {
		task := &optionTasks[taskIdx]
		if err := compileErrors[task.schemaIdx]; err != nil {
			task.outcome.err = err
			continue
		}
		activeOptionTasks = append(activeOptionTasks, taskIdx)
	}
	parallelRuleOptionsWork(len(activeOptionTasks), func(workIndex int) {
		task := &optionTasks[activeOptionTasks[workIndex]]
		// hasOptions is only true for array-form rule values with at least one
		// element after the severity, so the cloned options start at index 1.
		origArray, ok := task.ruleValue.([]any)
		if !ok || len(origArray) <= 1 {
			task.outcome.err = fmt.Errorf("internal error: rule value has unexpected type %T", task.ruleValue)
			return
		}
		clonedOptions, ok := cloneConfigValue(origArray[1:]).([]any)
		if !ok {
			task.outcome.err = fmt.Errorf("internal error: cloned rule options have unexpected type %T", origArray[1:])
			return
		}
		task.outcome.err = ruleschema.Validate(task.schema, clonedOptions)
		if task.outcome.err == nil {
			task.outcome.normalizedOptions = clonedOptions
		}
	})

	if cache != nil {
		for index, schema := range schemas {
			cache.compileErrors[schema] = compileErrors[index]
			if schemaNeedsEmptyOptionsValidation[index] {
				if compileErrors[index] != nil {
					cache.emptyOptions[schema] = compileErrors[index]
				} else {
					cache.emptyOptions[schema] = emptyOptionsErrors[index]
				}
			}
		}
		for taskIdx := range optionTasks {
			task := &optionTasks[taskIdx]
			if task.cacheable {
				cache.options[task.cacheKey] = task.outcome
			}
		}
	}

	var errs []RuleOptionsError
	seen := map[string]bool{}
	for _, item := range items {
		var outcome validatedOptionsOutcome
		canReuseOptions := false
		switch {
		case item.cached:
			outcome = item.cachedOutcome
		case !item.hasOptions:
			if compileErrors[item.schemaIndex] != nil {
				outcome.err = compileErrors[item.schemaIndex]
			} else {
				outcome.err = emptyOptionsErrors[item.schemaIndex]
			}
		default:
			task := &optionTasks[item.optionTaskIdx]
			outcome = task.outcome
			canReuseOptions = cache == nil && task.useCount == 1
		}

		if outcome.err != nil || !item.hasOptions {
			normalized[item.entryIndex].Rules[item.ruleName] = cloneConfigValue(item.ruleValue)
		} else if origArray, ok := item.ruleValue.([]any); ok && len(origArray) > 0 {
			ruleArray := make([]any, 1+len(outcome.normalizedOptions))
			ruleArray[0] = cloneConfigValue(origArray[0])
			if canReuseOptions {
				copy(ruleArray[1:], outcome.normalizedOptions)
			} else {
				for i, opt := range outcome.normalizedOptions {
					ruleArray[1+i] = cloneConfigValue(opt)
				}
			}
			normalized[item.entryIndex].Rules[item.ruleName] = ruleArray
		} else {
			normalized[item.entryIndex].Rules[item.ruleName] = cloneConfigValue(item.ruleValue)
		}

		if outcome.err == nil {
			continue
		}
		// The same rule configured identically in several entries (common in
		// multi-entry configs) would repeat one message verbatim; report it once.
		key := item.ruleName + "\x00" + outcome.err.Error()
		if seen[key] {
			continue
		}
		seen[key] = true
		errs = append(errs, RuleOptionsError{RuleName: item.ruleName, Err: outcome.err})
	}
	return normalized, errs
}

// appendCanonicalConfigKey appends an unambiguous, Go-type-preserving encoding
// of v to dst for exact option deduplication across entries and owners. Any
// non-standard Go value returns ok=false so callers fall back to direct
// validation without caching.
func appendCanonicalConfigKey(dst []byte, v any) ([]byte, bool) {
	switch val := v.(type) {
	case nil:
		return append(dst, 'n'), true
	case bool:
		if val {
			return append(dst, 'T'), true
		}
		return append(dst, 'F'), true
	case string:
		dst = append(dst, 's')
		dst = binary.AppendUvarint(dst, uint64(len(val)))
		return append(dst, val...), true
	case float64:
		dst = append(dst, 'f')
		return binary.LittleEndian.AppendUint64(dst, math.Float64bits(val)), true
	case int:
		dst = append(dst, 'i')
		return binary.LittleEndian.AppendUint64(dst, uint64(val)), true
	case int64:
		dst = append(dst, 'I')
		return binary.LittleEndian.AppendUint64(dst, uint64(val)), true
	case json.Number:
		dst = append(dst, 'j')
		dst = binary.AppendUvarint(dst, uint64(len(val)))
		return append(dst, val...), true
	case []any:
		dst = append(dst, '[')
		dst = binary.AppendUvarint(dst, uint64(len(val)))
		var ok bool
		for _, elem := range val {
			dst, ok = appendCanonicalConfigKey(dst, elem)
			if !ok {
				return nil, false
			}
		}
		return dst, true
	case []string:
		dst = append(dst, 'S')
		dst = binary.AppendUvarint(dst, uint64(len(val)))
		for _, elem := range val {
			dst = binary.AppendUvarint(dst, uint64(len(elem)))
			dst = append(dst, elem...)
		}
		return dst, true
	case map[string]any:
		dst = append(dst, '{')
		dst = binary.AppendUvarint(dst, uint64(len(val)))
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		var ok bool
		for _, k := range keys {
			dst = binary.AppendUvarint(dst, uint64(len(k)))
			dst = append(dst, k...)
			dst, ok = appendCanonicalConfigKey(dst, val[k])
			if !ok {
				return nil, false
			}
		}
		return dst, true
	default:
		return nil, false
	}
}

func parallelRuleOptionsWork(taskCount int, work func(int)) {
	if taskCount == 0 {
		return
	}
	workerCount := min(runtime.GOMAXPROCS(0), taskCount)
	if workerCount == 1 {
		for index := range taskCount {
			work(index)
		}
		return
	}

	jobs := make(chan int, workerCount)
	var workers sync.WaitGroup
	workers.Add(workerCount)
	for range workerCount {
		go func() {
			defer workers.Done()
			for index := range jobs {
				work(index)
			}
		}()
	}
	for index := range taskCount {
		jobs <- index
	}
	close(jobs)
	workers.Wait()
}
