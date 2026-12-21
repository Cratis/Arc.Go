// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package queries

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// ReadQUERY accepts exactly one object envelope. Known object members and argument
// names reject case-insensitive duplicates; unknown envelope members are permissive.
// Paging integer tokens must fit int32; only positive size enables paging.
func ReadQUERY(body []byte) (Request, error) {
	envelope, err := readObject(body, "arguments", "paging", "sorting")
	if err != nil {
		return Request{}, malformedQuery(err)
	}
	raw, err := readQueryArguments(envelope["arguments"])
	if err != nil {
		return Request{}, malformedQuery(err)
	}
	paging, err := readQueryPaging(envelope["paging"])
	if err != nil {
		return Request{}, malformedQuery(err)
	}
	sorting, err := readQuerySorting(envelope["sorting"])
	if err != nil {
		return Request{}, err
	}
	a, err := NewArguments(raw)
	if err != nil {
		return Request{}, malformedQuery(err)
	}
	a.source = queryInput
	return NewRequest(a, Parameters{Paging: paging, Sorting: sorting}), nil
}

func malformedQuery(cause error) *ReadError {
	return &ReadError{Malformed: true, Cause: cause}
}

func readQueryArguments(body json.RawMessage) (map[string]any, error) {
	raw := map[string]any{}
	if !hasQueryValue(body) {
		return raw, nil
	}
	entries, err := readNamedObject(body, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range entries {
		raw[k] = v
	}
	return raw, nil
}

func readQueryPaging(body json.RawMessage) (Paging, error) {
	if !hasQueryValue(body) {
		return Paging{}, nil
	}
	fields, err := readObject(body, "page", "pagesize")
	if err != nil {
		return Paging{}, err
	}
	page, err := readPagingInteger(fields["page"])
	if err != nil {
		return Paging{}, err
	}
	size, err := readPagingInteger(fields["pagesize"])
	if err != nil {
		return Paging{}, err
	}
	if size <= 0 {
		return Paging{}, nil
	}
	return Paging{Page: PageNumber(page), Size: PageSize(size), IsPaged: true}, nil
}

func readPagingInteger(node json.RawMessage) (int32, error) {
	var value int32
	if node == nil {
		return value, nil
	}
	if err := json.Unmarshal(node, &value); err != nil {
		return 0, err
	}
	if isQueryNull(node) {
		return 0, ErrMalformedRequest
	}
	return value, nil
}

func readQuerySorting(body json.RawMessage) (Sorting, error) {
	if !hasQueryValue(body) {
		return Sorting{}, nil
	}
	fields, err := readObject(body, "field", "direction")
	if err != nil {
		return Sorting{}, malformedQuery(err)
	}
	var field string
	if node := fields["field"]; node != nil {
		if err := json.Unmarshal(node, &field); err != nil {
			return Sorting{}, malformedQuery(err)
		}
	}
	if field == "" {
		return Sorting{}, nil
	}
	direction, err := readQuerySortDirection(fields["direction"])
	if err != nil {
		return Sorting{}, err
	}
	return Sorting{Field: SortField(field), Direction: direction}, nil
}

func readQuerySortDirection(node json.RawMessage) (SortDirection, error) {
	direction := "ascending"
	if hasQueryValue(node) {
		if err := json.Unmarshal(node, &direction); err != nil {
			return 0, malformedQuery(err)
		}
	}
	d, err := ParseSortDirection(direction)
	if err != nil {
		return 0, &ReadError{Cause: &SortingError{Field: "sorting.direction", Cause: err}}
	}
	return d, nil
}

func hasQueryValue(node json.RawMessage) bool {
	return node != nil && !isQueryNull(node)
}

func isQueryNull(node json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(node), []byte("null"))
}

func readObject(body []byte, names ...string) (map[string]json.RawMessage, error) {
	declared := make(map[string]bool, len(names))
	for _, name := range names {
		declared[name] = true
	}
	entries, err := readNamedObject(body, declared)
	if err != nil {
		return nil, err
	}
	folded := map[string]json.RawMessage{}
	for k, v := range entries {
		folded[strings.ToLower(k)] = v
	}
	return folded, nil
}
func readNamedObject(body []byte, declared map[string]bool) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	if token != json.Delim('{') {
		return nil, ErrMalformedRequest
	}
	entries, err := readNamedEntries(decoder, declared)
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.Join(ErrMalformedRequest, err)
	}
	return entries, nil
}

func readNamedEntries(decoder *json.Decoder, declared map[string]bool) (map[string]json.RawMessage, error) {
	entries := map[string]json.RawMessage{}
	seen := map[string]bool{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		name, ok := token.(string)
		if !ok {
			return nil, ErrMalformedRequest
		}
		key := strings.ToLower(name)
		if seen[key] && requiresUniqueName(declared, key) {
			return nil, ErrMalformedRequest
		}
		seen[key] = true
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return nil, err
		}
		entries[name] = raw
	}
	return entries, nil
}

func requiresUniqueName(declared map[string]bool, key string) bool {
	return declared == nil || declared[key]
}
