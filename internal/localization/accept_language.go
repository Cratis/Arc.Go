// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package localization

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"strings"
)

const maxHeaderBytes = 8 * 1024
const maxHeaderEntries = 32

type preference struct {
	tag, alias    string
	weight, index int
}

// AcceptLanguage returns the matched language and the fallback to use only
// after later configured providers have had a chance to select a language.
func (p *Policy) AcceptLanguage(lines []string) (string, string) {
	ranges := p.readPreferences(lines)
	eligible := func(tag string) bool { return isEligible(ranges, tag) }
	first := p.firstEligible(eligible)
	fallback := first
	if first == "" {
		fallback = p.Default
	}
	for _, entry := range ranges {
		if entry.weight == 0 {
			break
		}
		if entry.tag == "*" {
			return first, fallback
		}
		if match := p.matchBase(entry.tag, eligible); match != "" {
			return match, fallback
		}
	}
	return "", fallback
}

func (p *Policy) readPreferences(lines []string) []preference {
	size := max(len(lines)-1, 0)
	for _, line := range lines {
		if len(line) > maxHeaderBytes-size {
			return nil
		}
		size += len(line)
	}
	entries := make(map[string]preference)
	for i, item := range strings.SplitN(strings.Join(lines, ","), ",", maxHeaderEntries+1) {
		if i >= maxHeaderEntries {
			break
		}
		tag, parameter, hasWeight := strings.Cut(item, ";")
		tag = strings.Trim(tag, " \t")
		if tag != "*" {
			tag = Base(tag)
		}
		weight := 1000
		if hasWeight {
			weight = Quality(strings.Trim(parameter, " \t"))
		}
		if previous, exists := entries[tag]; tag != "" && weight >= 0 && (!exists || weight > previous.weight) {
			entries[tag] = preference{tag: tag, alias: p.aliases.resolve(tag), weight: weight, index: i}
		}
	}
	ranges := slices.Collect(maps.Values(entries))
	slices.SortFunc(ranges, func(a, b preference) int {
		return cmp.Or(cmp.Compare(b.weight, a.weight), cmp.Compare(a.index, b.index))
	})
	return ranges
}

func isEligible(ranges []preference, tag string) bool {
	positive, excluded := -1, -1
	for _, entry := range ranges {
		// Written ranges win ties with aliased ones; exclusion wins if still tied.
		rank := max(2*prefixLength(entry.tag, tag)+1, 2*prefixLength(entry.alias, tag))
		if entry.weight == 0 {
			excluded = max(excluded, rank)
		} else {
			positive = max(positive, rank)
		}
	}
	return excluded < 0 || positive > excluded
}

func prefixLength(prefix, tag string) int {
	if prefix == "*" {
		return 0
	}
	if prefix == tag || strings.HasPrefix(tag, prefix+"-") {
		return len(prefix)
	}
	return -1
}

// Quality parses an RFC 9110 q parameter into thousandths, or returns -1.
func Quality(parameter string) int {
	if len(parameter) < 3 || parameter[0] != 'q' && parameter[0] != 'Q' || parameter[1] != '=' {
		return -1
	}
	whole, fraction, _ := strings.Cut(parameter[2:], ".")
	if (whole != "0" && whole != "1") || len(fraction) > 3 {
		return -1
	}
	for _, digit := range fraction {
		if digit < '0' || digit > '9' || whole == "1" && digit != '0' {
			return -1
		}
	}
	value, _ := strconv.Atoi(fraction + strings.Repeat("0", 3-len(fraction)))
	return int(whole[0]-'0')*1000 + value
}
