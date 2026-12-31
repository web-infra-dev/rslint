package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"runtime/pprof"
	"runtime/trace"
	"slices"
	"syscall"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/collections"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	configLint "github.com/web-infra-dev/rslint/internal/config/lint"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/linter"
	lintLoader "github.com/web-infra-dev/rslint/internal/linter/loader"
	"github.com/web-infra-dev/rslint/internal/output"
	"github.com/web-infra-dev/rslint/internal/program/loader"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rules"
	"github.com/web-infra-dev/rslint/internal/suppressions"
	"github.com/web-infra-dev/rslint/internal/term"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func isBroadProjectLoadScope(
	allowFiles []string,
	allowDirs []string,
	currentDirectory string,
	cs tspath.CaseSensitivity,
) bool {
	if len(allowDirs) == 0 {
		return len(allowFiles) == 0
	}
	for _, directory := range allowDirs {
		if tspath.ContainsPath(directory, currentDirectory, cs) {
			return true
		}
	}
	return false
}

// resolveStartTime returns the start time for timing output.
// If startTimeMs (epoch millis from the Node.js entry point) is positive,
// it is used so the reported duration covers end-to-end execution.
// Otherwise falls back to time.Now().
func resolveStartTime(startTimeMs int64) time.Time {
	if startTimeMs > 0 {
		return time.UnixMilli(startTimeMs)
	}
	return time.Now()
}

// handleLintCommand handles one CLI invocation: it prepares command-owned
// config/targets/Programs, delegates lint execution to linter.RunPipeline, and
// projects the result to the selected output format.
func handleLintCommand(args lintArgs, ctx context.Context, dispatch linter.EslintPluginDispatcher) (exitCode int) {
	completeActivation := args.CompleteConfigActivation
	// Even a preflight/Program error must observe preparation failure and join
	// the pending transaction. Cancellation is still owned by the IPC adapter.
	defer func() {
		if completeActivation != nil {
			if err := completeActivation(); err != nil {
				if ctx.Err() == nil {
					fmt.Fprintf(os.Stderr, "error: %v\n", err)
				}
				exitCode = 1
			}
		}
	}()
	// Unpack into locals so the command body below stays focused — only the
	// flag-parse front matter lives in parseLintFlags.
	init := args.Init
	configCatalog := args.ConfigCatalog
	fix := args.Fix
	typeCheck := args.TypeCheck
	typeCheckOnly := args.TypeCheckOnly
	traceOut := args.TraceOut
	cpuprofOut := args.CpuprofOut
	singleThreaded := args.SingleThreaded
	quiet := args.Quiet
	maxWarnings := args.MaxWarnings
	startTimeMs := args.StartTimeMs
	ruleFlags := args.RuleFlags
	allowFiles := args.AllowFiles
	allowDirs := args.AllowDirs
	// --timing enables per-rule timing. One collector is shared across the
	// initial lint and every --fix re-lint pass, so the table reflects total
	// rule cost for the whole run.
	var timingCollector *linter.TimingCollector
	timingLimit := args.TimingLimit
	if args.Timing && !typeCheckOnly {
		timingCollector = linter.NewTimingCollector()
	}
	format := output.FormatDefault
	if !init {
		var formatErr error
		format, formatErr = output.ParseFormat(args.Format)
		if formatErr != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", formatErr)
			return 2
		}
	}
	mode := output.ModeLint
	if typeCheckOnly {
		mode = output.ModeTypeCheckOnly
	} else if typeCheck {
		mode = output.ModeLintAndTypeCheck
	}

	// Resolve color against the real output destination. In native CLI runs
	// the Go process writes to an IPC pipe, so the Node host supplies the TTY
	// fact for the stdout that ultimately receives forwarded output frames.
	forceColorEnv, forceColorEnvSet := os.LookupEnv("FORCE_COLOR")
	_, noColorEnvSet := os.LookupEnv("NO_COLOR")
	colorEnabled := term.ResolveColorEnabled(term.ColorInputs{
		NoColorFlag:      args.NoColor,
		ForceColorFlag:   args.ForceColor,
		ForceColorEnv:    forceColorEnv,
		ForceColorEnvSet: forceColorEnvSet,
		NoColorEnvSet:    noColorEnvSet,
		GithubActionsEnv: os.Getenv("GITHUB_ACTIONS"),
		Term:             os.Getenv("TERM"),
		StdoutIsTTY:      args.StdoutIsTTY,
	})

	enableVirtualTerminalProcessing()
	timeBefore := resolveStartTime(startTimeMs)

	rawCwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error getting current directory: %v\n", err)
		return 1
	}
	pluginCwd := args.WorkingDirectory
	if pluginCwd == "" {
		if runtime.GOOS != "windows" {
			if wd, wdErr := syscall.Getwd(); wdErr == nil && wd != "" {
				pluginCwd = wd
			}
		}
		if pluginCwd == "" {
			pluginCwd = rawCwd
		}
	}
	currentDirectory := tspath.NormalizePath(rawCwd)
	workingDirectory := currentDirectory

	if init {
		if err := rslintconfig.InitDefaultConfig(currentDirectory); err != nil {
			fmt.Fprintf(os.Stderr, "error initializing config: %v\n", err)
			return 1
		}
		return 0
	}

	// Explicit profiles cover this Go invocation's preparation as well as linting.
	// Start before joining plugin activation and finalize on failure too; the
	// requested output replaces any previous recording at the same path.
	if traceOut != "" {
		f, err := os.Create(traceOut)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error creating trace file: %v\n", err)
			return 1
		}
		defer f.Close()
		trace.Start(f)
		defer trace.Stop()
	}
	if cpuprofOut != "" {
		f, err := os.Create(cpuprofOut)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error creating cpuprof file: %v\n", err)
			return 1
		}
		defer f.Close()
		err = pprof.StartCPUProfile(f)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error starting cpu profiling: %v\n", err)
			return 1
		}
		defer pprof.StopCPUProfile()
	}
	if configCatalog == nil {
		fmt.Fprintln(os.Stderr, "error: config discovery did not produce a catalog")
		return 1
	}
	if !configCatalog.Explicit && len(configCatalog.Configs) == 0 {
		fmt.Fprintln(os.Stderr, "error: no rslint config found; run `rslint --init` to create one")
		return 1
	}

	fs := args.FS
	if fs == nil {
		fs = hostfs.NewCachedDiskFS()
	}
	eslintPlugins := configCatalog.EslintPlugins
	ruleCatalog, shadowedPluginRules := rules.All().ForESLintPlugins(eslintPlugins)
	reportShadowedPluginRules(shadowedPluginRules)
	var rslintConfig rslintconfig.RslintConfig

	// configMap holds per-directory configs for automatically discovered
	// configs. An explicit config uses rslintConfig instead.
	var configMap map[string]rslintconfig.RslintConfig

	var configTargetScopes map[string]target.OwnerScope

	configDirectories := configCatalog.ConfigDirectories()
	if configCatalog.Explicit {
		if len(configDirectories) != 1 {
			fmt.Fprintf(os.Stderr, "error: explicit config catalog contains %d configs, want exactly one\n", len(configDirectories))
			return 1
		}
		currentDirectory = configDirectories[0]
		rslintConfig = slices.Clone(configCatalog.Configs[currentDirectory])
	} else {
		configMap = make(map[string]rslintconfig.RslintConfig, len(configCatalog.Configs))
		configTargetScopes = make(map[string]target.OwnerScope, len(configCatalog.Scopes))
		for _, configDir := range configDirectories {
			configMap[configDir] = slices.Clone(configCatalog.Configs[configDir])
			if scope, ok := configCatalog.Scopes[configDir]; ok {
				scope.ExplicitFiles = slices.Clone(scope.ExplicitFiles)
				configTargetScopes[configDir] = scope
			}
		}
	}

	targetConfigMap := cloneConfigMap(configMap)
	targetRslintConfig := slices.Clone(rslintConfig)

	// Apply --rule CLI overrides by appending a synthetic ConfigEntry. Target
	// discovery below intentionally uses the pre-override config snapshots
	// above, so --rule overlays already-selected lint targets without widening
	// discovery by itself.
	if len(ruleFlags) > 0 {
		cliEntry, err := rslintconfig.BuildCLIRuleEntry(ruleFlags)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
		if cliEntry != nil {
			if configMap != nil {
				for dir, cfg := range configMap {
					configMap[dir] = append(cfg, *cliEntry)
				}
			} else {
				rslintConfig = append(rslintConfig, *cliEntry)
			}
		}
	}

	// Validate every configured rule's options against its declared schema —
	// a separate step after configuration is fully resolved (including --rule
	// overrides) and before any linting starts, so a bad config fails fast
	// with every failure reported at once instead of surfacing mid-lint.
	var optionErrors []rslintconfig.ResolvedRuleOptionsError
	configMap, rslintConfig, optionErrors = rslintconfig.ValidateResolvedRuleOptions(configMap, rslintConfig, ruleCatalog)
	if len(optionErrors) > 0 {
		for _, optionError := range optionErrors {
			fmt.Fprintf(os.Stderr, "error: %s\n", optionError.Error())
		}
		return 1
	}

	var baseline *suppressions.File
	if !typeCheckOnly {
		var err error
		baseline, err = suppressions.Open(workingDirectory, args.Suppressions)
		if err == nil && baseline != nil {
			err = baseline.ValidateWritable()
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 2
		}
	}

	outputOptions := output.Options{
		Format:       format,
		Quiet:        quiet,
		ColorEnabled: colorEnabled,
	}
	startWriter := args.StartWriter
	if startWriter == nil {
		startWriter = os.Stdout
	}
	if err := output.RenderStart(startWriter, mode, outputOptions); err != nil {
		if ctx.Err() == nil {
			fmt.Fprintf(os.Stderr, "error writing lint report: %v\n", err)
		}
		return 1
	}
	abortRun := func(reason, legacyMessage string) int {
		// The IPC owner reports the signal or disconnect that canceled the run.
		if ctx.Err() != nil {
			return 1
		}
		if format == output.FormatDefault {
			if err := output.RenderAbort(os.Stderr, mode, timeBefore, reason, outputOptions); err != nil {
				fmt.Fprintf(os.Stderr, "error writing lint report: %v\n", err)
			}
		} else {
			fmt.Fprintln(os.Stderr, legacyMessage)
		}
		return 1
	}

	// Project declarations and target discovery use the pre-override config.
	// The shared file resolver below includes --rule for lint execution.
	projectConfigs := targetConfigMap
	if projectConfigs == nil {
		projectConfigs = map[string]rslintconfig.RslintConfig{currentDirectory: targetRslintConfig}
	}
	hasProjectOptions := false
	for _, entries := range projectConfigs {
		if rslintconfig.HasProjectOptions(entries) {
			hasProjectOptions = true
			break
		}
	}
	// Use CWD for display paths (not any config directory).
	// In multi-config mode, currentDirectory was never reassigned from os.Getwd(),
	// so it already holds the normalized CWD.
	cwd := workingDirectory

	var cwdDir tspath.RootedDirectoryPath
	if rootedCwd, ok := tspath.TryRootedPathFromAbsolute(cwd); ok {
		cwdDir = tspath.RootedDirectoryPathFromPath(rootedCwd)
	}
	projectScope := loader.Targeted
	if typeCheck || typeCheckOnly {
		projectScope = loader.AllDeclared
	} else if isBroadProjectLoadScope(allowFiles, allowDirs, cwd, fs.CaseSensitivity()) {
		projectScope = loader.ActiveOwners
	}
	// No args → implicit CWD scoping (same as `rslint .`), matching ESLint.
	// This keeps an explicit --config outside the current directory from
	// widening the scanned root to the config file's directory.
	if len(allowFiles) == 0 && len(allowDirs) == 0 {
		allowDirs = []string{cwd}
	}

	projectRequest := loader.ProjectBuildRequest{
		Configs:                      projectConfigs,
		Scope:                        projectScope,
		SingleThreaded:               singleThreaded,
		SkipLintBinding:              typeCheckOnly,
		IncludeProgramRootIdentities: format == output.FormatDefault && mode != output.ModeLint,
		OneShot:                      !fix,
		RightSizeCheckerPools:        true,
		ReclaimCheckers:              true,
	}
	pathSpaces := configCatalog.PathSpaces
	if pathSpaces != nil {
		pathSpaces = pathSpaces.WithConfigBases(projectConfigs, fs)
	}

	// Plain explicit-project type-check-only remains program-wide and skips
	// target discovery. Per-file service/root options require selected targets
	// before their effective values can contribute project candidates.
	var targetPlan target.Plan
	var configResolver *configLint.Resolver
	var projectPolicies map[target.File]rslintconfig.ProjectPolicy
	hasEslintPlugins := !typeCheckOnly && len(eslintPlugins) > 0
	if !typeCheckOnly || hasProjectOptions {
		targetDirectories := configCatalog.TargetDirectories
		if len(args.GlobRoots) > 0 {
			// Glob roots govern config discovery; only literal directory inputs
			// authorize recursive lint-target walking.
			targetDirectories = rslintconfig.ResolveDirectoryIdentities(args.AllowDirs, fs)
		}
		targetPlan, err = target.Resolve(target.Request{
			ConfigMap:       targetConfigMap,
			Config:          targetRslintConfig,
			ConfigDirectory: currentDirectory,
			ScanRoot:        workingDirectory,
			OwnerScopes:     configTargetScopes,
			FS:              fs,
			Files:           configCatalog.TargetFiles,
			ScanDirectories: args.ScanDirectories,
			Directories:     targetDirectories,
			GitPolicy:       configCatalog.GitPolicy,
			PathSpaces:      pathSpaces,
			SingleThreaded:  singleThreaded,
		})
		if err != nil {
			return abortRun(err.Error(), fmt.Sprintf("error: %v", err))
		}
		configResolver = configLint.NewResolver(configLint.ResolverOptions{
			ConfigsByOwner:       configMap,
			Config:               rslintConfig,
			ConfigDirectory:      currentDirectory,
			DefaultRootDirectory: workingDirectory,
			Catalog:              ruleCatalog,
			PathSpaces:           targetPlan.PathSpaces(),
			GitPolicy:            targetPlan.GitPolicy(),
			FS:                   fs,
		})
		const minPluginPrewarmFiles = 64
		var pluginTargetCount int
		projectPolicies, pluginTargetCount, err = configResolver.ResolveProjectPolicies(targetPlan.Files, singleThreaded)
		if err != nil {
			return abortRun(err.Error(), fmt.Sprintf("error: %v", err))
		}
		if hasEslintPlugins && !singleThreaded && pluginTargetCount >= minPluginPrewarmFiles && args.PrewarmPlugins != nil {
			args.PrewarmPlugins(pluginTargetCount)
		}
		pathSpaces = targetPlan.PathSpaces()
	}
	projectRequest.Targets = targetPlan
	projectRequest.Policies = projectPolicies
	if !typeCheck && !typeCheckOnly && configResolver != nil {
		projectRequest.LazyModuleResolutionForTarget = newLazyModuleResolutionPredicate(configResolver)
		projectRequest.SkipSourceBinding = newSkipSourceBindingPredicate(configResolver)
	}
	// Freeze IO before constructing source/metadata caches. Program names stay
	// lexical, while every generation reads the same planned physical inputs.
	sourceFS, err := loader.WithFrozenIO(fs, pathSpaces, targetPlan.Files)
	if err != nil {
		return abortRun(err.Error(), fmt.Sprintf("error: %v", err))
	}
	programSession := loader.NewSession(sourceFS)
	if fix {
		programSession.EnableASTReuse()
	}
	activate := func() error {
		if completeActivation == nil {
			return nil
		}
		complete := completeActivation
		completeActivation = nil
		return complete()
	}

	// Rebuild ts-go Programs against a caller-supplied immutable VFS generation
	// and bind the original stable target plan again. A target can move between
	// rslint Programs when in-memory fixes change the import graph.
	createPrograms := func(session *loader.Session, request loader.ProjectBuildRequest, retainBuildCache bool) (loader.LoadResult, error) {
		if !retainBuildCache {
			defer func() {
				session.ReleaseBuildCache()
				session.InvalidateSourceSnapshots()
			}()
		}
		rebuilt, err := session.BuildProjects(request)
		if err != nil {
			return loader.LoadResult{}, err
		}
		if request.SkipLintBinding {
			return loader.LoadResult{Programs: rebuilt.Programs(), ProgramRootIdentities: rebuilt.ProgramRootIdentities()}, nil
		}
		binding, err := session.LoadCLI(rebuilt, request.Targets, currentDirectory, singleThreaded)
		if err != nil {
			return loader.LoadResult{}, err
		}
		return binding, nil
	}

	// The command owns config/target/Program construction and physical writes.
	// It supplies the current immutable source generation to the linter-owned
	// pipeline, which alone schedules native/plugin work and fix rounds.
	generationForBinding := func(
		binding loader.LoadResult,
		generationFS vfs.FS,
	) linter.Generation {
		lintTargetBySourcePath := binding.LintTargetBySourcePath
		var fileConfigResolver *configLint.Resolver
		var rulesForFile linter.RuleHandler
		if !typeCheckOnly {
			fileConfigResolver = configResolver.WithFrozenSourceMappings(binding.LintTargetBySourcePath, generationFS)
			rulesForFile = func(sourceFile *ast.SourceFile) []rule.ConfiguredRule {
				return fileConfigResolver.EnabledRulesForSourcePath(sourceFile.FileName().AsString())
			}
		}
		targetPath := func(sourcePath string) string {
			if lintTarget, ok := target.LookupSourceTarget(lintTargetBySourcePath, sourcePath, generationFS); ok {
				return lintTarget.Path
			}
			return sourcePath
		}
		var plugin *linter.PluginGeneration
		if hasEslintPlugins {
			plugin = &linter.PluginGeneration{
				Cwd: pluginCwd,
				ConfigForFile: eslintPluginConfigResolver{
					lintResolver: fileConfigResolver,
				}.resolve,
			}
		}
		return linter.Generation{
			Native: linter.NativeGeneration{
				Programs:         binding.Programs,
				TargetsByProgram: binding.TargetsByProgram,
				RulesForFile:     rulesForFile,
				Cwd:              cwd,
				TypeCheck:        typeCheck,
				SingleThreaded:   singleThreaded,
				Timing:           timingCollector,
			},
			Target: linter.TargetProjection{
				Path: targetPath,
				ReadText: func(path string, source ast.SourceFileLike) (string, error) {
					return utils.RestoreSourceBOM(generationFS, path, source.Text())
				},
			},
			Plugin:                plugin,
			ProgramRootIdentities: binding.ProgramRootIdentities,
		}
	}

	var preferredCallerPaths map[string]string
	if typeCheck && !typeCheckOnly && !fix {
		preferredCallerPaths = targetPlan.PreferredCallerPaths()
	}
	provider := &cliGenerationProvider{
		typeCheckPaths: preferredCallerPaths,
		initial: func(ctx context.Context) (loader.LoadResult, vfs.FS, error) {
			generationFS := programSession.FS()
			binding, err := createPrograms(programSession, projectRequest, fix)
			if err != nil {
				return loader.LoadResult{}, nil, err
			}
			if err := activate(); err != nil {
				return loader.LoadResult{}, nil, err
			}
			return binding, generationFS, nil
		},
		rebuild: func(ctx context.Context, snapshot linter.SourceSnapshot) (loader.LoadResult, vfs.FS, error) {
			if err := ctx.Err(); err != nil {
				return loader.LoadResult{}, nil, err
			}
			files := snapshot.Files()
			overrides := make(map[string]string, len(files)*2)
			for _, file := range files {
				path := tspath.NormalizePath(file.Path)
				overrides[path] = file.Text
				if rooted, ok := tspath.TryRootedPathFromAbsolute(path); ok {
					if realPath := sourceFS.Realpath(rooted); realPath != "" {
						overrides[tspath.NormalizePath(realPath.AsString())] = file.Text
					}
				}
			}
			overlayFS := hostfs.NewTypedOverlayVFS(sourceFS, overrides)
			roundSession := programSession.WithOverlay(overlayFS)
			roundRequest := projectRequest
			roundRequest.IncludeProgramRootIdentities = false
			generationFS := roundSession.FS()
			binding, err := createPrograms(roundSession, roundRequest, true)
			if err != nil {
				return loader.LoadResult{}, nil, err
			}
			if err := ctx.Err(); err != nil {
				return loader.LoadResult{}, nil, err
			}
			return binding, generationFS, nil
		},
		generation: generationForBinding,
	}
	provider.singleThreaded = singleThreaded
	// Fix validation needs one coherent source-identity boundary. Ordinary
	// lint admits disjoint bindings independently, regardless of rule backend.
	if !fix {
		provider.loads = func(ctx context.Context) ([]loader.ProgramLoad, vfs.FS, error) {
			planRequest := projectRequest
			planRequest.OneShot = true
			loads, err := programSession.PlanLoads(planRequest, currentDirectory, false)
			if err != nil || len(loads) == 0 {
				return nil, nil, err
			}
			if err := activate(); err != nil {
				return nil, nil, err
			}
			lintLoader.ReleaseSnapshotsWhenComplete(loads, programSession)
			return loads, programSession.FS(), nil
		}
	}

	demand := linter.ArtifactDemand{IncompleteRuleResults: baseline != nil}
	if fix {
		demand.Native = rule.EditDemandAutofix
		demand.Plugin = rule.EditDemandAutofix
	}
	observationPolicy := linter.ObservationPolicy{
		Demand:        demand,
		Plugin:        linter.PluginConcurrentJoined,
		PluginFailure: linter.PluginKeepPartialWithSynthetic,
	}
	var pipelineRequest linter.PipelineRequest
	if fix {
		pipelineRequest = linter.NewAutofixRequestWithCommitter(
			provider,
			newCLIFinalChangeCommitter(targetPlan.Files),
			observationPolicy,
			linter.AutofixPolicy{
				StableRuleSets:       true,
				VerifyAfterLastRound: true,
				VerificationDemand: linter.ArtifactDemand{
					IncompleteRuleResults: baseline != nil,
					Native:                rule.EditDemandNone,
					Plugin:                rule.EditDemandNone,
				},
			},
			dispatch,
		)
	} else {
		observationPolicy.ProgramExecution = linter.ProgramComplete
		pipelineRequest = linter.NewLintRequest(provider, observationPolicy, dispatch)
	}
	var (
		suppression suppressionOutcome
		report      output.Report
	)
	{
		var (
			allDiags []rule.RuleDiagnostic
			summary  *output.Summary
		)
		{
			pipelineResult, err := linter.RunPipeline(ctx, pipelineRequest)
			if fix {
				programSession.ReleaseBuildCache()
				programSession.InvalidateSourceSnapshots()
			}
			var loadError *linter.GenerationLoadError
			if _, fixing := pipelineResult.AppliedFixes(); !fixing && errors.As(err, &loadError) {
				return abortRun(loadError.Error(), fmt.Sprintf("error: %v", loadError))
			}

			for _, pluginRecord := range pipelineResult.PluginOutcomes() {
				reportEslintPluginDispatchOutcome(linter.EslintPluginDispatchOutcome{
					Notices:       pluginRecord.Notices,
					DispatchError: pluginRecord.DispatchError,
				})
			}
			if err != nil {
				operation := "running linter"
				reason := err.Error()
				if _, autofixStarted := pipelineResult.AppliedFixes(); autofixStarted {
					operation = "applying fixes"
					reason = operation + ": " + reason
				}
				return abortRun(reason, fmt.Sprintf("error %s: %v", operation, err))
			}
			var complete bool
			if !fix {
				allDiags, complete = pipelineResult.Observation.TakeCompleteDiagnostics()
			} else {
				allDiags, complete = pipelineResult.Observation.CompleteDiagnostics()
			}
			if !complete {
				const reason = "CLI lint returned an incomplete observation"
				return abortRun(reason, "error running linter: "+reason)
			}
			lintResult := pipelineResult.Observation.Native.Lint
			initialObservation := pipelineResult.Observation
			fixedCount := 0
			if applied, ok := pipelineResult.AppliedFixes(); ok {
				initialObservation = applied.Initial
				for _, round := range applied.Rounds {
					fixedCount += round.AppliedDiagnostics
				}
			}
			lintedfileCount := initialObservation.Native.Lint.LintedFileCount
			lintResult.ExecutedRules = pipelineResult.ExecutedRules()

			// File skip notices describe lint selection and don't count toward --max-warnings.
			if !typeCheckOnly && !quiet {
				warnings := collectAllowFileWarnings(targetPlan.ExplicitFileOutcomes)
				for _, w := range warnings {
					fmt.Fprintln(os.Stderr, formatAllowFileWarning(w, cwdDir, tspath.CaseSensitive))
				}
			}
			scopeRestricted := len(allowFiles) > 0 || len(allowDirs) > 0
			if baseline != nil {
				suppression = applyLintSuppressions(ctx, baseline, pipelineResult.Observation, allDiags, args)
				allDiags = suppression.diagnostics
				suppression.diagnostics = nil
			}
			if !suppression.failed() && format != output.FormatDefault && shouldShortCircuitMachineOutput(typeCheckOnly, typeCheck, scopeRestricted, lintedfileCount) {
				return 0
			}

			// Phase 3: Project completed run-level facts before dropping
			// pipeline observations so their diagnostic slices and source snapshots
			// do not remain live alongside report assembly. Machine formats
			// deliberately omit Summary and its upstream identity work.
			if format == output.FormatDefault {
				threadsCount := 1
				if !singleThreaded {
					threadsCount = runtime.GOMAXPROCS(0)
				}
				summary = &output.Summary{
					Files:       lintReportFileCount(mode, targetPlan.Files, initialObservation.ProgramRootIdentities),
					Rules:       len(lintResult.ExecutedRules),
					Threads:     threadsCount,
					FixedIssues: fixedCount,
					StartedAt:   timeBefore,
				}
			}
		}

		if hasTypeScriptDiagnostics(allDiags) {
			if preferredCallerPaths == nil {
				preferredCallerPaths = targetPlan.PreferredCallerPaths()
			}
			allDiags = deduplicateTypeScriptDiagnostics(allDiags, fs, preferredCallerPaths)
		}

		if err := ctx.Err(); err != nil {
			return abortRun(err.Error(), fmt.Sprintf("error: %v", err))
		}

		hiddenWarnings := 0
		if quiet {
			var err error
			allDiags, hiddenWarnings, err = filterQuietDiagnostics(allDiags)
			if err != nil {
				return abortRun(
					"assembling lint report: "+err.Error(),
					fmt.Sprintf("error assembling lint report: %v", err),
				)
			}
		}

		// Paths have already been remapped into the caller-visible target space.
		// Sort the completed set before rendering; same-start diagnostics retain
		// emission order.
		linter.StableSortDiagnosticsByFileAndStart(allDiags)

		if err := ctx.Err(); err != nil {
			return abortRun(err.Error(), fmt.Sprintf("error: %v", err))
		}
		var err error
		report, err = assembleLintReport(lintReportInput{
			Mode:               mode,
			Diagnostics:        allDiags,
			Summary:            summary,
			MaxWarnings:        maxWarnings,
			HiddenWarnings:     hiddenWarnings,
			Failed:             suppression.failed(),
			IncludeSource:      format == output.FormatDefault,
			Quiet:              quiet,
			ConsumeDiagnostics: true,
		})
		if err != nil {
			return abortRun(
				"assembling lint report: "+err.Error(),
				fmt.Sprintf("error assembling lint report: %v", err),
			)
		}
	}
	outcome := report.Outcome()
	outputOptions.CurrentDirectory = cwdDir
	outputOptions.CaseSensitivity = tspath.CaseSensitive
	if err := renderLintReport(ctx, os.Stdout, report, outputOptions); err != nil {
		return abortRun(
			"writing lint report: "+err.Error(),
			fmt.Sprintf("error writing lint report: %v", err),
		)
	}

	// The default status already explains the warning-budget failure. Preserve
	// the legacy stderr line for machine formats without contaminating stdout.
	if format != output.FormatDefault && outcome.Kind == output.OutcomeWarningLimitExceeded {
		fmt.Fprintf(os.Stderr, "Rslint found too many warnings (maximum: %d).\n", maxWarnings)
	}
	if message := suppression.message(); message != "" {
		fmt.Fprintln(os.Stderr, message)
	}

	// The timing table goes to stderr so machine-readable stdout formats
	// (jsonline/github/gitlab) stay parseable with --timing enabled. It is
	// deliberately emitted after every result message so it remains last.
	if timingCollector != nil {
		table := output.FormatRuleTimingTable(
			projectLintRuleTimings(timingCollector.Timings()),
			timingLimit,
		)
		if args.DeferTimingTable != nil {
			args.DeferTimingTable(table)
		} else {
			fmt.Fprint(os.Stderr, table)
		}
	}

	if suppression.failed() {
		return 2
	}
	if outcome.Failed() {
		return 1
	}
	return 0
}

// newLazyModuleResolutionPredicate returns a concurrency-safe target predicate
// reporting whether a target has zero enabled native Go rules declaring
// RequiresModuleResolution, allowing source-only root batches composed solely
// of such targets to defer direct module resolution while keeping batches that
// may query Program module resolution eager to preserve Program's point-in-time
// snapshot guarantee on disk-backed CLI runs. Syntax-only JS plugin sessions
// (typeservice.NewSyntaxOnly) never retain Program or query its module
// resolution, so ESLint-plugin rules never break this invariant.
func newLazyModuleResolutionPredicate(configResolver *configLint.Resolver) func(target.File) bool {
	if configResolver == nil {
		return nil
	}
	var requiresResolutionByMerged collections.SyncMap[*rslintconfig.MergedConfig, bool]
	return func(file target.File) bool {
		resolved, ok := configResolver.ResolveTarget(file)
		if !ok {
			return false
		}
		if resolved.MergedConfig == nil {
			return true
		}
		if requiresResolution, found := requiresResolutionByMerged.Load(resolved.MergedConfig); found {
			return !requiresResolution
		}
		requiresResolution := false
		for _, configured := range resolved.EnabledRules {
			if !configured.IsEslintPluginRule && configured.RequiresModuleResolution {
				requiresResolution = true
				break
			}
		}
		requiresResolutionByMerged.Store(resolved.MergedConfig, requiresResolution)
		return !requiresResolution
	}
}

// newSkipSourceBindingPredicate returns a concurrency-safe target predicate
// reporting whether a target has zero native Go rules configured (such as pure
// JS-plugin-only or zero-rule targets), allowing source-only root batches that
// contain only such targets to skip binder.BindSourceFile.
func newSkipSourceBindingPredicate(configResolver *configLint.Resolver) func(target.File) bool {
	if configResolver == nil {
		return nil
	}
	var hasNativeByMerged collections.SyncMap[*rslintconfig.MergedConfig, bool]
	return func(file target.File) bool {
		resolved, ok := configResolver.ResolveTarget(file)
		if !ok {
			return false
		}
		if resolved.MergedConfig == nil {
			return true
		}
		if hasNative, found := hasNativeByMerged.Load(resolved.MergedConfig); found {
			return !hasNative
		}
		hasNative := false
		for _, configured := range resolved.EnabledRules {
			if !configured.IsEslintPluginRule {
				hasNative = true
				break
			}
		}
		hasNativeByMerged.Store(resolved.MergedConfig, hasNative)
		return !hasNative
	}
}
