// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package contracttests_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"testing"
)

// TestFixturePackagesStayOutOfThePublicAPI keeps every contract-test fixture out of
// the root module's importable surface. A directory under ContractTests with
// non-test Go source is a package that pkg.go.dev publishes with each root-module
// release, so it must live below ContractTests/internal. Test-only directories
// (only _test.go files) are not importable and may stay where they are.
func TestFixturePackagesStayOutOfThePublicAPI(t *testing.T) {
	internal, exposed := scanPublicSurfaceFixturePackages(t)
	slices.Sort(exposed)
	if exposed = slices.Compact(exposed); len(exposed) > 0 {
		t.Errorf("fixture packages outside ContractTests/internal are public API of the root module: %v", exposed)
	}
	slices.Sort(internal)
	internal = slices.Compact(internal)
	for _, want := range []string{"internal/generatedconsumer", "internal/observables/clientfixture", "internal/observables/generatedconsumerfixture", "internal/taskboard"} {
		if !slices.Contains(internal, want) {
			t.Errorf("fixture package %s is missing; found %v", want, internal)
		}
	}
}

func scanPublicSurfaceFixturePackages(t *testing.T) (internal, exposed []string) {
	t.Helper()
	err := fs.WalkDir(os.DirFS("."), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return publicSurfaceFixtureDirectoryError(name, entry)
		}
		dir, err := publicSurfaceFixtureSourceDir(t, name)
		if err != nil || dir == "" {
			return err
		}
		if isPublicSurfaceInternalFixture(dir) {
			internal = append(internal, dir)
		} else {
			exposed = append(exposed, dir)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return internal, exposed
}

func isPublicSurfaceInternalFixture(dir string) bool {
	return dir == "internal" || strings.HasPrefix(dir, "internal/")
}

func publicSurfaceFixtureDirectoryError(name string, entry fs.DirEntry) error {
	switch {
	case entry.Name() == "node_modules", name != "." && strings.HasPrefix(entry.Name(), "."):
		return fs.SkipDir
	default:
		return nil
	}
}

func publicSurfaceFixtureSourceDir(t *testing.T, name string) (string, error) {
	t.Helper()
	// Source comments and fixture instructions must name the internal host too.
	switch path.Ext(name) {
	case ".go", ".md", ".mjs":
		content, err := os.ReadFile(name)
		if err != nil {
			return "", err
		}
		if strings.Contains(string(content), path.Join("ContractTests", "taskboard", "host")) {
			t.Errorf("%s still refers to the old taskboard host path; use ContractTests/internal/taskboard/host", name)
		}
	}
	if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
		return "", nil
	}
	return path.Dir(name), nil
}

func TestPackageOverviewIdentifiesUnreleasedNestedModules(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "../doc.go", nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	if file.Doc == nil {
		t.Fatal("root package overview is missing")
	}
	for _, paragraph := range strings.Split(file.Doc.Text(), "\n\n") {
		if !strings.Contains(paragraph, "separate nested modules") {
			continue
		}
		if !strings.Contains(paragraph, "not yet released") {
			t.Error("nested modules must be identified as not yet released in the package overview")
		}
		for _, module := range []string{"tools", "integrations/chronicle", "integrations/mongodb"} {
			if !strings.Contains(paragraph, "github.com/cratis/arc.go/"+module) {
				t.Errorf("nested module %s is missing from the release-status paragraph", module)
			}
		}
		return
	}
	t.Fatal("root package overview does not explain the separate nested modules")
}
