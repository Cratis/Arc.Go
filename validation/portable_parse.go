// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package validation

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
)

type portableRuleShape struct {
	arguments int
	kind      string
	category  string
}

func shapeOfPortableRule(name string) (portableRuleShape, bool) {
	switch name {
	case "notNull", "notEmpty":
		return portableRuleShape{}, true
	case "minLength", "maxLength":
		return portableRuleShape{arguments: 1, kind: "string", category: "string"}, true
	case "length":
		return portableRuleShape{arguments: 2, kind: "string", category: "string"}, true
	case "greaterThan", "greaterThanOrEqual", "lessThan", "lessThanOrEqual":
		return portableRuleShape{arguments: 1, kind: "number", category: "numeric"}, true
	case "emailAddress", "phone", "url":
		return portableRuleShape{kind: "string", category: "format"}, true
	case "matches":
		return portableRuleShape{arguments: 1, kind: "string", category: "regex"}, true
	default:
		return portableRuleShape{}, false
	}
}

func preparePortableRule(rule *RuleDescriptor, property, kind string) error {
	if rule.Property != "" && rule.Property != property {
		return fmt.Errorf("%w: rule property mismatch", ErrInvalidRegistration)
	}
	rule.Property = property
	if rule.Source == "" {
		rule.Source = "explicit"
	}
	if !hasStaticPortableContract(*rule) {
		return fmt.Errorf("%w: rule %s requires a static portable contract and message", ErrInvalidRegistration, rule.Name)
	}
	if err := checkPortableRuleShape(*rule, kind); err != nil {
		return err
	}
	return checkPortableArguments(*rule)
}

func hasStaticPortableContract(rule RuleDescriptor) bool {
	if rule.ServerOnly || rule.Message == "" {
		return false
	}
	return rule.Severity == nil || validSeverity(*rule.Severity)
}

func checkPortableRuleShape(rule RuleDescriptor, kind string) error {
	shape, ok := shapeOfPortableRule(rule.Name)
	if !ok {
		return fmt.Errorf("%w: unsupported portable rule %q", ErrInvalidRegistration, rule.Name)
	}
	if shape.kind != "" && shape.kind != kind {
		return fmt.Errorf("%w: %s rule on %s", ErrInvalidRegistration, shape.category, kind)
	}
	if len(rule.Arguments) != shape.arguments {
		return fmt.Errorf("%w: %s requires %d arguments", ErrInvalidRegistration, rule.Name, shape.arguments)
	}
	return nil
}

func checkPortableArguments(rule RuleDescriptor) error {
	for _, argument := range rule.Arguments {
		if err := checkPortableArgument(rule.Name, argument); err != nil {
			return err
		}
	}
	if rule.Name == "length" && ruleNumber(rule, 0) > ruleNumber(rule, 1) {
		return fmt.Errorf("%w: inverted length range", ErrInvalidRegistration)
	}
	return nil
}

func checkPortableArgument(name string, argument json.RawMessage) error {
	if name == "matches" {
		return checkPortablePattern(argument)
	}
	number, ok := decodePortableNumber(argument)
	if !ok {
		return fmt.Errorf("%w: argument requires a safe finite number", ErrInvalidRegistration)
	}
	switch name {
	case "minLength", "maxLength", "length":
		if number < 0 || number != math.Trunc(number) {
			return fmt.Errorf("%w: length requires a nonnegative integer", ErrInvalidRegistration)
		}
	}
	return nil
}

func decodePortableNumber(argument json.RawMessage) (float64, bool) {
	var number float64
	if bytes.Equal(argument, []byte("null")) || json.Unmarshal(argument, &number) != nil {
		return 0, false
	}
	return number, safePortableNumber(number)
}

func safePortableNumber(number float64) bool {
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return false
	}
	return math.Abs(number) <= 9007199254740991
}

func checkPortablePattern(argument json.RawMessage) error {
	var pattern string
	if json.Unmarshal(argument, &pattern) != nil || !portablePatternSubset(pattern) {
		return fmt.Errorf("%w: regex requires the portable ASCII literal/class/quantifier subset", ErrInvalidRegistration)
	}
	if _, err := regexp.Compile(pattern); err != nil {
		return fmt.Errorf("%w: invalid regex", ErrInvalidRegistration)
	}
	return nil
}

func portablePatternSubset(pattern string) bool {
	if pattern == "" || strings.ContainsAny(pattern, "\\^$().|\n\r:") {
		return false
	}
	return !strings.Contains(pattern, "[[") && ascii(pattern)
}

func ascii(text string) bool {
	for _, c := range text {
		if c > 127 {
			return false
		}
	}
	return true
}
