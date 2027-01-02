package suppressions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/web-infra-dev/rslint/internal/rule"
	"gotest.tools/v3/assert"
)

func tempWorkingDirectory(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	assert.NilError(t, err)
	return dir
}

func TestScopedUpdate(t *testing.T) {
	cwd := tempWorkingDirectory(t)
	checked := filepath.ToSlash(filepath.Join(cwd, "a.ts"))
	unchecked := filepath.ToSlash(filepath.Join(cwd, "fallback.ts"))
	private := filepath.Join(cwd, "private")
	assert.NilError(t, os.Mkdir(private, 0o755))
	for _, name := range []string{"a.ts", "fallback.ts", "private/untouched.ts", "former-dir"} {
		assert.NilError(t, os.WriteFile(filepath.Join(cwd, name), nil, 0o644))
	}
	linkErr := os.Symlink("gone.ts", filepath.Join(cwd, "linked.ts"))
	if linkErr != nil && runtime.GOOS != "windows" {
		t.Fatal(linkErr)
	}
	remote := filepath.Join(cwd, "remote")
	assert.NilError(t, os.Mkdir(remote, 0o755))
	makeDirectoryLink(t, remote, filepath.Join(cwd, "linked-dir"))
	assert.NilError(t, os.Remove(remote))
	assert.NilError(t, os.Chmod(private, 0))
	t.Cleanup(func() { _ = os.Chmod(private, 0o755) })
	path := filepath.Join(cwd, DefaultFilename)
	driveKey := "D:/shared/file.ts"
	if runtime.GOOS == "windows" {
		driveKey = filepath.ToSlash(filepath.Join(cwd, "missing-on-mounted-drive.ts"))
	}
	initial := fmt.Sprintf(`{
		"a.ts":{"x":{"count":3},"y":{"count":1},"typed":{"count":2}},
		"fallback.ts":{"x":{"count":1}},
		"private/untouched.ts":{"x":{"count":1}},
		"gone.ts":{"x":{"count":1}},
		"incomplete.ts":{"plugin/check":{"count":1}},
		"linked.ts":{"x":{"count":1}},
		"linked-dir/src/file.ts":{"x":{"count":1}},
		"former-dir/old.ts":{"x":{"count":1}},
		"^/old.ts":{"x":{"count":1}},
		%q:{"x":{"count":1}},
		"//server/share/file.ts":{"x":{"count":1}}
	}`, driveKey)
	assert.NilError(t, os.WriteFile(path, []byte(initial), 0o644))
	diagnostics := []rule.RuleDiagnostic{
		{FilePath: checked, RuleName: "x", Severity: rule.SeverityError},
		{FilePath: checked, RuleName: "z", Severity: rule.SeverityWarning},
		{FilePath: unchecked, RuleName: "x", Severity: rule.SeverityError},
	}
	run := func(options Options, unused bool) *File {
		t.Helper()
		file, err := Open(cwd, options)
		assert.NilError(t, err)
		results := []FileResult{
			{Path: checked, SkippedRules: []string{"typed"}},
			{Path: unchecked, Unchecked: true},
			// The plugin could not read a file that disappeared during lint.
			{Path: filepath.ToSlash(filepath.Join(cwd, "incomplete.ts")), SkippedRules: []string{"plugin/check"}, Incomplete: true},
		}
		visible, stale, err := file.Apply(t.Context(), results, append([]rule.RuleDiagnostic(nil), diagnostics...))
		if err != nil || stale != unused || len(visible) != 2 || visible[0].RuleName != "z" || visible[1].FilePath != unchecked {
			t.Fatalf("apply: %v, stale %v, error %v", visible, stale, err)
		}
		return file
	}
	run(Options{}, true)
	recorded := run(Options{Mode: Record, Rules: []string{"x"}}, true)
	if got := recorded.entries["a.ts"]; got["x"].Count != 1 || got["y"].Count != 1 {
		t.Fatalf("recorded counts: %v", got)
	}
	// Both files moved after the final observation. Its verified counts and
	// its skipped rules still govern pruning for their original paths.
	for _, name := range []string{"a.ts", "fallback.ts"} {
		assert.NilError(t, os.Rename(filepath.Join(cwd, name), filepath.Join(cwd, name+".saved")))
	}
	pruned := run(Options{Mode: Prune}, false)
	want := entries{
		"a.ts":                   {"x": {Count: 1}, "typed": {Count: 2}},
		"fallback.ts":            {"x": {Count: 1}},
		"incomplete.ts":          {"plugin/check": {Count: 1}},
		"private/untouched.ts":   {"x": {Count: 1}},
		"linked-dir/src/file.ts": {"x": {Count: 1}},
		"//server/share/file.ts": {"x": {Count: 1}},
	}
	if runtime.GOOS != "windows" {
		want[driveKey] = map[string]entry{"x": {Count: 1}}
	}
	if linkErr == nil {
		want["linked.ts"] = map[string]entry{"x": {Count: 1}}
	}
	assert.DeepEqual(t, pruned.entries, want)
}

func TestUncheckedOnlyTargetsDoNotMutateBaseline(t *testing.T) {
	cwd := tempWorkingDirectory(t)
	broken := filepath.ToSlash(filepath.Join(cwd, "broken.ts"))
	f, err := Open(cwd, Options{Mode: Record})
	assert.NilError(t, err)
	_, _, err = f.Apply(t.Context(), []FileResult{{Path: broken, Unchecked: true}}, nil)
	assert.NilError(t, err)
	if _, err := os.Stat(filepath.Join(cwd, DefaultFilename)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no baseline to be created for unchecked-only targets, stat err=%v", err)
	}

	const initial = `{"gone.ts":{"x":{"count":1}}}`
	assert.NilError(t, os.WriteFile(filepath.Join(cwd, DefaultFilename), []byte(initial), 0o644))
	pruner, err := Open(cwd, Options{Mode: Prune})
	assert.NilError(t, err)
	_, _, err = pruner.Apply(t.Context(), []FileResult{{Path: broken, Unchecked: true}}, nil)
	assert.NilError(t, err)
	content, err := os.ReadFile(filepath.Join(cwd, DefaultFilename))
	assert.NilError(t, err)
	assert.Equal(t, string(content), initial)
}

func TestMissingBaseline(t *testing.T) {
	cwd := tempWorkingDirectory(t)
	if file, err := Open(cwd, Options{}); err != nil || file != nil {
		t.Fatalf("plain check: file=%v, err=%v", file, err)
	}
	if _, err := Open(cwd, Options{Location: "missing.json"}); err == nil {
		t.Fatal("explicit missing baseline was accepted")
	}
	f, err := Open(cwd, Options{Mode: Prune})
	assert.NilError(t, err)
	if _, _, err := f.Apply(t.Context(), nil, nil); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(cwd, DefaultFilename)); err != nil || string(data) != "{}\n" {
		t.Fatalf("prune missing default: %q, %v", data, err)
	}
}

func reportError(ctx context.Context, f *File, path, id string) ([]rule.RuleDiagnostic, bool, error) {
	path = filepath.ToSlash(path)
	return f.Apply(ctx, []FileResult{{Path: path}}, []rule.RuleDiagnostic{
		{FilePath: path, RuleName: id, Severity: rule.SeverityError},
	})
}

func TestWorkingDirectoryPaths(t *testing.T) {
	root := tempWorkingDirectory(t)
	repo, link := filepath.Join(root, "project", "repo"), filepath.Join(root, "link")
	src := filepath.Join(repo, "src")
	assert.NilError(t, os.MkdirAll(src, 0o755))
	destination := repo
	// On case-insensitive volumes the physical path also restores the stored case.
	alternate := filepath.Join(filepath.Dir(repo), "REPO")
	if _, err := os.Stat(alternate); err == nil && runtime.GOOS != "windows" {
		destination = alternate
	}
	makeDirectoryLink(t, destination, link)
	t.Chdir(link)
	native := repo
	if runtime.GOOS == "windows" {
		native = link
	}
	for location, want := range map[string]string{
		root:             filepath.Join(root, "rslint-suppressions_"+cwdHash(native)),
		"../shared.json": filepath.Join(filepath.Dir(link), "shared.json"),
	} {
		f, err := Open(link, Options{Mode: Record, Location: location})
		assert.NilError(t, err)
		assert.Equal(t, f.path, want)
		for name, want := range map[string]string{
			filepath.Join(src, "app.js"):         "src/app.js",
			filepath.Join(link, "src", "app.js"): "src/app.js",
			filepath.Join(root, "outside.js"):    "../../outside.js",
		} {
			if got := f.fileKey(filepath.ToSlash(name)); got != want {
				t.Fatalf("fileKey(%q) = %q, want %q", name, got, want)
			}
		}
	}
}

func TestFileKeyUsesNativeRelativePaths(t *testing.T) {
	check := func(cwd, path, want string) {
		t.Helper()
		f := File{cwd: cwd}
		if got := f.fileKey(path); got != want {
			t.Errorf("fileKey(%q, %q) = %q, want %q", cwd, path, got, want)
		}
	}
	check("/tree/pkg/", "/tree/pkg-extra/File.js", "../pkg-extra/File.js")
	check("/", "/File.js", "File.js")
	check("/tree/pkg/", "/tree/Pkg/File.js", "../Pkg/File.js")
	if runtime.GOOS == "windows" {
		check("C:/tree/pkg/", "c:/tree/pkg/File.js", "File.js")
		check("C:/tree/", "d:/Shared/File.js", "d:/Shared/File.js")
		check("C:/tree/", "D:/Shared/File.js", "d:/Shared/File.js")
		check("//server/share/pkg/", "//SERVER/SHARE/pkg/File.js", "File.js")
		check(`\\server\share\pkg`, "//SERVER/SHARE/pkg/File.js", "File.js")
		check("//server/share/pkg/", "//server/other/File.js", "//server/other/File.js")
		check("//server/share", "//SERVER/SHARE/File.js", "File.js")
	}
}

func TestNormalizeDriveKeys(t *testing.T) {
	owner := json.RawMessage(`"team"`)
	ticket := json.RawMessage(`123`)
	for range 50 {
		data := entries{
			"C:/Alpha.js": {"a": {Count: 1}},
			"D:/Other.js": {"x": {Count: 1}},
			"E:/Beta.js":  {"b": {Count: 3}},
			"e:/Beta.js":  {"b": {Count: 3, Extra: map[string]json.RawMessage{"note": json.RawMessage(`"kept"`)}}},
			"D:/File.js": {
				"x": {Count: 2, Extra: map[string]json.RawMessage{"owner": owner}},
				"y": {Count: 1},
				"w": {Count: 4, Extra: map[string]json.RawMessage{"same": owner}},
			},
			"d:/File.js": {
				"x": {Count: 2, Extra: map[string]json.RawMessage{"ticket": ticket}},
				"z": {Count: 1},
				"w": {Count: 4, Extra: map[string]json.RawMessage{"same": owner}},
			},
			"relative/kept.js": {"r": {Count: 1}},
		}
		assert.NilError(t, normalizeDriveKeys(data))
		assert.DeepEqual(t, data, entries{
			"c:/Alpha.js": {"a": {Count: 1}},
			"d:/Other.js": {"x": {Count: 1}},
			"e:/Beta.js":  {"b": {Count: 3, Extra: map[string]json.RawMessage{"note": json.RawMessage(`"kept"`)}}},
			"d:/File.js": {
				"x": {Count: 2, Extra: map[string]json.RawMessage{"owner": owner, "ticket": ticket}},
				"y": {Count: 1},
				"z": {Count: 1},
				"w": {Count: 4, Extra: map[string]json.RawMessage{"same": owner}},
			},
			"relative/kept.js": {"r": {Count: 1}},
		})
		// Calling again on already-canonical keys is a no-op.
		assert.NilError(t, normalizeDriveKeys(data))
	}

	// Deterministic error order across multiple files and multiple rules.
	for range 20 {
		conflict := entries{
			"E:/Later.js": {"z": {Count: 1}},
			"e:/Later.js": {"z": {Count: 2}},
			"D:/First.js": {"b": {Count: 1}, "a": {Count: 1}},
			"d:/First.js": {"b": {Count: 2}, "a": {Count: 2}},
		}
		err := normalizeDriveKeys(conflict)
		assert.ErrorContains(t, err, `conflicting counts for rule "a" in "D:/First.js" and "d:/First.js"`)
	}

	// Conflicting extra field values are reported deterministically by field name.
	for range 20 {
		extraConflict := entries{
			"D:/File.js": {"x": {Count: 2, Extra: map[string]json.RawMessage{
				"zeta":  json.RawMessage(`"a"`),
				"owner": json.RawMessage(`"a"`),
				"alpha": json.RawMessage(`"a"`),
			}}},
			"d:/File.js": {"x": {Count: 2, Extra: map[string]json.RawMessage{
				"zeta":  json.RawMessage(`"b"`),
				"owner": json.RawMessage(`"b"`),
				"alpha": json.RawMessage(`"b"`),
			}}},
		}
		assert.ErrorContains(t, normalizeDriveKeys(extraConflict), `conflicting field "alpha" for rule "x" in "D:/File.js" and "d:/File.js"`)
	}
}

func TestApplyUnusedEarlyExitAndRuleSets(t *testing.T) {
	cwd := tempWorkingDirectory(t)
	aPath := filepath.ToSlash(filepath.Join(cwd, "a.ts"))
	bPath := filepath.ToSlash(filepath.Join(cwd, "b.ts"))
	assert.NilError(t, os.WriteFile(filepath.Join(cwd, "a.ts"), nil, 0o644))
	assert.NilError(t, os.WriteFile(filepath.Join(cwd, "b.ts"), nil, 0o644))

	// Check mode: skipped rules do not count toward suppression or unused flags,
	// while non-skipped reduced counts trigger unused=true.
	skipped := make([]string, 64)
	baseRules := make(map[string]entry, 66)
	for i := range skipped {
		id := fmt.Sprintf("plugin/skip-%02d", i)
		skipped[i] = id
		baseRules[id] = entry{Count: 2}
	}
	baseRules["kept"] = entry{Count: 1}
	baseRules["stale"] = entry{Count: 2}

	checkFile := &File{
		cwd:     cwd,
		options: Options{Mode: Check},
		entries: entries{
			"a.ts": baseRules,
			"b.ts": {"kept": {Count: 1}},
		},
	}
	results := []FileResult{
		{Path: aPath, SkippedRules: skipped},
		{Path: bPath},
	}
	// Diagnostics for skipped rules remain visible; kept is suppressed; stale has 1 < 2 -> unused=true.
	diags := []rule.RuleDiagnostic{
		{FilePath: aPath, RuleName: skipped[63], Severity: rule.SeverityError, Origin: rule.DiagnosticOriginLint},
		{FilePath: aPath, RuleName: "kept", Severity: rule.SeverityError, Origin: rule.DiagnosticOriginLint},
		{FilePath: aPath, RuleName: "stale", Severity: rule.SeverityError, Origin: rule.DiagnosticOriginLint},
		{FilePath: bPath, RuleName: "kept", Severity: rule.SeverityError, Origin: rule.DiagnosticOriginLint},
	}
	visible, unused, err := checkFile.Apply(t.Context(), results, append([]rule.RuleDiagnostic(nil), diags...))
	assert.NilError(t, err)
	assert.Assert(t, unused)
	assert.Equal(t, len(visible), 1)
	assert.Equal(t, visible[0].RuleName, skipped[63])

	// When all non-skipped rules match recorded counts, unused must be false even if skipped rules have 0 diagnostics.
	diags = append(diags, rule.RuleDiagnostic{
		FilePath: aPath, RuleName: "stale", Severity: rule.SeverityError, Origin: rule.DiagnosticOriginLint,
	})
	visible, unused, err = checkFile.Apply(t.Context(), results, append([]rule.RuleDiagnostic(nil), diags...))
	assert.NilError(t, err)
	assert.Assert(t, !unused)
	assert.Equal(t, len(visible), 1)

	// Record mode: empty non-nil Rules slice records nothing; non-empty Rules slice records only selected rules.
	baselinePath := filepath.Join(cwd, DefaultFilename)
	assert.NilError(t, os.WriteFile(baselinePath, []byte(`{"a.ts":{"existing":{"count":1}}}`), 0o644))

	emptySel, err := Open(cwd, Options{Mode: Record, Rules: []string{}})
	assert.NilError(t, err)
	_, _, err = emptySel.Apply(t.Context(), []FileResult{{Path: aPath}}, []rule.RuleDiagnostic{
		{FilePath: aPath, RuleName: "r1", Severity: rule.SeverityError, Origin: rule.DiagnosticOriginLint},
	})
	assert.NilError(t, err)
	assert.DeepEqual(t, emptySel.entries, entries{"a.ts": {"existing": {Count: 1}}})

	selectedRules := make([]string, 64)
	for i := range selectedRules {
		selectedRules[i] = fmt.Sprintf("sel-%02d", i)
	}
	subsetSel, err := Open(cwd, Options{Mode: Record, Rules: selectedRules})
	assert.NilError(t, err)
	_, _, err = subsetSel.Apply(t.Context(), []FileResult{{Path: aPath}}, []rule.RuleDiagnostic{
		{FilePath: aPath, RuleName: "sel-63", Severity: rule.SeverityError, Origin: rule.DiagnosticOriginLint},
		{FilePath: aPath, RuleName: "unselected", Severity: rule.SeverityError, Origin: rule.DiagnosticOriginLint},
	})
	assert.NilError(t, err)
	assert.DeepEqual(t, subsetSel.entries, entries{
		"a.ts": {"existing": {Count: 1}, "sel-63": {Count: 1}},
	})
}

func makeDirectoryLink(t *testing.T, destination, link string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		// cspell:ignore mklink
		if output, err := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", link, destination).CombinedOutput(); err != nil {
			t.Fatalf("create directory junction: %v\n%s", err, output)
		}
	} else if err := os.Symlink(destination, link); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateMergesLatestAndPreservesMode(t *testing.T) {
	cwd := tempWorkingDirectory(t)
	baselinePath := filepath.Join(cwd, DefaultFilename)
	assert.NilError(t, os.WriteFile(baselinePath+".tmp", []byte("unrelated"), 0o600))
	assert.NilError(t, os.WriteFile(baselinePath, []byte(`{"test.js":{"rule0":{"count":1}}}`), 0o600))

	writer, err := Open(cwd, Options{Mode: Record})
	assert.NilError(t, err)
	// Simulate another update landing before this writer flushes.
	assert.NilError(t, os.WriteFile(baselinePath, []byte(`{"test.js":{"rule0":{"count":1},"rule1":{"count":1}}}`), 0o600))

	name := filepath.Join(cwd, "test.js")
	_, _, err = reportError(t.Context(), writer, name, "rule2")
	assert.NilError(t, err)

	if runtime.GOOS != "windows" {
		info, err := os.Stat(baselinePath)
		assert.NilError(t, err)
		assert.Equal(t, info.Mode().Perm(), os.FileMode(0o600))
	}

	leftover, err := os.ReadFile(baselinePath + ".tmp")
	assert.NilError(t, err)
	assert.Equal(t, string(leftover), "unrelated")

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := reportError(ctx, writer, name, "cancelled"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled write returned %v", err)
	}

	f, err := Open(cwd, Options{})
	want := entries{"test.js": {"rule0": {Count: 1}, "rule1": {Count: 1}, "rule2": {Count: 1}}}
	assert.NilError(t, err)
	assert.Assert(t, f != nil)
	assert.DeepEqual(t, f.entries, want)
}

func TestUpdateRequiresBaselineWriteAccess(t *testing.T) {
	cwd := tempWorkingDirectory(t)
	baselinePath := filepath.Join(cwd, DefaultFilename)
	const original = `{"a.js":{"x":{"count":1}}}`
	assert.NilError(t, os.WriteFile(baselinePath, []byte(original), 0o444))
	t.Cleanup(func() { _ = os.Chmod(baselinePath, 0o600) })
	if file, err := os.OpenFile(baselinePath, os.O_WRONLY, 0); err == nil {
		_ = file.Close()
		t.Skip("current user can write a read-only file")
	} else if !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	f, err := Open(cwd, Options{Mode: Record})
	assert.NilError(t, err)
	// An unchanged count does not need to replace the read-only baseline.
	if _, _, err := reportError(t.Context(), f, filepath.Join(cwd, "a.js"), "x"); err != nil {
		t.Fatalf("record unchanged count on read-only baseline: got %v, want nil", err)
	}
	// A changed count must require write permission before replacing the file.
	if _, _, err := reportError(t.Context(), f, filepath.Join(cwd, "a.js"), "y"); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("record new count on read-only baseline: expected a permission error, got %v", err)
	}
	if content, err := os.ReadFile(baselinePath); err != nil || string(content) != original {
		t.Fatalf("read-only baseline: %q, %v", content, err)
	}

	// A writable existing baseline inside a read-only directory must still
	// succeed for unchanged record/prune runs without creating a lock file.
	if runtime.GOOS != "windows" {
		roDir := filepath.Join(cwd, "ro-dir")
		assert.NilError(t, os.Mkdir(roDir, 0o755))
		roBaseline := filepath.Join(roDir, "base.json")
		assert.NilError(t, os.WriteFile(roBaseline, []byte(original), 0o644))
		assert.NilError(t, os.Chmod(roDir, 0o555))
		t.Cleanup(func() { _ = os.Chmod(roDir, 0o755) })
		if err := probeDirectoryWritable(roDir); errors.Is(err, os.ErrPermission) {
			for _, mode := range []Mode{Record, Prune} {
				roFile, err := Open(cwd, Options{Mode: mode, Location: roBaseline})
				assert.NilError(t, err)
				if _, _, err := reportError(t.Context(), roFile, filepath.Join(cwd, "a.js"), "x"); err != nil {
					t.Fatalf("mode %v unchanged count in read-only dir: got %v, want nil", mode, err)
				}
			}
			recFile, err := Open(cwd, Options{Mode: Record, Location: roBaseline})
			assert.NilError(t, err)
			if _, _, err := reportError(t.Context(), recFile, filepath.Join(cwd, "a.js"), "y"); !errors.Is(err, os.ErrPermission) {
				t.Fatalf("record changed count in read-only dir: expected permission error, got %v", err)
			}
		}
	}
}

func TestUpdateThroughFileSymlink(t *testing.T) {
	cwd := tempWorkingDirectory(t)
	path := filepath.Join(cwd, DefaultFilename)
	assert.NilError(t, os.WriteFile(path, []byte("{}"), 0o600))
	link := filepath.Join(cwd, "linked.json")
	if err := os.Symlink(DefaultFilename, link); err != nil {
		t.Skipf("file symlink unavailable: %v", err)
	}
	f, err := Open(cwd, Options{Mode: Record, Location: link})
	assert.NilError(t, err)
	if _, _, err := reportError(t.Context(), f, filepath.Join(cwd, "test.js"), "x"); err != nil {
		t.Fatal(err)
	}
	defaultFile, err := Open(cwd, Options{})
	if err != nil || defaultFile == nil || defaultFile.entries["test.js"]["x"].Count != 1 {
		t.Fatalf("write via symlink: file=%v err=%v", defaultFile, err)
	}
	assert.NilError(t, os.Remove(path))
	_, _, err = reportError(t.Context(), f, filepath.Join(cwd, "test.js"), "y")
	assert.ErrorContains(t, err, "cannot resolve suppressions destination")
	if name, err := os.Readlink(link); err != nil || name != DefaultFilename {
		t.Fatalf("stored symlink = %q, err=%v", name, err)
	}
}

func TestUpdatePreservesLiteralBackslash(t *testing.T) {
	if filepath.Separator == '\\' {
		t.Skip("backslash is a path separator")
	}
	cwd := tempWorkingDirectory(t)
	const location = `cache\base.json`
	assert.NilError(t, os.Mkdir(filepath.Join(cwd, "cache"), 0o755))
	for _, name := range []string{location, "cache/base.json"} {
		assert.NilError(t, os.WriteFile(filepath.Join(cwd, name), []byte("{}"), 0o644))
	}
	f, err := Open(cwd, Options{Mode: Record, Location: location})
	assert.NilError(t, err)
	if _, _, err := reportError(t.Context(), f, filepath.Join(cwd, "test.js"), "x"); err != nil {
		t.Fatal(err)
	}
	f, err = Open(cwd, Options{Location: location})
	if err != nil || f == nil || f.entries["test.js"]["x"].Count != 1 {
		t.Fatalf("recorded baseline: file=%v err=%v", f, err)
	}
	if content, err := os.ReadFile(filepath.Join(cwd, "cache/base.json")); err != nil || string(content) != "{}" {
		t.Fatalf("other baseline: %q, %v", content, err)
	}
}

func TestDirectoryHash(t *testing.T) {
	// These values come from ESLint's imurmurhash, including a signed UTF-16 tail.
	for cwd, want := range map[string]string{
		// cspell:disable-next-line
		"/repo": "ej76rc", "/项目/😀": "1uwwl2n", `C:\dev\project`: "1w51rpt", "/x高": "115w3s7",
	} {
		if got := cwdHash(cwd); got != want {
			t.Errorf("cwdHash(%q) = %q, want %q", cwd, got, want)
		}
	}
}

func TestUpdatePreservesExtraMembers(t *testing.T) {
	cwd := tempWorkingDirectory(t)
	for _, name := range []string{"a.js", "b.js"} {
		assert.NilError(t, os.WriteFile(filepath.Join(cwd, name), nil, 0o644))
	}
	const initial = `{
		"a.js":{"x":{"count":2,"reason":"deferred"}},
		"b.js":{"x":{"count":1,"ticket":9007199254740993}}
	}`
	baselinePath := filepath.Join(cwd, DefaultFilename)
	assert.NilError(t, os.WriteFile(baselinePath, []byte(initial), 0o644))
	for _, step := range []struct {
		mode   Mode
		reason string
	}{{Prune, `"deferred"`}, {Record, ""}} {
		file, err := Open(cwd, Options{Mode: step.mode})
		assert.NilError(t, err)
		_, _, err = reportError(t.Context(), file, filepath.Join(cwd, "a.js"), "x")
		assert.NilError(t, err)
		encoded, err := os.ReadFile(baselinePath)
		assert.NilError(t, err)
		var saved map[string]map[string]map[string]json.RawMessage
		assert.NilError(t, json.Unmarshal(encoded, &saved))
		assert.Equal(t, string(saved["a.js"]["x"]["count"]), "1")
		assert.Equal(t, string(saved["a.js"]["x"]["reason"]), step.reason)
		assert.Equal(t, string(saved["b.js"]["x"]["ticket"]), "9007199254740993")
	}
}

func TestRecordCreatesMissingParentDirectoryAndRejectsInvalidParent(t *testing.T) {
	cwd := tempWorkingDirectory(t)
	assert.NilError(t, os.WriteFile(filepath.Join(cwd, "a.js"), nil, 0o644))

	for _, location := range []string{".cache/suppressions/", "config/sub/suppressions.json"} {
		f, err := Open(cwd, Options{Mode: Record, Location: location})
		assert.NilError(t, err)
		_, _, err = reportError(t.Context(), f, filepath.Join(cwd, "a.js"), "no-debugger")
		assert.NilError(t, err)
		reopened, err := Open(cwd, Options{Location: location})
		assert.NilError(t, err)
		assert.Assert(t, reopened != nil)
		assert.Equal(t, reopened.entries["a.js"]["no-debugger"].Count, 1)
	}

	for _, invalid := range []string{"a.js/base.json", "a.js/sub/"} {
		f, err := Open(cwd, Options{Mode: Record, Location: invalid})
		if err == nil {
			err = f.ValidateWritable()
		}
		if err == nil {
			t.Fatalf("Open/ValidateWritable(%q) unexpectedly succeeded for non-directory parent", invalid)
		}
	}

	if runtime.GOOS != "windows" {
		assert.NilError(t, os.Symlink("missing-target", filepath.Join(cwd, "dangling-dir")))
		dangling, err := Open(cwd, Options{Mode: Record, Location: "dangling-dir/base.json"})
		if err == nil {
			err = dangling.ValidateWritable()
		}
		if err == nil {
			t.Fatal("Open/ValidateWritable unexpectedly succeeded for dangling parent directory symlink")
		}
		readonlyDir := filepath.Join(cwd, "readonly")
		assert.NilError(t, os.Mkdir(readonlyDir, 0o555))
		t.Cleanup(func() { _ = os.Chmod(readonlyDir, 0o755) })
		if err := probeDirectoryWritable(readonlyDir); errors.Is(err, os.ErrPermission) {
			for _, loc := range []string{"readonly/base.json", "readonly/missing/base.json"} {
				// Open itself stays read-only; ValidateWritable fails fast before autofix.
				f, err := Open(cwd, Options{Mode: Record, Location: loc})
				assert.NilError(t, err)
				if err := f.ValidateWritable(); !errors.Is(err, os.ErrPermission) {
					t.Fatalf("ValidateWritable(%q) = %v, want permission error", loc, err)
				}
			}
		}
	}
}

func TestOpenAndRecordIgnoreTempDirState(t *testing.T) {
	cwd := tempWorkingDirectory(t)
	baselinePath := filepath.Join(cwd, DefaultFilename)
	missingTmp := filepath.Join(cwd, "no-such-tmp")
	readonlyTmp := filepath.Join(cwd, "readonly-tmp")
	assert.NilError(t, os.Mkdir(readonlyTmp, 0o555))
	t.Cleanup(func() { _ = os.Chmod(readonlyTmp, 0o755) })

	for _, tmp := range []string{missingTmp, readonlyTmp} {
		t.Setenv("TMPDIR", tmp)
		t.Setenv("TEMP", tmp)
		t.Setenv("TMP", tmp)

		assert.NilError(t, os.WriteFile(baselinePath, []byte("{oops"), 0o644))
		if _, err := Open(cwd, Options{}); err == nil {
			t.Fatalf("TMPDIR=%q: invalid baseline was silently skipped", tmp)
		}

		assert.NilError(t, os.WriteFile(baselinePath, []byte(`{"a.js":{"no-var":{"count":1}}}`), 0o644))
		f, err := Open(cwd, Options{})
		assert.NilError(t, err)
		assert.Assert(t, f != nil)
		assert.Equal(t, f.entries["a.js"]["no-var"].Count, 1)

		rec, err := Open(cwd, Options{Mode: Record})
		assert.NilError(t, err)
		_, _, err = reportError(t.Context(), rec, filepath.Join(cwd, "b.js"), "no-debugger")
		assert.NilError(t, err)
	}
}

func TestResolveLocationPathWindowsDriveRelative(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows drive-relative paths apply only on Windows")
	}
	cwd := tempWorkingDirectory(t)
	vol := filepath.VolumeName(cwd)
	assert.Assert(t, vol != "")
	assert.Equal(t, resolveLocationPath(cwd, vol+"base.json"), filepath.Join(cwd, "base.json"))
	assert.Equal(t, resolveLocationPath(cwd, strings.ToLower(vol)+"sub/base.json"), filepath.Join(cwd, "sub", "base.json"))
	assert.Equal(t, resolveLocationPath(cwd, "/root-base.json"), filepath.Clean(vol+"/root-base.json"))

	f, err := Open(cwd, Options{Mode: Record, Location: vol + "drive-dir/"})
	assert.NilError(t, err)
	assert.Equal(t, f.path, filepath.Join(cwd, "drive-dir", "rslint-suppressions_"+cwdHash(cwd)))
}

func TestUpdateInNonListableWritableDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("0333 write-only directory mode applies only on Unix")
	}
	cwd := tempWorkingDirectory(t)
	dir := filepath.Join(cwd, "write-only")
	assert.NilError(t, os.Mkdir(dir, 0o333))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if _, err := os.ReadDir(dir); err == nil {
		t.Skip("current user can list a 0333 directory")
	} else if !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}

	const location = "write-only/base.json"
	first, err := Open(cwd, Options{Mode: Record, Location: location})
	assert.NilError(t, err)
	assert.NilError(t, first.ValidateWritable())
	_, _, err = reportError(t.Context(), first, filepath.Join(cwd, "a.js"), "no-debugger")
	assert.NilError(t, err)

	second, err := Open(cwd, Options{Mode: Record, Location: location})
	assert.NilError(t, err)
	_, _, err = reportError(t.Context(), second, filepath.Join(cwd, "b.js"), "no-debugger")
	assert.NilError(t, err)

	reopened, err := Open(cwd, Options{Location: location})
	assert.NilError(t, err)
	assert.Assert(t, reopened != nil)
	assert.DeepEqual(t, reopened.entries, entries{
		"a.js": {"no-debugger": {Count: 1}},
		"b.js": {"no-debugger": {Count: 1}},
	})
}

func TestUpdateDoesNotTouchCallerNamedLockFile(t *testing.T) {
	cwd := tempWorkingDirectory(t)
	const lockNamed = ".rslint-suppressions.lock"

	// Fresh custom baseline literally named .rslint-suppressions.lock.
	fresh, err := Open(cwd, Options{Mode: Record, Location: lockNamed})
	assert.NilError(t, err)
	_, _, err = reportError(t.Context(), fresh, filepath.Join(cwd, "a.js"), "no-debugger")
	assert.NilError(t, err)

	// Updating an existing baseline of that name preserves old and new entries.
	existing, err := Open(cwd, Options{Mode: Record, Location: lockNamed})
	assert.NilError(t, err)
	_, _, err = reportError(t.Context(), existing, filepath.Join(cwd, "b.js"), "no-debugger")
	assert.NilError(t, err)

	// Recording to the default baseline in the same directory preserves the
	// separate .rslint-suppressions.lock file untouched and leaves no temp files.
	def, err := Open(cwd, Options{Mode: Record})
	assert.NilError(t, err)
	_, _, err = reportError(t.Context(), def, filepath.Join(cwd, "c.js"), "no-debugger")
	assert.NilError(t, err)

	reopenedCustom, err := Open(cwd, Options{Location: lockNamed})
	assert.NilError(t, err)
	assert.Assert(t, reopenedCustom != nil)
	assert.DeepEqual(t, reopenedCustom.entries, entries{
		"a.js": {"no-debugger": {Count: 1}},
		"b.js": {"no-debugger": {Count: 1}},
	})

	reopenedDefault, err := Open(cwd, Options{})
	assert.NilError(t, err)
	assert.Assert(t, reopenedDefault != nil)
	assert.DeepEqual(t, reopenedDefault.entries, entries{
		"c.js": {"no-debugger": {Count: 1}},
	})

	dirEntries, err := os.ReadDir(cwd)
	assert.NilError(t, err)
	assert.Equal(t, len(dirEntries), 2)
}

func raceDetectorEnabled() bool {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return false
	}
	for _, setting := range info.Settings {
		if setting.Key == "-race" {
			return setting.Value == "true"
		}
	}
	return false
}

func TestApplyLazyAndSharedSkippedRuleSets(t *testing.T) {
	// 1. White-box check: ruleSetCache reuses one read-only set for identical
	// slice ranges and keeps distinct lengths, offsets, and concatenated
	// file-specific plugin failures completely separate.
	shared := make([]string, 50)
	for i := range shared {
		shared[i] = fmt.Sprintf("plugin/skipped-rule-%02d", i)
	}
	pluginFailed := slices.Concat(shared, []string{"plugin/failed-only-on-c"})

	var cache ruleSetCache
	fileA := &checkedFile{skippedRules: shared}
	fileB := &checkedFile{skippedRules: shared}
	filePrefix := &checkedFile{skippedRules: shared[:10]}
	fileOffset := &checkedFile{skippedRules: shared[10:20]}
	fileWithPluginFailure := &checkedFile{skippedRules: pluginFailed}
	fileSmall := &checkedFile{skippedRules: []string{"plugin/tiny-1", "plugin/tiny-2"}}

	assert.Assert(t, fileA.isSkipped(shared[49], &cache))
	assert.Assert(t, !fileA.isSkipped("plugin/failed-only-on-c", &cache))
	assert.Assert(t, fileB.isSkipped(shared[0], &cache))
	assert.Assert(t, fileA.skippedSet != nil && fileB.skippedSet != nil)
	assert.Equal(t, len(cache.sets), 1)

	// Same backing pointer with a shorter length must not alias the full slice.
	assert.Assert(t, filePrefix.isSkipped(shared[9], &cache))
	assert.Assert(t, !filePrefix.isSkipped(shared[10], &cache))
	assert.Equal(t, len(cache.sets), 2)

	// Different starting offset with the same length must not alias the prefix.
	assert.Assert(t, !fileOffset.isSkipped(shared[9], &cache))
	assert.Assert(t, fileOffset.isSkipped(shared[10], &cache))
	assert.Equal(t, len(cache.sets), 3)

	// File-specific plugin failure stays isolated from files sharing `shared`.
	assert.Assert(t, fileWithPluginFailure.isSkipped("plugin/failed-only-on-c", &cache))
	assert.Assert(t, fileWithPluginFailure.isSkipped(shared[49], &cache))
	assert.Assert(t, !fileA.isSkipped("plugin/failed-only-on-c", &cache))
	assert.Assert(t, !fileB.isSkipped("plugin/failed-only-on-c", &cache))
	assert.Equal(t, len(cache.sets), 4)

	// Small skipped slices avoid map allocations altogether.
	assert.Assert(t, fileSmall.isSkipped("plugin/tiny-2", &cache))
	assert.Assert(t, !fileSmall.isSkipped(shared[0], &cache))
	assert.Assert(t, fileSmall.skippedSet == nil)
	assert.Equal(t, len(cache.sets), 4)

	// 2. End-to-end correctness across Check, Record, and Prune when multiple
	// files share a skipped-rule slice and one file also has a plugin failure.
	cwd := tempWorkingDirectory(t)
	aPath := filepath.ToSlash(filepath.Join(cwd, "a.ts"))
	bPath := filepath.ToSlash(filepath.Join(cwd, "b.ts"))
	cPath := filepath.ToSlash(filepath.Join(cwd, "c.ts"))
	for _, name := range []string{"a.ts", "b.ts", "c.ts"} {
		assert.NilError(t, os.WriteFile(filepath.Join(cwd, name), nil, 0o644))
	}
	baselinePath := filepath.Join(cwd, DefaultFilename)
	initial := fmt.Sprintf(`{
		"a.ts":{%q:{"count":2},"plugin/failed-only-on-c":{"count":1},"active":{"count":1}},
		"b.ts":{%q:{"count":1},"active":{"count":1}},
		"c.ts":{%q:{"count":1},"plugin/failed-only-on-c":{"count":1},"active":{"count":1}}
	}`, shared[49], shared[0], shared[25])
	assert.NilError(t, os.WriteFile(baselinePath, []byte(initial), 0o644))

	results := []FileResult{
		{Path: aPath, SkippedRules: shared},
		{Path: bPath, SkippedRules: shared},
		{Path: cPath, SkippedRules: pluginFailed},
	}
	diags := []rule.RuleDiagnostic{
		{FilePath: aPath, RuleName: "active", Severity: rule.SeverityError, Origin: rule.DiagnosticOriginLint},
		{FilePath: bPath, RuleName: "active", Severity: rule.SeverityError, Origin: rule.DiagnosticOriginLint},
		{FilePath: cPath, RuleName: "active", Severity: rule.SeverityError, Origin: rule.DiagnosticOriginLint},
		// Diagnostic for a file-specific plugin-failed rule remains visible on c.ts.
		{FilePath: cPath, RuleName: "plugin/failed-only-on-c", Severity: rule.SeverityError, Origin: rule.DiagnosticOriginLint},
	}

	// Check: a.ts has 0 errors for "plugin/failed-only-on-c" (not skipped on a.ts),
	// so unused must be true even though c.ts skips it.
	checker, err := Open(cwd, Options{Mode: Check})
	assert.NilError(t, err)
	visible, unused, err := checker.Apply(t.Context(), results, append([]rule.RuleDiagnostic(nil), diags...))
	assert.NilError(t, err)
	assert.Assert(t, unused)
	assert.Equal(t, len(visible), 1)
	assert.Equal(t, visible[0].FilePath, cPath)
	assert.Equal(t, visible[0].RuleName, "plugin/failed-only-on-c")

	// Prune: removes unused "plugin/failed-only-on-c" from a.ts while preserving
	// all shared skipped rules and preserving "plugin/failed-only-on-c" on c.ts.
	pruner, err := Open(cwd, Options{Mode: Prune})
	assert.NilError(t, err)
	visible, unused, err = pruner.Apply(t.Context(), results, append([]rule.RuleDiagnostic(nil), diags...))
	assert.NilError(t, err)
	assert.Assert(t, !unused)
	assert.Equal(t, len(visible), 1)
	assert.DeepEqual(t, pruner.entries, entries{
		"a.ts": {shared[49]: {Count: 2}, "active": {Count: 1}},
		"b.ts": {shared[0]: {Count: 1}, "active": {Count: 1}},
		"c.ts": {shared[25]: {Count: 1}, "plugin/failed-only-on-c": {Count: 1}, "active": {Count: 1}},
	})

	// Record: skipped rules (shared and file-specific) are not recorded; non-skipped rules are.
	recorder, err := Open(cwd, Options{Mode: Record})
	assert.NilError(t, err)
	recordDiags := []rule.RuleDiagnostic{
		{FilePath: aPath, RuleName: shared[49], Severity: rule.SeverityError, Origin: rule.DiagnosticOriginLint},
		{FilePath: aPath, RuleName: "plugin/failed-only-on-c", Severity: rule.SeverityError, Origin: rule.DiagnosticOriginLint},
		{FilePath: cPath, RuleName: "plugin/failed-only-on-c", Severity: rule.SeverityError, Origin: rule.DiagnosticOriginLint},
	}
	visible, _, err = recorder.Apply(t.Context(), results, recordDiags)
	assert.NilError(t, err)
	// a.ts records "plugin/failed-only-on-c" (not skipped on a.ts), while shared[49]
	// on a.ts and "plugin/failed-only-on-c" on c.ts remain visible and unrecorded.
	assert.Equal(t, len(visible), 2)
	assert.Equal(t, recorder.entries["a.ts"]["plugin/failed-only-on-c"].Count, 1)
	assert.Equal(t, recorder.entries["a.ts"][shared[49]].Count, 2)
	assert.Equal(t, recorder.entries["c.ts"]["plugin/failed-only-on-c"].Count, 1)

	// 3. Lazy-construction and sharing regression checks:
	// (a) Clean files with 50 shared skipped rules and an empty baseline build
	//     zero skipped-rule sets (checked deterministically even under -race)
	//     and perform no per-file rule-set allocations in Record and Prune modes.
	// (b) Check mode across many files sharing 50 skipped rules builds the
	//     lookup map exactly once instead of once per file.
	const cleanCount = 500
	emptyDir := tempWorkingDirectory(t)
	assert.NilError(t, os.WriteFile(filepath.Join(emptyDir, DefaultFilename), []byte("{}\n"), 0o644))
	noSkipResults := make([]FileResult, cleanCount)
	sharedSkipResults := make([]FileResult, cleanCount)
	for i := range cleanCount {
		path := filepath.ToSlash(filepath.Join(emptyDir, fmt.Sprintf("file-%04d.ts", i)))
		noSkipResults[i] = FileResult{Path: path}
		sharedSkipResults[i] = FileResult{Path: path, SkippedRules: shared}
	}
	for _, mode := range []Mode{Record, Prune} {
		f, err := Open(emptyDir, Options{Mode: mode})
		assert.NilError(t, err)
		cleanVisible, cleanUnused, cleanBuiltSets, err := f.apply(t.Context(), sharedSkipResults, nil)
		assert.NilError(t, err)
		assert.Equal(t, len(cleanVisible), 0)
		assert.Assert(t, !cleanUnused)
		assert.Equal(t, len(f.entries), 0)
		assert.Equal(t, cleanBuiltSets, 0)

		if !raceDetectorEnabled() {
			// Warm up the no-skip path as well before measuring.
			_, _, err = f.Apply(t.Context(), noSkipResults, nil)
			assert.NilError(t, err)
			allocsNoSkip := testing.AllocsPerRun(20, func() {
				v, u, applyErr := f.Apply(t.Context(), noSkipResults, nil)
				if applyErr != nil || u || len(v) != 0 || len(f.entries) != 0 {
					t.Fatalf("mode %v no-skip Apply failed: visible=%d entries=%d unused=%v err=%v", mode, len(v), len(f.entries), u, applyErr)
				}
			})
			allocsSharedSkip := testing.AllocsPerRun(20, func() {
				v, u, applyErr := f.Apply(t.Context(), sharedSkipResults, nil)
				if applyErr != nil || u || len(v) != 0 || len(f.entries) != 0 {
					t.Fatalf("mode %v shared-skip Apply failed: visible=%d entries=%d unused=%v err=%v", mode, len(v), len(f.entries), u, applyErr)
				}
			})
			// Without lazy skipped-rule sets, 500 files × 50 rules adds ~1500+
			// allocations. Allow a small constant margin for disk I/O and
			// json.Unmarshal sync.Pool jitter across runs.
			if extra := allocsSharedSkip - allocsNoSkip; extra > 5 {
				t.Fatalf("mode %v clean files allocated %.1f allocs with 50 shared skipped rules vs %.1f with 0 skipped rules (extra %.1f > 5); expected no per-file rule-set allocations",
					mode, allocsSharedSkip, allocsNoSkip, extra)
			}
		}
	}

	// In Check mode with lookups across 200 files sharing the same 50-rule slice,
	// sharing the cached set builds exactly one lookup map and adds only a
	// constant number of allocations (1 rule set + 1 cache map), not O(fileCount).
	const checkCount = 200
	checkBase := make(entries, checkCount)
	checkNoSkip := make([]FileResult, checkCount)
	checkSharedSkip := make([]FileResult, checkCount)
	checkDiags := make([]rule.RuleDiagnostic, checkCount)
	for i := range checkCount {
		rel := fmt.Sprintf("src/file-%04d.ts", i)
		abs := "/repo/" + rel
		checkNoSkip[i] = FileResult{Path: abs}
		checkSharedSkip[i] = FileResult{Path: abs, SkippedRules: shared}
		checkBase[rel] = map[string]entry{"active": {Count: 1}}
		checkDiags[i] = rule.RuleDiagnostic{
			FilePath: abs,
			RuleName: "active",
			Severity: rule.SeverityError,
			Origin:   rule.DiagnosticOriginLint,
		}
	}
	checkFile := &File{
		cwd:     "/repo",
		options: Options{Mode: Check},
		entries: checkBase,
	}
	scratch := make([]rule.RuleDiagnostic, len(checkDiags))
	copy(scratch, checkDiags)
	visible, unused, builtSets, err := checkFile.apply(t.Context(), checkNoSkip, scratch)
	assert.NilError(t, err)
	assert.Equal(t, len(visible), 0)
	assert.Assert(t, !unused)
	assert.Equal(t, builtSets, 0)

	copy(scratch, checkDiags)
	visible, unused, builtSets, err = checkFile.apply(t.Context(), checkSharedSkip, scratch)
	assert.NilError(t, err)
	assert.Equal(t, len(visible), 0)
	assert.Assert(t, !unused)
	assert.Equal(t, builtSets, 1)

	if !raceDetectorEnabled() {
		allocsCheckNoSkip := testing.AllocsPerRun(20, func() {
			copy(scratch, checkDiags)
			v, u, applyErr := checkFile.Apply(t.Context(), checkNoSkip, scratch)
			if applyErr != nil || u || len(v) != 0 {
				t.Fatalf("check no-skip Apply failed: visible=%d unused=%v err=%v", len(v), u, applyErr)
			}
		})
		allocsCheckShared := testing.AllocsPerRun(20, func() {
			copy(scratch, checkDiags)
			v, u, applyErr := checkFile.Apply(t.Context(), checkSharedSkip, scratch)
			if applyErr != nil || u || len(v) != 0 {
				t.Fatalf("check shared-skip Apply failed: visible=%d unused=%v err=%v", len(v), u, applyErr)
			}
		})
		// Without sharing, 200 files × 50 rules adds ~800 allocations; sharing builds 1 set + 1 cache map (< 15 allocs).
		if extra := allocsCheckShared - allocsCheckNoSkip; extra > 15 {
			t.Fatalf("Check mode across %d files sharing 50 skipped rules added %.1f extra allocations (want <= 15 for one shared set)",
				checkCount, extra)
		}
	}
}

func TestFileMissingSkipsAllNetworkPathForms(t *testing.T) {
	cwd := tempWorkingDirectory(t)
	networkKeys := []string{
		"//server/share/file.ts",
		`\\server\share\file.ts`,
		`\/server/share/file.ts`,
		`/\server/share/file.ts`,
		"/??/UNC/server/share/file.ts",
		"/foo/../??/UNC/server/share/file.ts",
	}

	f := &File{cwd: cwd}
	for _, key := range networkKeys {
		if f.fileMissing(key) {
			t.Fatalf("fileMissing(%q) = true, want false", key)
		}
	}
	if !f.fileMissing("gone.ts") {
		t.Fatal("fileMissing(\"gone.ts\") = false, want true")
	}

	// Verify Prune preserves every network-path key while pruning regular missing keys.
	baseline := make(entries, len(networkKeys)+1)
	for _, key := range networkKeys {
		baseline[key] = map[string]entry{"x": {Count: 1}}
	}
	baseline["gone.ts"] = map[string]entry{"x": {Count: 1}}
	raw, err := json.Marshal(baseline)
	assert.NilError(t, err)
	assert.NilError(t, os.WriteFile(filepath.Join(cwd, DefaultFilename), raw, 0o644))

	pruner, err := Open(cwd, Options{Mode: Prune})
	assert.NilError(t, err)
	_, _, err = pruner.Apply(t.Context(), nil, nil)
	assert.NilError(t, err)

	delete(baseline, "gone.ts")
	assert.DeepEqual(t, pruner.entries, baseline)
}
