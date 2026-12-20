// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package validation

import (
	"encoding/json"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
)

func portableValid(rule RuleDescriptor, value reflect.Value) bool {
	value = unwrapPortableValue(value)
	present := portablePresent(value)
	switch rule.Name {
	case "notNull":
		return present
	case "notEmpty":
		return present && portableNotEmpty(value)
	}
	if !present {
		return true
	}
	if value.Kind() == reflect.String {
		return portableTextValid(rule, value.String())
	}
	return portableNumericValid(rule, value)
}

func unwrapPortableValue(value reflect.Value) reflect.Value {
	for value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface {
		if value.IsNil() {
			return reflect.Value{}
		}
		value = value.Elem()
	}
	return value
}

func portablePresent(value reflect.Value) bool {
	switch value.Kind() {
	case reflect.Invalid:
		return false
	case reflect.Slice, reflect.Map:
		return !value.IsNil()
	default:
		return true
	}
}

func portableNotEmpty(value reflect.Value) bool {
	switch value.Kind() {
	case reflect.String:
		return strings.TrimFunc(value.String(), jsSpace) != ""
	case reflect.Slice, reflect.Array:
		return value.Len() > 0
	default:
		return true
	}
}

func portableTextValid(rule RuleDescriptor, text string) bool {
	switch rule.Name {
	case "minLength", "maxLength", "length":
		return portableLengthValid(rule, float64(len(utf16.Encode([]rune(text)))))
	case "matches":
		var pattern string
		_ = json.Unmarshal(rule.Arguments[0], &pattern)
		return text == "" || regexp.MustCompile(pattern).MatchString(text)
	case "phone":
		return portablePhoneValid(text)
	case "url":
		return portableURLValid(text)
	case "emailAddress":
		return portableEmailValid(text)
	default:
		return false
	}
}

func portableLengthValid(rule RuleDescriptor, length float64) bool {
	switch rule.Name {
	case "minLength":
		return length >= ruleNumber(rule, 0)
	case "maxLength":
		return length <= ruleNumber(rule, 0)
	case "length":
		return length >= ruleNumber(rule, 0) && length <= ruleNumber(rule, 1)
	default:
		return false
	}
}

func portablePhoneValid(text string) bool {
	for _, c := range text {
		if !portablePhoneRune(c) {
			return false
		}
	}
	return true
}

func portablePhoneRune(c rune) bool {
	if c >= '0' && c <= '9' {
		return true
	}
	return jsSpace(c) || strings.ContainsRune("()+-", c)
}

func portableURLValid(text string) bool {
	if text == "" {
		return true
	}
	start := portableURLSchemeLength(strings.ToLower(text))
	if start == 0 || len(text) <= start {
		return false
	}
	return !strings.ContainsRune("\n\r\u2028\u2029", []rune(text[start:])[0])
}

func portableURLSchemeLength(lower string) int {
	switch {
	case strings.HasPrefix(lower, "http://"):
		return 7
	case strings.HasPrefix(lower, "https://"):
		return 8
	default:
		return 0
	}
}

func portableEmailValid(text string) bool {
	if text == "" {
		return true
	}
	if strings.ContainsFunc(text, jsSpace) {
		return false
	}
	parts := strings.Split(text, "@")
	if len(parts) != 2 || parts[0] == "" {
		return false
	}
	domain := parts[1]
	return len(domain) >= 3 && strings.Contains(domain[1:len(domain)-1], ".")
}

func portableNumericValid(rule RuleDescriptor, value reflect.Value) bool {
	number, ok := portableNumber(value)
	if !ok {
		return false
	}
	threshold := ruleNumber(rule, 0)
	switch rule.Name {
	case "greaterThan":
		return number > threshold
	case "greaterThanOrEqual":
		return number >= threshold
	case "lessThan":
		return number < threshold
	case "lessThanOrEqual":
		return number <= threshold
	default:
		return false
	}
}

func portableNumber(value reflect.Value) (float64, bool) {
	switch value.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(value.Int()), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return float64(value.Uint()), true
	case reflect.Float32, reflect.Float64:
		return value.Float(), true
	default:
		return 0, false
	}
}

func ruleNumber(rule RuleDescriptor, index int) float64 {
	value, _ := strconv.ParseFloat(string(rule.Arguments[index]), 64)
	return value
}

func jsSpace(c rune) bool {
	return strings.ContainsRune("\t\n\v\f\r \u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff", c)
}
