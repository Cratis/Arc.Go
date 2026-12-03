// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package localization

import (
	"regexp"
	"strings"
)

const languageAndExtlang = `(?:[a-z]{2,3}(?:-[a-z]{3}){0,3}|[a-z]{4,8})`
const scriptAndRegion = `(-[a-z]{4})?(-(?:[a-z]{2}|[0-9]{3}))?`
const variants = `(?:-(?:[a-z0-9]{5,8}|[0-9][a-z0-9]{3}))*`
const extensions = `(?:-[a-wy-z0-9](?:-[a-z0-9]{2,8})+)*`
const privateUse = `(?:-x(?:-[a-z0-9]{1,8})+)?`

var concreteTag = regexp.MustCompile(`^(` + languageAndExtlang + `)` + scriptAndRegion + `(` + variants + `)(` + extensions + `)` + privateUse + `$`)

// Base checks v1 concrete tag syntax and strips suffixes without native aliases.
func Base(tag string) string {
	if len(tag) > 35 || strings.Count(tag, "-") >= 8 {
		return ""
	}
	parts := concreteTag.FindStringSubmatch(asciiLower(tag))
	if parts == nil || hasDuplicate(parts[4], false) || hasDuplicate(parts[5], true) {
		return ""
	}
	return strings.Join(parts[1:5], "")
}

func asciiLower(value string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, value)
}

func hasDuplicate(suffix string, singletonsOnly bool) bool {
	seen := make(map[string]bool)
	for part := range strings.SplitSeq(strings.TrimPrefix(suffix, "-"), "-") {
		if singletonsOnly && len(part) != 1 {
			continue
		}
		if seen[part] {
			return true
		}
		seen[part] = true
	}
	return false
}

// CanonicalBase validates and cases configured BCP 47 base tags without
// substituting language aliases. Go's standard library has no tag validator.
func CanonicalBase(tag string) (string, bool) {
	base := Base(tag)
	if !isBase(tag, base) {
		return "", false
	}
	parts := concreteTag.FindStringSubmatch(base)
	script := parts[2]
	if script != "" {
		script = "-" + strings.ToUpper(script[1:2]) + script[2:]
	}
	return parts[1] + script + strings.ToUpper(parts[3]) + parts[4], true
}

func isBase(tag, base string) bool {
	return base != "" && len(base) == len(tag)
}
