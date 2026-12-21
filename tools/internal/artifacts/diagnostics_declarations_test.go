// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	goanalysis "golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/packages"
)

func TestDeclarationDiagnostics(t *testing.T) {
	for _, tags := range []string{"", "arcdiagnostics"} {
		t.Run("tags="+tags, func(t *testing.T) {
			loaded := loadDiagnosticFixtures(t, tags, "./testdata/diagnostics/declarations")
			if len(loaded) != 1 {
				t.Fatalf("fixture packages = %d, want 1", len(loaded))
			}
			pkg := loaded[0]
			before := diagnosticSyntax(t, pkg)
			findings, err := runDeclarationDiagnosticsForTest(pkg)
			if err != nil {
				t.Fatal(err)
			}
			assertDeclarationDiagnostics(t, pkg, findings, tags != "")
			if !bytes.Equal(before, diagnosticSyntax(t, pkg)) {
				t.Fatal("analyzer mutated syntax")
			}
		})
	}
}

func TestDeclarationDiagnosticsAllowManualCommands(t *testing.T) {
	loaded := loadDiagnosticFixtures(t, "", "./testdata/diagnostics/manualcommands", "./testdata/diagnostics/unselectedcommands")
	if len(loaded) != 2 {
		t.Fatalf("fixture packages = %d, want 2", len(loaded))
	}
	for _, pkg := range loaded {
		t.Run(pkg.Name, func(t *testing.T) {
			findings, err := runDeclarationDiagnosticsForTest(pkg)
			if err != nil || len(findings) != 0 {
				t.Fatalf("manual command findings = %+v, error = %v", findings, err)
			}
		})
	}
}

func TestDeclarationDiagnosticsManualRegistrationLimits(t *testing.T) {
	loaded := loadDiagnosticFixtures(t, "", "./testdata/diagnostics/crossmanualcommands/...")
	if len(loaded) != 2 {
		t.Fatalf("fixture packages = %d, want 2", len(loaded))
	}
	for _, pkg := range loaded {
		t.Run(pkg.Name, func(t *testing.T) {
			findings, err := runDeclarationDiagnosticsForTest(pkg)
			if err != nil {
				t.Fatal(err)
			}
			assertManualRegistrationFindings(t, pkg, findings)
		})
	}
}

func runDeclarationDiagnosticsForTest(pkg *packages.Package) ([]goanalysis.Diagnostic, error) {
	var findings []goanalysis.Diagnostic
	_, err := DeclarationAnalyzer.Run(&goanalysis.Pass{
		Analyzer: DeclarationAnalyzer, Fset: pkg.Fset, Files: pkg.Syntax,
		Pkg: pkg.Types, TypesInfo: pkg.TypesInfo, TypesSizes: pkg.TypesSizes,
		Report: func(finding goanalysis.Diagnostic) { findings = append(findings, finding) },
	})
	return findings, err
}

func assertManualRegistrationFindings(t *testing.T, pkg *packages.Package, findings []goanalysis.Diagnostic) {
	t.Helper()
	wantNames := map[string]bool{}
	if pkg.Name == "feature" {
		wantNames = map[string]bool{"Greet": true, "Wrapped": true}
	}
	if len(findings) != len(wantNames) {
		t.Fatalf("findings = %+v, want commands %v (ignored commands must stay clean)", findings, wantNames)
	}
	for _, finding := range findings {
		name := manualDiagnosticName(pkg, finding, wantNames)
		assertManualRegistrationFinding(t, pkg, finding, name)
		delete(wantNames, name)
	}
}

func manualDiagnosticName(pkg *packages.Package, finding goanalysis.Diagnostic, wantNames map[string]bool) string {
	for candidate := range wantNames {
		if pkg.Types.Scope().Lookup(candidate).Pos() == finding.Pos {
			return candidate
		}
	}
	return ""
}

func assertManualRegistrationFinding(t *testing.T, pkg *packages.Package, finding goanalysis.Diagnostic, name string) {
	t.Helper()
	switch {
	case name == "", finding.Category != "ARC0002", int(finding.End-finding.Pos) != len(name),
		!strings.Contains(finding.Message, "arc:ignore if registered elsewhere, through a generic wrapper"):
		t.Fatalf("unexpected diagnostic or missing recovery at %s: %+v", pkg.Fset.Position(finding.Pos), finding)
	}
}

type expectedDeclarationDiagnostic struct{ code, reference string }

func assertDeclarationDiagnostics(t *testing.T, pkg *packages.Package, findings []goanalysis.Diagnostic, tagged bool) {
	t.Helper()
	expected := map[string]expectedDeclarationDiagnostic{}
	counts := map[string]int{}
	for _, path := range pkg.CompiledGoFiles {
		recordDeclarationMarkers(t, path, expected, counts)
	}
	assertDeclarationMarkerCounts(t, pkg, counts, tagged)
	if len(findings) != len(expected) {
		t.Fatalf("findings = %d, markers = %d: %+v", len(findings), len(expected), findings)
	}
	for _, finding := range findings {
		position := pkg.Fset.Position(finding.Pos).String()
		want, exists := expected[position]
		switch {
		case !exists, finding.Category != want.code, !strings.HasPrefix(finding.Message, want.code+": "),
			int(finding.End-finding.Pos) != len(want.reference):
			t.Fatalf("unexpected finding at %s: %+v, want %+v", position, finding, want)
		}
		delete(expected, position)
	}
	if len(expected) != 0 {
		t.Fatalf("missing diagnostics: %v", expected)
	}
}

func recordDeclarationMarkers(t *testing.T, path string, expected map[string]expectedDeclarationDiagnostic, counts map[string]int) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for number, line := range strings.Split(string(data), "\n") {
		source, marker, found := strings.Cut(line, "// want ")
		if !found {
			continue
		}
		code, reference, found := strings.Cut(marker, " ")
		span := regexp.MustCompile(`\b` + regexp.QuoteMeta(reference) + `\b`).FindStringIndex(source)
		if !found || span == nil {
			t.Fatalf("invalid marker %q", line)
		}
		location := fmt.Sprintf("%s:%d:%d", path, number+1, span[0]+1)
		expected[location] = expectedDeclarationDiagnostic{code, reference}
		counts[code]++
	}
}

func assertDeclarationMarkerCounts(t *testing.T, pkg *packages.Package, counts map[string]int, tagged bool) {
	t.Helper()
	wantCounts := declarationMarkerCounts(pkg)
	for code, want := range wantCounts {
		if tagged {
			want++
		}
		if counts[code] != want {
			t.Fatalf("%s markers = %d, want %d (fixture coverage disappeared)", code, counts[code], want)
		}
	}
}

func declarationMarkerCounts(pkg *packages.Package) map[string]int {
	wantCounts := map[string]int{"ARC0001": 12, "ARC0002": 3, "ARC0003": 1, "ARC0004": 2, "ARC0005": 3, "ARC0006": 3, "ARC0014": 3, "ARC0019": 2}
	for _, path := range pkg.CompiledGoFiles {
		if filepath.Base(path) == "generic_methods.go" {
			wantCounts["ARC0014"]++
		}
	}
	return wantCounts
}
