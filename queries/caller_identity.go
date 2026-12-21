// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package queries

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"reflect"
	"strings"

	"github.com/cratis/arc.go/identity"
	"github.com/cratis/arc.go/internal/modelshape"
	"github.com/cratis/arc.go/metadata"
)

// ErrInvalidCallerIdentity identifies a caller-identity parameter declaration the framework refuses.
var ErrInvalidCallerIdentity = errors.New("invalid caller identity parameter")

// CallerIdentityError names the refused parameter and says why.
type CallerIdentityError struct {
	Parameter string
	Reason    string
}

func (e *CallerIdentityError) Error() string {
	return fmt.Sprintf("caller identity parameter %q: %s", e.Parameter, e.Reason)
}
func (e *CallerIdentityError) Unwrap() error { return ErrInvalidCallerIdentity }

func callerIdentityFailure(parameter, format string, args ...any) error {
	return &CallerIdentityError{Parameter: parameter, Reason: fmt.Sprintf(format, args...)}
}

const (
	claimSubject           = "sub"
	claimPreferredUsername = "preferred_username"
)

// callerIdentityField is one argument field filled from the authenticated principal.
type callerIdentityField struct {
	declared, wire, part string
	index                string
	set                  func(reflect.Value, string)
}

// hostReservedKeys are request keys the host itself reads (paging, sorting, wait, tenant,
// rehearsal and culture), compared case-insensitively against declared and wire spellings.
var hostReservedKeys = []string{
	"page", "pagesize", "sortby", "sortdirection", "waitforfirstresult", "waitforfirstresulttimeout",
	"tenantid", "rehearsal", "purpose", "ui-culture", "_cratisuiculture", ".aspnetcore.culture",
}

func hostReservedKey(name string, extra []string) bool {
	key := strings.ToLower(name)
	for _, reservedKey := range hostReservedKeys {
		if key == reservedKey {
			return true
		}
	}
	for _, reservedKey := range extra {
		if reservedKey != "" && key == strings.ToLower(reservedKey) {
			return true
		}
	}
	return false
}

// RequiresCallerIdentity reports whether the query has a parameter filled from the caller.
func (r Registration) RequiresCallerIdentity() bool { return len(r.callerIdentity) > 0 }

// CallerIdentityAvailable reports whether the principal in ctx is authenticated and carries
// every identity value the query needs. A query without caller identity always reports true.
func (r Registration) CallerIdentityAvailable(ctx context.Context) bool {
	if len(r.callerIdentity) == 0 {
		return true
	}
	if ctx == nil {
		return false
	}
	principal, _ := identity.PrincipalFrom(ctx)
	return callerIdentityAvailable(r.callerIdentity, principal)
}

func callerIdentityAvailable(fields []callerIdentityField, principal identity.Principal) bool {
	for _, f := range fields {
		if _, ok := callerIdentityValue(principal, f.part); !ok {
			return false
		}
	}
	return true
}

// callerIdentityValue reads the trusted value exactly as the principal carries it: sub for id;
// preferred_username, else the principal name, for userName. The principal must be authenticated.
// Trimming only decides whether a value is blank; the value injected is never trimmed.
func callerIdentityValue(principal identity.Principal, part string) (string, bool) {
	if !principal.IsAuthenticated() {
		return "", false
	}
	var value string
	switch part {
	case metadata.CallerIdentityID:
		value, _ = principal.Claim(claimSubject)
	case metadata.CallerIdentityUserName:
		value, _ = principal.Claim(claimPreferredUsername)
		if strings.TrimSpace(value) == "" {
			value = principal.Name()
		}
	}
	return value, strings.TrimSpace(value) != ""
}

// IsCallerIdentityKey reports whether a request key names a caller-identity parameter under its
// declared or wire spelling, case-insensitively.
func (r Registration) IsCallerIdentityKey(key string) bool {
	for _, f := range r.callerIdentity {
		if strings.EqualFold(key, f.declared) || strings.EqualFold(key, f.wire) {
			return true
		}
	}
	return false
}

// StripCallerIdentityQuery removes spoofed caller-identity keys from a parsed query string.
func (r Registration) StripCallerIdentityQuery(values url.Values) {
	for key := range values {
		if r.IsCallerIdentityKey(key) {
			delete(values, key)
		}
	}
}

// StripCallerIdentityRawQuery clears caller-identity entries before their values are parsed.
// Callers must apply request size limits to the original query string first.
func (r Registration) StripCallerIdentityRawQuery(raw string) string {
	if len(r.callerIdentity) == 0 || raw == "" {
		return raw
	}
	entries := strings.Split(raw, "&")
	changed := false
	for i, entry := range entries {
		key, _, _ := strings.Cut(entry, "=")
		if decoded, err := url.QueryUnescape(key); err == nil && r.IsCallerIdentityKey(decoded) {
			// Leave the separator in place so the URL parser counts the original entries.
			entries[i] = ""
			changed = true
		}
	}
	if !changed {
		return raw
	}
	return strings.Join(entries, "&")
}

// StripCallerIdentityJSON removes spoofed caller-identity members from the object found at path
// (for example "arguments", or "request","arguments") of a JSON body before any reader validates it.
// Other members, duplicates and raw values are preserved, so existing failures are unchanged. A body
// it cannot walk is returned as it is; the reader then fails it as it always did.
func (r Registration) StripCallerIdentityJSON(body []byte, path ...string) []byte {
	if len(r.callerIdentity) == 0 || len(path) == 0 {
		return body
	}
	out, ok := stripJSONObject(body, path, r.IsCallerIdentityKey)
	if !ok {
		return body
	}
	return out
}

func stripJSONObject(raw []byte, path []string, drop func(string) bool) ([]byte, bool) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, false
	}
	var out bytes.Buffer
	out.WriteByte('{')
	first := true
	for decoder.More() {
		token, err := decoder.Token()
		key, isKey := token.(string)
		if err != nil || !isKey {
			return nil, false
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, false
		}
		if len(path) == 0 && drop(key) {
			continue
		}
		if len(path) > 0 && strings.EqualFold(key, path[0]) && len(value) > 0 && value[0] == '{' {
			inner, ok := stripJSONObject(value, path[1:], drop)
			if !ok {
				return nil, false
			}
			value = inner
		}
		encoded, err := json.Marshal(key)
		if err != nil {
			return nil, false
		}
		if !first {
			out.WriteByte(',')
		}
		first = false
		out.Write(encoded)
		out.WriteByte(':')
		out.Write(value)
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return nil, false
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, false
	}
	out.WriteByte('}')
	return out.Bytes(), true
}

// stripCallerIdentity drops every request argument named like a caller-identity parameter,
// case-insensitively, so filters, policies and the query never see a spoofed value.
func (r Registration) stripCallerIdentity(request Request) Request {
	if len(r.callerIdentity) == 0 {
		return request
	}
	drop := map[string]bool{}
	for _, f := range r.callerIdentity {
		drop[strings.ToLower(f.declared)] = true
		drop[strings.ToLower(f.wire)] = true
	}
	kept := make(map[string]any, len(request.arguments.entries))
	for name, value := range request.arguments.entries {
		if !drop[strings.ToLower(name)] {
			kept[name] = value
		}
	}
	if len(kept) == len(request.arguments.entries) {
		return request
	}
	stripped := Arguments{entries: kept, names: make(map[string]string, len(kept)), source: request.arguments.source}
	for name := range kept {
		stripped.names[strings.ToLower(name)] = name
	}
	request.arguments = stripped
	return request
}

// checkHostKeys fails a caller-identity parameter whose declared or wire name is read by the host.
func (r Registration) checkHostKeys(extra []string) error {
	for _, f := range r.callerIdentity {
		for _, name := range []string{f.declared, f.wire} {
			if hostReservedKey(name, extra) {
				return callerIdentityFailure(f.declared, "name %q collides with a request key read by the host", name)
			}
		}
	}
	return nil
}

func isCallerIdentityTag(tag string) bool { return metadata.HasCallerIdentityMarker(tag) }

// findStrayCallerIdentity walks the entire argument type, including hidden, unexported, nested,
// collection and shadowed members, and refuses any caller-identity marker that is not one of the
// accepted selected fields. It terminates by visited-type tracking, never by a depth cut-off.
func findStrayCallerIdentity(root reflect.Type, accepted map[string]bool) error {
	visited := map[reflect.Type]bool{}
	// Collections are tracked across key and value traversal: a map can name itself in its key type.
	collections := map[reflect.Type]bool{}
	var walk func(t reflect.Type, path []int, direct bool, ancestors map[reflect.Type]bool) error
	walk = func(t reflect.Type, path []int, direct bool, ancestors map[reflect.Type]bool) error {
		unwrapped := map[reflect.Type]bool{}
		for {
			// A named collection can contain itself (type Loop []Loop); stop on a repeat.
			if unwrapped[t] {
				return nil
			}
			unwrapped[t] = true
			if k := t.Kind(); k == reflect.Slice || k == reflect.Array || k == reflect.Map {
				if collections[t] {
					return nil
				}
				collections[t] = true
			}
			switch t.Kind() {
			case reflect.Pointer:
				t = t.Elem()
				continue
			case reflect.Slice, reflect.Array:
				t = t.Elem()
				direct = false
				continue
			case reflect.Map:
				if err := walk(t.Key(), nil, false, ancestors); err != nil {
					return err
				}
				t = t.Elem()
				direct = false
				continue
			}
			break
		}
		if t.Kind() != reflect.Struct {
			return nil
		}
		if direct {
			if ancestors[t] {
				return nil
			}
			ancestors = cloneTypes(ancestors)
			ancestors[t] = true
		} else {
			if visited[t] {
				return nil
			}
			visited[t] = true
		}
		for i := range t.NumField() {
			field := t.Field(i)
			if err := validateQueryStructTag(string(field.Tag)); err != nil {
				return callerIdentityFailure(field.Name, "%v", err)
			}
			index := append(append([]int(nil), path...), i)
			if isCallerIdentityTag(field.Tag.Get("query")) && (!direct || !accepted[fmt.Sprint(index)]) {
				return callerIdentityFailure(field.Name, "only a string field selected for the query arguments may carry callerIdentity=id|userName")
			}
			embedded := direct && field.Anonymous && strings.Split(field.Tag.Get("json"), ",")[0] == ""
			if err := walk(field.Type, index, embedded, ancestors); err != nil {
				return err
			}
		}
		return nil
	}
	return walk(root, nil, true, map[reflect.Type]bool{})
}

func cloneTypes(m map[reflect.Type]bool) map[reflect.Type]bool {
	c := make(map[reflect.Type]bool, len(m)+1)
	for k, v := range m {
		c[k] = v
	}
	return c
}

// declaredName returns the Go field name addressed by a selected wire field.
func declaredName(root reflect.Type, field modelshape.Field) string {
	t := root
	var name string
	for _, i := range field.Index {
		if t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		f := t.Field(i)
		name, t = f.Name, f.Type
	}
	return name
}

// ErrCallerIdentityUnavailable identifies a query invoked without the identity it requires. The
// pipeline refuses such callers earlier; this is the defence in depth at binding.
var ErrCallerIdentityUnavailable = errors.New("caller identity unavailable")

// compileCallerIdentity validates every caller-identity declaration of an argument type and
// returns the accepted fields. Anything unsupported fails registration naming the parameter.
func compileCallerIdentity(root reflect.Type, fields []modelshape.Field, explicit []string) ([]callerIdentityField, error) {
	accepted := map[string]bool{}
	var callers []callerIdentityField
	callerIndex := map[string]bool{}
	for _, field := range fields {
		query := field.Tag.Get("query")
		if !isCallerIdentityTag(query) {
			continue
		}
		declared := declaredName(root, field)
		tags, err := metadata.ParseQueryTags(query)
		if err != nil {
			return nil, callerIdentityFailure(declared, "%v", err)
		}
		if tags.CallerIdentity == "" {
			return nil, callerIdentityFailure(declared, "callerIdentity must be the option callerIdentity=%s or callerIdentity=%s", metadata.CallerIdentityID, metadata.CallerIdentityUserName)
		}
		if field.Type != reflect.TypeFor[string]() {
			return nil, callerIdentityFailure(declared, "the field type must be string, not %s", field.Type)
		}
		index := append([]int(nil), field.Index...)
		if through := pointerOnPath(root, index); through != "" {
			return nil, callerIdentityFailure(declared, "the field is reached through the pointer %s; a shared pointer would let callers overwrite each other's identity", through)
		}
		accepted[fmt.Sprint(index)] = true
		callerIndex[fmt.Sprint(index)] = true
		callers = append(callers, callerIdentityField{declared: declared, wire: field.Name, index: fmt.Sprint(index), part: tags.CallerIdentity, set: func(target reflect.Value, value string) {
			v := target
			for _, i := range index {
				if v.Kind() == reflect.Pointer {
					if v.IsNil() {
						v.Set(reflect.New(v.Type().Elem()))
					}
					v = v.Elem()
				}
				v = v.Field(i)
			}
			v.SetString(value)
		}})
	}
	if err := findStrayCallerIdentity(root, accepted); err != nil {
		return nil, err
	}
	type holder struct{ name, index string }
	taken := map[string]holder{}
	claim := func(owner callerIdentityField, name string) error {
		key := strings.ToLower(name)
		if other, ok := taken[key]; ok && other.index != owner.index {
			return callerIdentityFailure(owner.declared, "name %q is already used by %q", name, other.name)
		}
		taken[key] = holder{owner.declared, owner.index}
		return nil
	}
	for _, c := range callers {
		for _, name := range []string{c.declared, c.wire} {
			if hostReservedKey(name, nil) {
				return nil, callerIdentityFailure(c.declared, "name %q collides with a request key read by the host", name)
			}
			if err := claim(c, name); err != nil {
				return nil, err
			}
		}
	}
	for _, field := range fields {
		if callerIndex[fmt.Sprint(field.Index)] {
			continue
		}
		owner := declaredName(root, field)
		for _, name := range []string{owner, field.Name} {
			if other, ok := taken[strings.ToLower(name)]; ok {
				return nil, callerIdentityFailure(other.name, "an ordinary parameter %q has the same name", owner)
			}
		}
	}
	for _, name := range explicit {
		if other, ok := taken[strings.ToLower(name)]; ok {
			return nil, callerIdentityFailure(other.name, "an ordinary parameter %q has the same name", name)
		}
	}
	return callers, nil
}

func fillCallerIdentity[A any](target *A, callers []callerIdentityField, principal identity.Principal) error {
	value := reflect.ValueOf(target).Elem()
	for _, f := range callers {
		text, ok := callerIdentityValue(principal, f.part)
		if !ok {
			return ErrCallerIdentityUnavailable
		}
		f.set(value, text)
	}
	return nil
}

// pointerOnPath returns the name of the first pointer-typed member on the way to the last index.
func pointerOnPath(root reflect.Type, index []int) string {
	t := root
	for _, i := range index[:max(len(index)-1, 0)] {
		f := t.Field(i)
		if f.Type.Kind() == reflect.Pointer {
			return f.Name
		}
		t = f.Type
	}
	return ""
}
