package config

// configMatchKey is the exact resolver-local identity of the ordered config
// entries that apply to one file. The first 64 entries avoid allocation; the
// complete tail bitset keeps configs with more entries collision-free.
type configMatchKey struct {
	first uint64
	tail  string
}

func (key *configMatchKey) add(index int, tail []byte) {
	if index < 64 {
		key.first |= uint64(1) << index
		return
	}
	tailIndex := index - 64
	tail[tailIndex/8] |= byte(1 << (tailIndex % 8))
}

func (key configMatchKey) contains(index int) bool {
	if index < 64 {
		return key.first&(uint64(1)<<index) != 0
	}
	tailIndex := index - 64
	return key.tail[tailIndex/8]&byte(1<<(tailIndex%8)) != 0
}

// mergeConfigEntries merges the matched entries and retains the authored base
// of the effective project value. It does not expand or read project paths.
// key must come from configTargetResolver for this config.
func (config RslintConfig) mergeConfigEntries(key configMatchKey, configDirectory string) *MergedConfig {
	merged := &MergedConfig{
		Rules:   make(map[string]*RuleConfig),
		Plugins: make(map[string]struct{}),
	}

	for index, entry := range config {
		if !key.contains(index) {
			continue
		}

		// Later entries override earlier rules. A severity-only override keeps
		// the previous options, matching ESLint flat-config behavior.
		for ruleName, ruleValue := range entry.Rules {
			next, hasOptions, err := parseRuleConfigValue(ruleValue)
			if err != nil {
				// Config ingress validates rule values before merge. Keep this guard
				// for callers that construct RslintConfig directly.
				continue
			}
			if previous := merged.Rules[ruleName]; !hasOptions && previous != nil {
				next.Options = append([]interface{}(nil), previous.Options...)
			}
			merged.Rules[ruleName] = next
		}

		for _, plugin := range entry.Plugins {
			merged.Plugins[NormalizePluginName(plugin)] = struct{}{}
		}

		if entry.Settings != nil {
			merged.Settings = Settings(deepMergeConfigObjects(
				map[string]any(merged.Settings),
				map[string]any(entry.Settings),
			))
		}

		merged.LanguageOptions = mergeLanguageOptions(merged.LanguageOptions, entry.LanguageOptions)
		if entry.LanguageOptions != nil && entry.LanguageOptions.ParserOptions != nil {
			options := entry.LanguageOptions.ParserOptions
			if options.Project != nil {
				merged.project = &ProjectDeclaration{
					Patterns: options.Project, BaseDirectory: configEntryBaseDirectory(entry, configDirectory),
				}
			} else if options.ProjectDisabled || options.projectAutomatic {
				merged.project = nil
			}
		}
	}

	return merged
}
