// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package availability

import (
	"context"
	"slices"
	"strings"
)

// ModelPath is the route tooling reads to learn the declared audiences and to encode overrides.
const ModelPath = "/.cratis/availability/model"

// AudienceModel is a declared audience.
type AudienceModel struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// Model is what GET /.cratis/availability/model returns: the declared audiences, the entries
// overrides are encoded against with their version, and what the overrides of the current request
// switch, as far as the caller may.
type Model struct {
	Overrides       Overrides       `json:"overrides"`
	Audiences       []AudienceModel `json:"audiences"`
	ManifestVersion string          `json:"manifestVersion"`
	Entries         []string        `json:"entries"`
}

// Model returns the model for the caller in ctx.
func (s *Service) Model(ctx context.Context) Model {
	audiences := make([]AudienceModel, 0, len(s.options.Definition.Audiences))
	for name, description := range s.options.Definition.Audiences {
		audiences = append(audiences, AudienceModel{Name: name, Description: description})
	}
	slices.SortFunc(audiences, func(a, b AudienceModel) int { return strings.Compare(a.Name, b.Name) })
	manifest := s.OverrideManifest()
	return Model{
		Overrides:       s.CallerFrom(ctx).Layers.Overrides.normalized(),
		Audiences:       audiences,
		ManifestVersion: manifest.Version,
		Entries:         manifest.Entries,
	}
}
