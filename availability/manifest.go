// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package availability

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// ErrManifest means a document is not a version 1 availability manifest.
var ErrManifest = errors.New("availability manifest")

// Manifest is the availability manifest file, format cratis-availability-manifest version 1,
// shared by every Arc implementation.
type Manifest struct {
	Origin string
	Blocks map[string]Expression
	Parts  []Part
}

// ManifestContext is what a manifest decision reads; everything is optional.
type ManifestContext struct {
	Tenant    string
	User      string
	Audiences []string
	Suspended []string
	Values    map[string]any
	Arguments any
}

type rawManifest struct {
	Format        string          `json:"format"`
	Version       int             `json:"version"`
	Origin        *string         `json:"origin"`
	Audiences     json.RawMessage `json:"audiences"`
	Blocks        []rawBlock      `json:"blocks"`
	Conditions    json.RawMessage `json:"conditions"`
	ContextValues json.RawMessage `json:"contextValues"`
	Scopes        json.RawMessage `json:"scopes"`
	Parts         []rawPart       `json:"parts"`
	Suspendable   json.RawMessage `json:"suspendable"`
}

type rawBlock struct {
	Name string          `json:"name"`
	Gate json.RawMessage `json:"gate"`
}

type rawPart struct {
	Name    string            `json:"name"`
	Kind    string            `json:"kind"`
	Module  string            `json:"module"`
	Feature string            `json:"feature"`
	Slice   string            `json:"slice"`
	Gates   []json.RawMessage `json:"gates"`
}

// DecodeManifest reads a manifest from JSON and checks its shape. Errors wrap [ErrManifest].
func DecodeManifest(document []byte) (*Manifest, error) {
	var raw rawManifest
	if err := json.Unmarshal(document, &raw); err != nil {
		return nil, fmt.Errorf("%w: the manifest is not JSON", ErrManifest)
	}
	if raw.Format != "cratis-availability-manifest" || raw.Version != 1 {
		return nil, fmt.Errorf("%w: this is not a version 1 availability manifest", ErrManifest)
	}
	if raw.Origin == nil {
		return nil, fmt.Errorf("%w: the manifest has no origin", ErrManifest)
	}
	if err := raw.validateRequiredFields(); err != nil {
		return nil, err
	}
	blocks, err := decodeManifestBlocks(raw.Blocks)
	if err != nil {
		return nil, err
	}
	parts, err := decodeManifestParts(raw.Parts)
	if err != nil {
		return nil, err
	}
	return &Manifest{Origin: *raw.Origin, Blocks: blocks, Parts: parts}, nil
}

func (raw rawManifest) validateRequiredFields() error {
	for name, present := range map[string]bool{"audiences": raw.Audiences != nil, "blocks": raw.Blocks != nil, "conditions": raw.Conditions != nil,
		"contextValues": raw.ContextValues != nil, "scopes": raw.Scopes != nil, "parts": raw.Parts != nil, "suspendable": raw.Suspendable != nil} {
		if !present {
			return fmt.Errorf("%w: the manifest has no %s", ErrManifest, name)
		}
	}
	return nil
}

func decodeManifestBlocks(entries []rawBlock) (map[string]Expression, error) {
	blocks := map[string]Expression{}
	for _, block := range entries {
		gate, err := decodeExpression(block.Gate)
		if err != nil {
			return nil, err
		}
		blocks[block.Name] = gate
	}
	return blocks, nil
}

func decodeManifestParts(entries []rawPart) ([]Part, error) {
	var parts []Part
	for _, entry := range entries {
		part, err := decodeManifestPart(entry)
		if err != nil {
			return nil, err
		}
		parts = append(parts, part)
	}
	return parts, nil
}

func decodeManifestPart(entry rawPart) (Part, error) {
	part := Part{Name: entry.Name, Kind: Kind(entry.Kind), Module: entry.Module, Feature: entry.Feature, Slice: entry.Slice}
	for _, gate := range entry.Gates {
		expression, err := decodeExpression(gate)
		if err != nil {
			return Part{}, err
		}
		part.Gates = append(part.Gates, expression)
	}
	return part, nil
}

type rawExpression struct {
	Kind      string            `json:"kind"`
	Audience  string            `json:"audience"`
	Block     string            `json:"block"`
	Condition json.RawMessage   `json:"condition"`
	Items     []json.RawMessage `json:"items"`
}

func decodeExpression(data json.RawMessage) (Expression, error) {
	var raw rawExpression
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("%w: a gate is not an object", ErrManifest)
	}
	switch raw.Kind {
	case "for":
		return For{Audience: raw.Audience}, nil
	case "not":
		return Not{Audience: raw.Audience}, nil
	case "with":
		return With{Block: raw.Block}, nil
	case "when":
		return decodeWhenExpression(raw.Condition)
	case "all":
		return decodeManifestGroup(raw.Items, decodeExpression, func(items []Expression) Expression { return All{Items: items} })
	case "any":
		return decodeManifestGroup(raw.Items, decodeExpression, func(items []Expression) Expression { return Any{Items: items} })
	default:
		return nil, fmt.Errorf("%w: unknown gate '%s'", ErrManifest, raw.Kind)
	}
}

func decodeWhenExpression(data json.RawMessage) (Expression, error) {
	condition, err := decodeCondition(data)
	if err != nil {
		return nil, err
	}
	return When{Condition: condition}, nil
}

type rawCondition struct {
	Kind     string            `json:"kind"`
	Path     string            `json:"path"`
	Operator string            `json:"operator"`
	Operands []json.RawMessage `json:"operands"`
	Name     string            `json:"name"`
	Items    []json.RawMessage `json:"items"`
}

func decodeCondition(data json.RawMessage) (Condition, error) {
	var raw rawCondition
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("%w: a condition is not an object", ErrManifest)
	}
	switch raw.Kind {
	case "compare":
		return decodeComparison(raw)
	case "named":
		return Named{Name: raw.Name}, nil
	case "all":
		return decodeManifestGroup(raw.Items, decodeCondition, func(items []Condition) Condition { return AllOf{Items: items} })
	case "any":
		return decodeManifestGroup(raw.Items, decodeCondition, func(items []Condition) Condition { return AnyOf{Items: items} })
	default:
		return nil, fmt.Errorf("%w: unknown condition '%s'", ErrManifest, raw.Kind)
	}
}

func decodeComparison(raw rawCondition) (Condition, error) {
	operator := Operator(raw.Operator)
	switch operator {
	case Equal, NotEqual, In, NotIn, GreaterThan, GreaterThanOrEqual, LessThan, LessThanOrEqual, IsTrue:
	default:
		return nil, fmt.Errorf("%w: unknown operator '%s'", ErrManifest, raw.Operator)
	}
	operands, err := decodeManifestItems(raw.Operands, decodeValue)
	if err != nil {
		return nil, err
	}
	return Compare{Path: raw.Path, Operator: operator, Operands: operands}, nil
}

func decodeManifestGroup[T any](data []json.RawMessage, decode func(json.RawMessage) (T, error), group func([]T) T) (T, error) {
	items, err := decodeManifestItems(data, decode)
	if err != nil {
		var zero T
		return zero, err
	}
	return group(items), nil
}

func decodeManifestItems[T any](data []json.RawMessage, decode func(json.RawMessage) (T, error)) ([]T, error) {
	items := make([]T, len(data))
	for i, raw := range data {
		item, err := decode(raw)
		if err != nil {
			return nil, err
		}
		items[i] = item
	}
	return items, nil
}

// decodeValue reads a JSON value as a plain Go value: numbers are float64, objects are maps.
func decodeValue(data json.RawMessage) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, fmt.Errorf("%w: a value is not JSON", ErrManifest)
	}
	return value, nil
}

// Decide decides the part name. A part the manifest does not list is available.
func (m *Manifest) Decide(ctx context.Context, name string, mc ManifestContext) (Decision, error) {
	for _, part := range m.Parts {
		if part.Name != name {
			continue
		}
		ambient := manifestAmbient(mc)
		held := append([]string{}, mc.Audiences...)
		return Decide(ctx, part, Environment{
			Ambient:   ambient,
			Audiences: func(context.Context) ([]string, error) { return held, nil },
			Blocks:    m.Blocks,
			Suspended: mc.Suspended,
		})
	}
	return Decision{Available: true}, nil
}

func manifestAmbient(mc ManifestContext) map[string]any {
	ambient := map[string]any{"tenant": mc.Tenant, "identity": map[string]any{"user": mc.User, "isSystem": false}}
	for key, value := range mc.Values {
		if _, reserved := ambient[key]; !reserved {
			ambient[key] = value
		}
	}
	if mc.Arguments != nil {
		ambient["arguments"] = mc.Arguments
	}
	return ambient
}
