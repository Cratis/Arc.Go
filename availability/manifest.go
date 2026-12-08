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
	for name, present := range map[string]bool{"audiences": raw.Audiences != nil, "blocks": raw.Blocks != nil, "conditions": raw.Conditions != nil,
		"contextValues": raw.ContextValues != nil, "scopes": raw.Scopes != nil, "parts": raw.Parts != nil, "suspendable": raw.Suspendable != nil} {
		if !present {
			return nil, fmt.Errorf("%w: the manifest has no %s", ErrManifest, name)
		}
	}
	manifest := &Manifest{Origin: *raw.Origin, Blocks: map[string]Expression{}}
	for _, block := range raw.Blocks {
		gate, err := decodeExpression(block.Gate)
		if err != nil {
			return nil, err
		}
		manifest.Blocks[block.Name] = gate
	}
	for _, entry := range raw.Parts {
		part := Part{Name: entry.Name, Kind: Kind(entry.Kind), Module: entry.Module, Feature: entry.Feature, Slice: entry.Slice}
		for _, gate := range entry.Gates {
			expression, err := decodeExpression(gate)
			if err != nil {
				return nil, err
			}
			part.Gates = append(part.Gates, expression)
		}
		manifest.Parts = append(manifest.Parts, part)
	}
	return manifest, nil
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
		condition, err := decodeCondition(raw.Condition)
		if err != nil {
			return nil, err
		}
		return When{Condition: condition}, nil
	case "all", "any":
		items := make([]Expression, len(raw.Items))
		for i, item := range raw.Items {
			expression, err := decodeExpression(item)
			if err != nil {
				return nil, err
			}
			items[i] = expression
		}
		if raw.Kind == "all" {
			return All{Items: items}, nil
		}
		return Any{Items: items}, nil
	default:
		return nil, fmt.Errorf("%w: unknown gate '%s'", ErrManifest, raw.Kind)
	}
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
		operator := Operator(raw.Operator)
		switch operator {
		case Equal, NotEqual, In, NotIn, GreaterThan, GreaterThanOrEqual, LessThan, LessThanOrEqual, IsTrue:
		default:
			return nil, fmt.Errorf("%w: unknown operator '%s'", ErrManifest, raw.Operator)
		}
		operands := make([]any, len(raw.Operands))
		for i, operand := range raw.Operands {
			value, err := decodeValue(operand)
			if err != nil {
				return nil, err
			}
			operands[i] = value
		}
		return Compare{Path: raw.Path, Operator: operator, Operands: operands}, nil
	case "named":
		return Named{Name: raw.Name}, nil
	case "all", "any":
		items := make([]Condition, len(raw.Items))
		for i, item := range raw.Items {
			condition, err := decodeCondition(item)
			if err != nil {
				return nil, err
			}
			items[i] = condition
		}
		if raw.Kind == "all" {
			return AllOf{Items: items}, nil
		}
		return AnyOf{Items: items}, nil
	default:
		return nil, fmt.Errorf("%w: unknown condition '%s'", ErrManifest, raw.Kind)
	}
}

// decodeValue reads a JSON value as a plain Go value: numbers are float64, objects are maps.
func decodeValue(data []byte) (any, error) {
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
		ambient := map[string]any{"tenant": mc.Tenant, "identity": map[string]any{"user": mc.User, "isSystem": false}}
		for key, value := range mc.Values {
			if _, reserved := ambient[key]; !reserved {
				ambient[key] = value
			}
		}
		if mc.Arguments != nil {
			ambient["arguments"] = mc.Arguments
		}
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
