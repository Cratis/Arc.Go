// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"context"
	"fmt"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/tools/go/packages"
)

type generationSources struct {
	load     *packages.Config
	patterns []string
	analyses []*analysis
}

func loadGenerationSources(ctx context.Context, config Config, profile ApplicationProfile) (generationSources, error) {
	load, patterns := generationPackageConfig(ctx, config)
	if err := overlayGeneratedAdapters(load, patterns); err != nil {
		return generationSources{}, err
	}
	load.Mode = packages.NeedName | packages.NeedFiles | packages.NeedModule | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports | packages.NeedTypesSizes
	if needsDependencySyntax(profile) {
		load.Mode |= packages.NeedDeps
		load.ParseFile = standardLibrarySourceParser(standardLibraryRoot(ctx, config.Dir))
	}
	loaded, err := packages.Load(load, patterns...)
	if err != nil {
		return generationSources{}, fmt.Errorf("load selected packages: %w", err)
	}
	analyses, err := analyzeGenerationPackages(loaded)
	if err != nil {
		return generationSources{}, err
	}
	return generationSources{load: load, patterns: patterns, analyses: analyses}, nil
}

func needsDependencySyntax(profile ApplicationProfile) bool {
	return profile.TypeScript.Out != "" || profile.OpenAPI != nil || profile.Screenplay != nil
}

func generationPackageConfig(ctx context.Context, config Config) (*packages.Config, []string) {
	patterns := config.Patterns
	if len(patterns) == 0 {
		patterns = []string{"."}
	}
	load := &packages.Config{Context: ctx, Dir: config.Dir, Mode: packages.NeedName | packages.NeedFiles | packages.NeedModule, Overlay: map[string][]byte{}}
	if config.Tags != "" {
		load.BuildFlags = []string{"-tags=" + config.Tags}
	}
	return load, patterns
}

func overlayGeneratedAdapters(load *packages.Config, patterns []string) error {
	listed, err := packages.Load(load, patterns...)
	if err != nil {
		return fmt.Errorf("list selected packages: %w", err)
	}
	if len(listed) == 0 {
		return fmt.Errorf("no packages matched")
	}
	for _, pkg := range listed {
		if err := overlayGeneratedAdapter(load.Overlay, pkg); err != nil {
			return err
		}
	}
	return nil
}

func overlayGeneratedAdapter(overlay map[string][]byte, pkg *packages.Package) error {
	if pkg.Module == nil || !pkg.Module.Main {
		return fmt.Errorf("%s: select packages in the current module, not dependencies", pkg.PkgPath)
	}
	dir, err := packageDirectory(pkg)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, Filename)
	_, exists, err := readOwnedAdapter(path)
	if err != nil || !exists {
		return err
	}
	// Find the handwritten package clause even when the old generated file
	// contains syntax errors, missing imports, or a stale package name.
	name, err := sourcePackageName(pkg, path)
	if err != nil {
		return err
	}
	overlay[path] = []byte("package " + name + "\n")
	return nil
}

func analyzeGenerationPackages(loaded []*packages.Package) ([]*analysis, error) {
	sort.Slice(loaded, func(i, j int) bool { return loaded[i].PkgPath < loaded[j].PkgPath })
	var analyses []*analysis
	for _, pkg := range loaded {
		if len(pkg.Errors) > 0 {
			return nil, sortedPackageErrors(pkg.Errors)
		}
		a, err := analyze(pkg)
		if err != nil {
			return nil, err
		}
		analyses = append(analyses, a)
	}
	return analyses, nil
}

func sortedPackageErrors(errors []packages.Error) error {
	messages := make([]string, 0, len(errors))
	for _, e := range errors {
		messages = append(messages, e.Error())
	}
	sort.Strings(messages)
	return fmt.Errorf("%s", strings.Join(messages, "\n"))
}

func packageDirectory(pkg *packages.Package) (string, error) {
	if len(pkg.GoFiles) > 0 {
		return filepath.Dir(pkg.GoFiles[0]), nil
	}
	if len(pkg.Errors) > 0 {
		return "", fmt.Errorf("%s", pkg.Errors[0])
	}
	return "", fmt.Errorf("%s: no active Go files", pkg.PkgPath)
}
func sourcePackageName(pkg *packages.Package, generated string) (string, error) {
	for _, path := range pkg.GoFiles {
		if path == generated {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.PackageClauseOnly)
		if err != nil {
			return "", err
		}
		return file.Name.Name, nil
	}
	return pkg.Name, nil
}
