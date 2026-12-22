// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc_test

import (
	"os"
	"path"
	"strings"
	"testing"
)

func TestStaticSiteHostingExcerptsMatchCompiledExampleAndLocalLinks(t *testing.T) {
	document, err := os.ReadFile("Documentation/backend/go/core/hosting.md")
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile("static_files_example_test.go")
	if err != nil {
		t.Fatal(err)
	}
	_, section, found := strings.Cut(string(document), "## Serve an embedded public site")
	if !found {
		t.Fatal("missing static-site section")
	}
	section, _, found = strings.Cut(section, "## Boundaries")
	if !found {
		t.Fatal("missing following hosting section")
	}
	assertStaticHostingExcerpts(t, section, string(source))
	assertStaticHostingLinks(t, section)
}

func assertStaticHostingExcerpts(t *testing.T, section, source string) {
	t.Helper()
	normalize := func(text string) string {
		lines := strings.Split(text, "\n")
		for i := range lines {
			lines[i] = strings.TrimSpace(lines[i])
		}
		return strings.Join(lines, "\n")
	}
	count := 0
	for _, piece := range strings.Split(section, "```go\n")[1:] {
		block, _, found := strings.Cut(piece, "\n```")
		switch {
		case !found, !strings.Contains(normalize(source), normalize(block)):
			t.Fatalf("unmatched Go excerpt: %s", block)
		}
		count++
	}
	if count != 2 {
		t.Fatalf("checked %d excerpts, want 2", count)
	}
}

func assertStaticHostingLinks(t *testing.T, section string) {
	t.Helper()
	for _, piece := range strings.Split(section, "](")[1:] {
		target, _, _ := strings.Cut(piece, ")")
		if strings.Contains(target, ":") || strings.HasPrefix(target, "#") {
			continue
		}
		if _, err := os.Stat(path.Join("Documentation/backend/go/core", target)); err != nil {
			t.Fatalf("broken local link %q: %v", target, err)
		}
	}
}
