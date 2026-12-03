// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package localization

import (
	"errors"
	"strings"
)

type aliases map[string]string

func newAliases(entries map[string]string) (aliases, error) {
	a := make(aliases, len(entries))
	for key, value := range entries {
		source, target := Base(key), Base(value)
		if !isBase(key, source) || !isBase(value, target) || a[source] != "" {
			return nil, errors.New("aliases must have distinct base tags as keys and base tags as targets")
		}
		a[source] = target
	}
	if a.hasCycle() {
		return nil, errors.New("aliases must be cycle-free")
	}
	return a, nil
}

func (a aliases) hasCycle() bool {
	// A language-only cycle could grow a retained suffix indefinitely or
	// be hidden by a whole-tag alias on one path but not on others.
	languageTarget := func(tag string) string { return primary(a[tag]) }
	for source := range a {
		if cyclic(source, languageTarget) || cyclic(source, a.rewrite) {
			return true
		}
	}
	return false
}

func primary(tag string) string {
	language, _, _ := strings.Cut(tag, "-")
	return language
}

func cyclic(tag string, next func(string) string) bool {
	seen := make(map[string]bool)
	for tag != "" {
		if seen[tag] {
			return true
		}
		seen[tag] = true
		tag = next(tag)
	}
	return false
}

func (a aliases) rewrite(tag string) string {
	if target := a[tag]; target != "" {
		return target
	}
	if language := primary(tag); language != tag && a[language] != "" {
		return a[language] + tag[len(language):]
	}
	return ""
}

func (a aliases) resolve(tag string) string {
	for next := a.rewrite(tag); next != ""; next = a.rewrite(tag) {
		tag = next
	}
	return tag
}
