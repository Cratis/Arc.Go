// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package queries

import (
	"bytes"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"github.com/cratis/arc.go/identity"
	"github.com/cratis/arc.go/internal/modelshape"
	"github.com/cratis/arc.go/metadata"
	"github.com/cratis/arc.go/serialization"
	"github.com/cratis/arc.go/validation"
	fconcepts "github.com/cratis/fundamentals.go/concepts"
)

// Parameter describes a caller input, never a service parameter.
type Parameter struct {
	Name       string
	Type       reflect.Type
	Required   bool
	HasDefault bool
}

// ArgumentOptions defines explicit presence, default and custom conversion rules.
// DecodeText/DecodeJSON run only during binding, not Build. Defaults are typed values.
type ArgumentOptions[T any] struct {
	Required         bool
	Default          serialization.Optional[T]
	PreservePresence bool
	DecodeText       func(string) (T, error)
	DecodeJSON       func([]byte) (T, error)
}

// Argument is an immutable typed binding. Zero is invalid.
type Argument[A any] struct {
	parameter    Parameter
	preserve     bool
	hasDefault   bool
	defaultValue reflect.Value
	decode       func(any, provenance) (reflect.Value, error)
	set          func(*A, reflect.Value)
	explicit     bool
	err          error
}

// BindArgument supplies custom/generated binding; names replace matching compiled fields.
// JSON-node collections require this explicit escape hatch and DecodeJSON.
func BindArgument[A, T any](name string, set func(*A, T), o ArgumentOptions[T]) Argument[A] {
	t := reflect.TypeFor[T]()
	a := Argument[A]{parameter: Parameter{Name: name, Type: t, Required: o.Required, HasDefault: o.Default.IsPresent()}, preserve: o.PreservePresence, hasDefault: o.Default.IsPresent(), explicit: true}
	if set == nil || !validArgumentDeclaration(name, o.Required, a.hasDefault) {
		a.err = ErrInvalidArguments
		return a
	}
	if a.hasDefault {
		v, present := o.Default.Value()
		if !present {
			a.err = ErrInvalidArguments
			return a
		}
		a.defaultValue = reflect.ValueOf(&v).Elem()
	}
	if o.DecodeText == nil && o.DecodeJSON == nil {
		a.err = validateInputType(t, false)
	}
	a.decode = func(raw any, source provenance) (reflect.Value, error) {
		return decodeArgument(raw, source, t, o)
	}
	a.set = func(target *A, v reflect.Value) { set(target, v.Interface().(T)) }
	return a
}

func validArgumentDeclaration(name string, required, hasDefault bool) bool {
	return validArgumentName(name) && (!required || !hasDefault)
}

func validArgumentName(name string) bool { return name != "" && !reserved(name) }

func decodeArgument[T any](raw any, source provenance, t reflect.Type, o ArgumentOptions[T]) (reflect.Value, error) {
	if source == getInput && isJSONNodeCollection(t) {
		return reflect.Value{}, ErrInvalidArguments
	}
	if value, handled, err := decodeArgumentText(raw, o.DecodeText); handled {
		return value, err
	}
	if o.DecodeJSON != nil {
		data, err := rawJSON(raw)
		if err != nil {
			return reflect.Value{}, err
		}
		v, err := o.DecodeJSON(data)
		return reflect.ValueOf(&v).Elem(), err
	}
	return convertRaw(raw, t, source, false)
}

func isJSONNodeCollection(t reflect.Type) bool {
	return isCollectionType(t) && t.Elem() == reflect.TypeFor[json.RawMessage]()
}

func decodeArgumentText[T any](raw any, decode func(string) (T, error)) (reflect.Value, bool, error) {
	if decode == nil {
		return reflect.Value{}, false, nil
	}
	text, ok := rawText(raw)
	if !ok {
		return reflect.Value{}, false, nil
	}
	v, err := decode(text)
	return reflect.ValueOf(&v).Elem(), true, err
}

func compileArguments[A any](explicit []Argument[A]) ([]Argument[A], []Parameter, []callerIdentityField, error) {
	t := reflect.TypeFor[A]()
	fields, err := argumentModelFields(t)
	if err != nil {
		return nil, nil, nil, err
	}
	explicitNames := make([]string, len(explicit))
	for i, a := range explicit {
		explicitNames[i] = a.parameter.Name
	}
	callers, err := compileCallerIdentity(t, fields, explicitNames)
	if err != nil {
		return nil, nil, nil, err
	}
	callerKeys := map[string]bool{}
	for _, f := range callers {
		callerKeys[strings.ToLower(f.wire)] = true
	}
	overrides, err := argumentOverrides(explicit)
	if err != nil {
		return nil, nil, nil, err
	}
	bindings, err := compileFieldArguments(fields, overrides, callerKeys)
	if err != nil {
		return nil, nil, nil, err
	}
	// Preserve explicit declaration order for additional setter-only arguments.
	for _, a := range explicit {
		if _, ok := overrides[strings.ToLower(a.parameter.Name)]; ok {
			bindings = append(bindings, a)
		}
	}
	parameters := make([]Parameter, len(bindings))
	for i, a := range bindings {
		parameters[i] = a.parameter
	}
	return bindings, parameters, callers, nil
}

func argumentModelFields(t reflect.Type) ([]modelshape.Field, error) {
	if t.Kind() != reflect.Struct || t.Name() == "" {
		return nil, ErrInvalidArguments
	}
	if err := serialization.ValidateType(t); err != nil {
		return nil, err
	}
	return modelshape.Fields(t)
}

func argumentOverrides[A any](explicit []Argument[A]) (map[string]Argument[A], error) {
	overrides := map[string]Argument[A]{}
	for _, a := range explicit {
		key := strings.ToLower(a.parameter.Name)
		if a.err != nil {
			return nil, a.err
		}
		if a.set == nil || !validArgumentName(key) {
			return nil, ErrInvalidArguments
		}
		if _, ok := overrides[key]; ok {
			return nil, ErrDuplicate
		}
		overrides[key] = a
	}
	return overrides, nil
}

func compileFieldArguments[A any](fields []modelshape.Field, overrides map[string]Argument[A], callerKeys map[string]bool) ([]Argument[A], error) {
	var bindings []Argument[A]
	seen := map[string]bool{}
	for _, field := range fields {
		if _, err := validation.ParseTags(field.Tag.Get("validate")); err != nil {
			return nil, err
		}
		key := strings.ToLower(field.Name)
		if callerKeys[key] {
			continue
		}
		if seen[key] || reserved(key) {
			return nil, ErrInvalidArguments
		}
		seen[key] = true
		if a, ok := overrides[key]; ok {
			bindings = append(bindings, a)
			delete(overrides, key)
			continue
		}
		a, err := compileFieldArgument[A](field)
		if err != nil {
			return nil, err
		}
		bindings = append(bindings, a)
	}
	return bindings, nil
}

func compileFieldArgument[A any](field modelshape.Field) (Argument[A], error) {
	if err := validateInputType(field.Type, false); err != nil {
		return Argument[A]{}, fmt.Errorf("argument %s: %w", field.Name, err)
	}
	tags, err := metadata.ParseQueryTags(field.Tag.Get("query"))
	if err != nil {
		return Argument[A]{}, err
	}
	a := Argument[A]{parameter: Parameter{Name: field.Name, Type: field.Type, Required: tags.Required, HasDefault: tags.HasDefault}, preserve: tags.PreservePresence, hasDefault: tags.HasDefault}
	if tags.HasDefault {
		a.defaultValue, err = convertRaw(tags.Default, field.Type, directInput, false)
		if err != nil {
			return Argument[A]{}, err
		}
	}
	a.decode = func(raw any, source provenance) (reflect.Value, error) {
		return convertRaw(raw, field.Type, source, false)
	}
	index := append([]int(nil), field.Index...)
	a.set = func(target *A, value reflect.Value) {
		setArgumentField(reflect.ValueOf(target).Elem(), index, value)
	}
	return a, nil
}

func setArgumentField(target reflect.Value, index []int, value reflect.Value) {
	for _, i := range index {
		if target.Kind() == reflect.Pointer {
			if target.IsNil() {
				target.Set(reflect.New(target.Type().Elem()))
			}
			target = target.Elem()
		}
		target = target.Field(i)
	}
	target.Set(value)
}

func bindArguments[A any](request Request, bindings []Argument[A], callers []callerIdentityField, principal identity.Principal, localized bool) (any, error) {
	if request.hasTyped {
		return typedArguments[A](request, callers, principal)
	}
	var target A
	var failures []error
	for _, a := range bindings {
		if err := a.bind(&target, request.arguments); err != nil {
			failures = append(failures, argumentFailure(err, localized))
		}
	}
	if len(failures) > 0 {
		return nil, errors.Join(failures...)
	}
	// The claim is injected after every setter, so no alias or custom binding can override it.
	if err := fillCallerIdentity(&target, callers, principal); err != nil {
		return nil, err
	}
	return target, nil
}

func typedArguments[A any](request Request, callers []callerIdentityField, principal identity.Principal) (any, error) {
	value, ok := request.typed.(A)
	if !ok {
		return nil, ErrInvalidArguments
	}
	err := fillCallerIdentity(&value, callers, principal)
	return value, err
}

func (a Argument[A]) bind(target *A, inputs Arguments) *ArgumentError {
	raw, present := inputs.Get(a.parameter.Name)
	if !a.hasInput(raw, present, inputs.source) {
		return a.bindOmitted(target)
	}
	value, err := a.decode(raw, inputs.source)
	if err != nil {
		return &ArgumentError{Name: a.parameter.Name, Type: a.parameter.Type, Cause: err}
	}
	if a.parameter.Required && nullRaw(raw) {
		return &ArgumentError{Name: a.parameter.Name, Type: a.parameter.Type, Missing: true}
	}
	a.set(target, value)
	return nil
}

func (a Argument[A]) hasInput(raw any, present bool, source provenance) bool {
	if !present {
		return false
	}
	if a.preserve || !omittedRaw(raw, source) {
		return true
	}
	return source == directInput && representsEmptyString(a.parameter.Type)
}

func (a Argument[A]) bindOmitted(target *A) *ArgumentError {
	if !a.hasDefault {
		if a.parameter.Required {
			return &ArgumentError{Name: a.parameter.Name, Type: a.parameter.Type, Missing: true}
		}
		return nil
	}
	data, err := serialization.Marshal(a.defaultValue.Interface())
	value := reflect.New(a.parameter.Type)
	if err == nil {
		err = serialization.Unmarshal(data, value.Interface())
	}
	if err != nil {
		return &ArgumentError{Name: a.parameter.Name, Type: a.parameter.Type, Cause: err}
	}
	a.set(target, value.Elem())
	return nil
}

func nullRaw(raw any) bool {
	if raw == nil {
		return true
	}
	if b, ok := raw.(json.RawMessage); ok {
		return bytes.Equal(bytes.TrimSpace(b), []byte("null"))
	}
	return false
}
func omittedRaw(raw any, source provenance) bool {
	if nullRaw(raw) {
		return true
	}
	if text, ok := raw.(string); ok {
		return text == ""
	}
	if values, ok := raw.([]string); ok {
		return strings.Join(values, ",") == ""
	}
	if source == queryInput {
		if b, ok := raw.(json.RawMessage); ok {
			var text string
			if json.Unmarshal(b, &text) == nil {
				return text == ""
			}
		}
	}
	return false
}
func representsEmptyString(t reflect.Type) bool {
	if base, ok := optionalElement(t); ok {
		return representsEmptyString(base)
	}
	if t.Kind() == reflect.Pointer {
		return representsEmptyString(t.Elem())
	}
	if base, recognized, err := fconcepts.Underlying(t); err == nil && recognized {
		return base.Type.Kind() == reflect.String
	}
	return t.Kind() == reflect.String
}

func optionalElement(t reflect.Type) (reflect.Type, bool) {
	// Inspect only framework Optional's type metadata, never its private value.
	if t.PkgPath() == "github.com/cratis/arc.go/serialization" && strings.HasPrefix(t.Name(), "Optional[") {
		return t.Field(0).Type, true
	}
	return nil, false
}
func validateInputType(t reflect.Type, collection bool) error {
	if base, ok := optionalElement(t); ok {
		return validateInputType(base, collection)
	}
	if _, recognized, err := fconcepts.Underlying(t); err != nil {
		return err
	} else if recognized {
		return nil
	}
	if t.Kind() == reflect.Pointer {
		return validateInputType(t.Elem(), collection)
	}
	if t == reflect.TypeFor[json.RawMessage]() {
		return ErrInvalidArguments
	}
	if reflect.PointerTo(t).Implements(reflect.TypeFor[encoding.TextUnmarshaler]()) {
		return nil
	}
	return validateInputKind(t, collection)
}

func validateInputKind(t reflect.Type, collection bool) error {
	switch t.Kind() {
	case reflect.String, reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		return nil
	case reflect.Slice, reflect.Array:
		if !collection {
			return validateInputType(t.Elem(), true)
		}
	}
	return ErrInvalidArguments
}

func isCollectionType(t reflect.Type) bool {
	return t.Kind() == reflect.Slice || t.Kind() == reflect.Array
}

func rawText(raw any) (string, bool) {
	switch v := raw.(type) {
	case string:
		return v, true
	case json.RawMessage:
		return jsonScalarText(v)
	}
	return "", false
}

func jsonScalarText(raw json.RawMessage) (string, bool) {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text, true
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "", false
	}
	switch trimmed[0] {
	case '{', '[':
		return "", false
	}
	if text := string(trimmed); text != "null" {
		return text, true
	}
	return "", false
}

func rawJSON(raw any) ([]byte, error) {
	if b, ok := raw.(json.RawMessage); ok {
		return b, nil
	}
	return serialization.Marshal(raw)
}

func convertRaw(raw any, t reflect.Type, source provenance, collection bool) (reflect.Value, error) {
	if nullRaw(raw) {
		return convertNull(t)
	}
	if base, ok := optionalElement(t); ok {
		value, err := convertRaw(raw, base, source, collection)
		if err != nil {
			return reflect.Value{}, err
		}
		return wrapOptional(t, value)
	}
	if t.Kind() == reflect.Pointer {
		return convertPointer(raw, t, source, collection)
	}
	if source == directInput && reflect.TypeOf(raw) == t {
		return reflect.ValueOf(raw), nil
	}
	return convertTextOrCollection(raw, t, source, collection)
}

func convertNull(t reflect.Type) (reflect.Value, error) {
	if t.Kind() == reflect.Pointer {
		return reflect.Zero(t), nil
	}
	if _, ok := optionalElement(t); ok {
		return unmarshalOptional(t, []byte("null"))
	}
	return reflect.Value{}, ErrInvalidArguments
}

func wrapOptional(t reflect.Type, value reflect.Value) (reflect.Value, error) {
	data, err := serialization.Marshal(value.Interface())
	if err != nil {
		return reflect.Value{}, err
	}
	return unmarshalOptional(t, data)
}

func unmarshalOptional(t reflect.Type, data []byte) (reflect.Value, error) {
	v := reflect.New(t)
	err := serialization.Unmarshal(data, v.Interface())
	return v.Elem(), err
}

func convertPointer(raw any, t reflect.Type, source provenance, collection bool) (reflect.Value, error) {
	value, err := convertRaw(raw, t.Elem(), source, collection)
	if err != nil {
		return reflect.Value{}, err
	}
	v := reflect.New(t.Elem())
	v.Elem().Set(value)
	return v, nil
}

func convertTextOrCollection(raw any, t reflect.Type, source provenance, collection bool) (reflect.Value, error) {
	codecRaw := raw
	if values, ok := raw.([]string); ok {
		codecRaw = strings.Join(values, ",")
	}
	text, hasText := rawText(codecRaw)
	// Scalar codecs (notably UUID's array representation) take precedence over collections.
	if hasText {
		if value, handled, err := unmarshalTextArgument(t, text); handled {
			return value, err
		}
	}
	if isCollectionType(t) {
		return convertCollection(raw, t, source, collection)
	}
	if !hasText {
		return reflect.Value{}, ErrInvalidArguments
	}
	return convertScalar(t, text)
}

func unmarshalTextArgument(t reflect.Type, text string) (reflect.Value, bool, error) {
	v := reflect.New(t)
	unmarshaler, ok := v.Interface().(encoding.TextUnmarshaler)
	if !ok {
		return reflect.Value{}, false, nil
	}
	err := unmarshaler.UnmarshalText([]byte(text))
	return v.Elem(), true, err
}

func convertCollection(raw any, t reflect.Type, source provenance, collection bool) (reflect.Value, error) {
	if collection {
		return reflect.Value{}, ErrInvalidArguments
	}
	elements, err := collectionElements(raw)
	if err != nil {
		return reflect.Value{}, err
	}
	v, err := allocateCollection(t, len(elements))
	if err != nil {
		return reflect.Value{}, err
	}
	for i, element := range elements {
		value, err := convertRaw(element, t.Elem(), source, true)
		if err != nil {
			return reflect.Value{}, err
		}
		v.Index(i).Set(value)
	}
	return v, nil
}

func allocateCollection(t reflect.Type, length int) (reflect.Value, error) {
	if t.Kind() != reflect.Array {
		return reflect.MakeSlice(t, length, length), nil
	}
	if length != t.Len() {
		return reflect.Value{}, ErrInvalidArguments
	}
	return reflect.New(t).Elem(), nil
}

func collectionElements(raw any) ([]any, error) {
	if b, ok := raw.(json.RawMessage); ok && isJSONArray(b) {
		return jsonArrayElements(b)
	}
	texts, err := collectionTexts(raw)
	if err != nil {
		return nil, err
	}
	var elements []any
	for _, text := range texts {
		for _, part := range strings.Split(text, ",") {
			elements = append(elements, strings.TrimSpace(part))
		}
	}
	return elements, nil
}

func isJSONArray(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && trimmed[0] == '['
}

func jsonArrayElements(raw json.RawMessage) ([]any, error) {
	var nodes []json.RawMessage
	if err := json.Unmarshal(raw, &nodes); err != nil {
		return nil, err
	}
	var elements []any
	for _, node := range nodes {
		elements = append(elements, node)
	}
	return elements, nil
}

func collectionTexts(raw any) ([]string, error) {
	switch v := raw.(type) {
	case []string:
		return v, nil
	case string:
		return []string{v}, nil
	case json.RawMessage:
		var text string
		if err := json.Unmarshal(v, &text); err != nil {
			return nil, err
		}
		return []string{text}, nil
	default:
		return nil, ErrInvalidArguments
	}
}

func convertScalar(t reflect.Type, text string) (reflect.Value, error) {
	value := reflect.New(t).Elem()
	var err error
	switch t.Kind() {
	case reflect.String:
		value.SetString(text)
	case reflect.Bool:
		err = setBoolArgument(value, text)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		x, parseErr := strconv.ParseInt(text, 10, t.Bits())
		value.SetInt(x)
		err = parseErr
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		x, parseErr := strconv.ParseUint(text, 10, t.Bits())
		value.SetUint(x)
		err = parseErr
	case reflect.Float32, reflect.Float64:
		x, parseErr := strconv.ParseFloat(text, t.Bits())
		value.SetFloat(x)
		err = parseErr
	default:
		err = ErrInvalidArguments
	}
	return value, err
}

func setBoolArgument(value reflect.Value, text string) error {
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "true":
		value.SetBool(true)
	case "false":
		value.SetBool(false)
	default:
		return &strconv.NumError{Func: "ParseBool", Num: text, Err: strconv.ErrSyntax}
	}
	return nil
}
