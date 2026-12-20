// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

// Package modelshape inspects data fields without invoking methods or getters.
package modelshape

import (
	"fmt"
	"reflect"
	"strings"
	"unicode"
)

// MaxDepth bounds framework model traversals.
const MaxDepth = 64

// Field describes a readable JSON member. Each Fields call owns its slices.
type Field = WireField[reflect.Type]

// CamelCase preserves initialisms, matching Arc serialization.
func CamelCase(name string) string {
	runes := []rune(name)
	if len(runes) == 0 || !unicode.IsUpper(runes[0]) {
		return name
	}
	if len(runes) > 1 && unicode.IsUpper(runes[1]) {
		return name
	}
	runes[0] = unicode.ToLower(runes[0])
	return string(runes)
}

// Fields applies JSON visibility and embedded-member dominance in declaration
// order. It rejects direct duplicate names and unsupported JSON options.
func Fields(t reflect.Type) ([]Field, error) {
	return Select(t, Shape[reflect.Type]{
		Dereference: func(t reflect.Type) reflect.Type {
			if t != nil && t.Kind() == reflect.Pointer {
				return t.Elem()
			}
			return t
		},
		Members: func(t reflect.Type) ([]Member[reflect.Type], bool) {
			if t == nil || t.Kind() != reflect.Struct {
				return nil, false
			}
			members := make([]Member[reflect.Type], t.NumField())
			for i := range t.NumField() {
				field := t.Field(i)
				members[i] = Member[reflect.Type]{Name: field.Name, Type: field.Type, Tag: field.Tag, Exported: field.IsExported(), Anonymous: field.Anonymous}
			}
			return members, true
		},
	})
}

// Children returns direct exported graph nodes in declaration order. Unlike
// Fields it preserves embedded struct nodes so their validators are not skipped.
// An untagged embedded struct has an empty name: its descendants keep their
// promoted wire paths. Hidden fields and private representations are not walked.
func Children(t reflect.Type) ([]Field, error) {
	if _, err := Fields(t); err != nil {
		return nil, err
	}
	var children []Field
	for i := 0; i < t.NumField(); i++ {
		if child, ok := graphChild(t.Field(i), i); ok {
			children = append(children, child)
		}
	}
	return children, nil
}

func graphChild(field reflect.StructField, index int) (Field, bool) {
	if !field.IsExported() {
		return Field{}, false
	}
	name := strings.Split(field.Tag.Get("json"), ",")[0]
	if name == "-" {
		return Field{}, false
	}
	base := field.Type
	if base.Kind() == reflect.Pointer {
		base = base.Elem()
	}
	if name == "" && !embeddedStruct(field, base) {
		name = CamelCase(field.Name)
	}
	return Field{Index: []int{index}, Name: name, Type: field.Type, Tag: field.Tag}, true
}

func embeddedStruct(field reflect.StructField, base reflect.Type) bool {
	return field.Anonymous && base.Kind() == reflect.Struct
}

// Value reads a field without allocating nil embedded pointers.
func Value(v reflect.Value, index []int) reflect.Value {
	for _, i := range index {
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return reflect.Value{}
			}
			v = v.Elem()
		}
		v = v.Field(i)
	}
	return v
}

// Option is one name[=value] token. HasValue distinguishes an empty value.
type Option struct {
	Name, Value string
	HasValue    bool
}

// Options parses comma-separated name[=value] tokens. Backslash escapes only
// comma, equals and backslash. Whitespace is literal. Empty/duplicate names,
// empty tokens, extra unescaped equals and invalid escapes are rejected.
func Options(text string) ([]Option, error) {
	if text == "" {
		return nil, nil
	}
	parser := optionParser{seen: make(map[string]bool)}
	for _, c := range text {
		if err := parser.consume(c); err != nil {
			return nil, err
		}
	}
	if parser.escaped {
		return nil, fmt.Errorf("unfinished tag escape")
	}
	if err := parser.finish(); err != nil {
		return nil, err
	}
	return parser.options, nil
}

type optionParser struct {
	options           []Option
	seen              map[string]bool
	name, value       strings.Builder
	hasValue, escaped bool
}

func (p *optionParser) consume(c rune) error {
	if p.escaped {
		return p.consumeEscape(c)
	}
	switch c {
	case '\\':
		p.escaped = true
	case ',':
		return p.finish()
	case '=':
		if p.hasValue {
			return fmt.Errorf("unescaped equals in tag value")
		}
		p.hasValue = true
	default:
		p.writeRune(c)
	}
	return nil
}

func (p *optionParser) consumeEscape(c rune) error {
	switch c {
	case ',', '=', '\\':
		p.escaped = false
		p.writeRune(c)
		return nil
	default:
		return fmt.Errorf("invalid tag escape")
	}
}

func (p *optionParser) writeRune(c rune) {
	if p.hasValue {
		p.value.WriteRune(c)
	} else {
		p.name.WriteRune(c)
	}
}

func (p *optionParser) finish() error {
	key := p.name.String()
	if !validOptionName(key) || p.seen[key] {
		return fmt.Errorf("invalid or duplicate tag option %q", key)
	}
	p.seen[key] = true
	p.options = append(p.options, Option{Name: key, Value: p.value.String(), HasValue: p.hasValue})
	p.name.Reset()
	p.value.Reset()
	p.hasValue = false
	return nil
}

func validOptionName(name string) bool {
	return name != "" && strings.TrimSpace(name) == name
}
