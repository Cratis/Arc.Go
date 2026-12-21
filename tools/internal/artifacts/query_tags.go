// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"errors"
	"strconv"
	"strings"
)

// validateQueryStructTag follows reflect.StructTag.Lookup's key and quoted-value boundaries,
// but continues after the first query key. It also refuses tags where Lookup would never reach a
// query part: a malformed pair before it, or a near-miss key. The independently versioned runtime uses the same check.
func validateQueryStructTag(raw string) error {
	seen := false
	for raw != "" {
		name, quoted, rest := nextStructTag(raw)
		if quoted == "" {
			return validateMalformedTagSuffix(raw)
		}
		raw = rest
		if name != "query" {
			// A near-miss key such as ,query or Query is never read, so its marker would be ignored.
			if strings.Contains(strings.ToLower(name), "query") {
				return errors.New("misspelled query struct tag key " + strconv.Quote(name))
			}
			continue
		}
		if seen {
			return errors.New("duplicate query struct tag")
		}
		if _, err := strconv.Unquote(quoted); err != nil {
			return errors.New("malformed query struct tag")
		}
		seen = true
	}
	return nil
}

func validateMalformedTagSuffix(raw string) error {
	// Lookup stops at a malformed pair. The query key may already have been read as part of another value.
	suffix := strings.ToLower(raw)
	if strings.Contains(suffix, "query") || strings.Contains(suffix, "calleridentity") {
		return errors.New("malformed struct tag before or at the query struct tag")
	}
	return nil
}

// nextStructTag stops at a malformed pair, preserving its key if the value is malformed.
func nextStructTag(raw string) (name, quoted, rest string) {
	raw = strings.TrimLeft(raw, " ")
	end := strings.IndexFunc(raw, func(c rune) bool { return c <= ' ' || c == ':' || c == '"' || c == 0x7f })
	if end <= 0 || raw[end] != ':' {
		return "", "", ""
	}
	name, value := raw[:end], raw[end+1:]
	end = structTagQuoteEnd(value)
	if end == 0 {
		return name, "", ""
	}
	return name, value[:end], value[end:]
}

// structTagQuoteEnd returns the length of a quoted value, or zero if it has no closing quote.
func structTagQuoteEnd(value string) int {
	if len(value) == 0 || value[0] != '"' {
		return 0
	}
	for i := 1; i < len(value); i++ {
		switch value[i] {
		case '\\':
			i++
		case '"':
			return i + 1
		}
	}
	return 0
}
