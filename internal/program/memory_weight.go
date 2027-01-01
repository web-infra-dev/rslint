package program

import "github.com/microsoft/TypeScript/tsc/shim/ast"

const (
	// SourceFileWeightUnitEighths is the fixed-point scale (8 eighths = 1.0
	// first-party file unit ≈ 1 MiB incl. GC headroom) shared by linter and
	// LSP memory budgeting.
	SourceFileWeightUnitEighths = 8

	declarationSyntaxWeightPerEighth = 500
	declarationTextWeightDivisor     = 100
)

// ExternalDeclarationWeightEighths returns the fixed-point memory weight (in
// eighths of a first-party source-file unit) of a non-first-party SourceFile.
// Non-declaration files keep full 1.0-unit pricing; external / non-root .d.ts
// files carry a 1/8-unit per-file metadata floor plus 1/8 unit per 500 syntax
// units (~500 AST nodes or ~50 KiB text, ~128 KiB incl. GC headroom).
func ExternalDeclarationWeightEighths(sf *ast.SourceFile) int {
	if sf == nil {
		return 0
	}
	if !sf.IsDeclarationFile {
		return SourceFileWeightUnitEighths
	}
	syntaxWeight := max(0, sf.NodeCount) + len(sf.Text())/declarationTextWeightDivisor
	return 1 + (syntaxWeight+declarationSyntaxWeightPerEighth/2)/declarationSyntaxWeightPerEighth
}

// SourceFileWeightUnitsFromEighths converts fixed-point eighths into ceiling
// file-equivalent memory units.
func SourceFileWeightUnitsFromEighths(totalEighths int) int {
	if totalEighths <= 0 {
		return 0
	}
	return (totalEighths + SourceFileWeightUnitEighths - 1) / SourceFileWeightUnitEighths
}

// WeightedSourceFileUnits computes the weighted non-default-library source-file
// equivalents in prog: first-party files keep full 1.0-unit pricing while
// external/imported .d.ts files scale with per-file metadata overhead plus
// AST/text syntax size, without double-counting bundled lib.*.d.ts files.
func WeightedSourceFileUnits(prog *Program) int {
	if prog == nil {
		return 0
	}
	firstParty := prog.FirstPartySourceFiles()
	nonDefault := prog.NonDefaultLibrarySourceFiles()
	if len(firstParty) >= len(nonDefault) {
		return len(firstParty)
	}
	firstPartySet := make(map[*ast.SourceFile]struct{}, len(firstParty))
	for _, sf := range firstParty {
		if sf != nil {
			firstPartySet[sf] = struct{}{}
		}
	}
	totalEighths := 0
	for _, sf := range nonDefault {
		if sf == nil {
			continue
		}
		if _, ok := firstPartySet[sf]; ok || !sf.IsDeclarationFile {
			totalEighths += SourceFileWeightUnitEighths
		} else {
			totalEighths += ExternalDeclarationWeightEighths(sf)
		}
	}
	return SourceFileWeightUnitsFromEighths(totalEighths)
}
