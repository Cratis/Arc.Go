// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package localization

import (
	"errors"
	"fmt"
	"strings"
)

// Policy is an immutable UI language matcher.
type Policy struct {
	Default  string
	ordered  []string
	spelling map[string]string
	aliases  aliases
}

// New copies and validates the configured base tags and aliases.
func New(languages []string, fallback string, entries map[string]string) (*Policy, error) {
	if len(languages) == 0 {
		return nil, errors.New("at least one UI language is required")
	}
	p := &Policy{spelling: make(map[string]string, len(languages)), ordered: make([]string, 0, len(languages))}
	for _, tag := range languages {
		canonical, ok := CanonicalBase(tag)
		key := strings.ToLower(canonical)
		if !ok || p.spelling[key] != "" {
			return nil, fmt.Errorf("invalid or duplicate UI language %q", tag)
		}
		p.ordered = append(p.ordered, key)
		p.spelling[key] = canonical
	}
	canonical, ok := CanonicalBase(fallback)
	p.Default = p.spelling[strings.ToLower(canonical)]
	if !ok || p.Default == "" {
		return nil, errors.New("default UI language must be supported")
	}
	aliases, err := newAliases(entries)
	if err != nil {
		return nil, err
	}
	p.aliases = aliases
	return p, nil
}

// Match returns the supported spelling of an explicit choice, or empty if unmatched.
func (p *Policy) Match(tag string) string {
	return p.MatchAvailable(tag, func(string) bool { return true })
}

// MatchAvailable applies the policy using only eligible lower-case base tags.
func (p *Policy) MatchAvailable(tag string, eligible func(string) bool) string {
	return p.matchBase(Base(tag), eligible)
}

func (p *Policy) matchBase(base string, eligible func(string) bool) string {
	if base == "" {
		return ""
	}
	if match := p.spelling[base]; match != "" && eligible(base) {
		return match
	}
	base = p.aliases.resolve(base)
	for candidate := base; candidate != ""; candidate = parent(candidate) {
		if match := p.spelling[candidate]; match != "" && eligible(candidate) {
			return match
		}
	}
	var unique string
	for _, supported := range p.ordered {
		if strings.HasPrefix(supported, base+"-") && eligible(supported) {
			if unique != "" {
				return ""
			}
			unique = p.spelling[supported]
		}
	}
	return unique
}

func parent(tag string) string {
	last := strings.LastIndexByte(tag, '-')
	if last < 0 {
		return ""
	}
	tag = tag[:last]
	if singleton := strings.LastIndexByte(tag, '-'); len(tag)-singleton == 2 {
		return tag[:max(singleton, 0)]
	}
	return tag
}

func (p *Policy) firstEligible(eligible func(string) bool) string {
	if eligible(strings.ToLower(p.Default)) {
		return p.Default
	}
	for _, supported := range p.ordered {
		if eligible(supported) {
			return p.spelling[supported]
		}
	}
	return ""
}
