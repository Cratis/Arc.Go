// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc

import (
	"context"
	"fmt"
	"slices"

	"github.com/cratis/arc.go/internal/localization"
)

// LocalizationProvider selects the source of the request UI language.
type LocalizationProvider string

const (
	// AcceptLanguage reads the HTTP Accept-Language header.
	AcceptLanguage LocalizationProvider = "AcceptLanguage"
	// QueryString reads the ui-culture query parameter.
	QueryString LocalizationProvider = "QueryString"
	// Cookie reads the .AspNetCore.Culture cookie.
	Cookie LocalizationProvider = "Cookie"
)

// LocalizationOptions configures UI language negotiation. NewBuilder copies
// the policy. It does not change the request's data or its formatting rules.
type LocalizationOptions struct {
	// Languages is a nonempty ordered list of distinct BCP 47 base tags.
	Languages []string `json:"languages"`
	// Default must be one of Languages after canonicalization.
	Default string `json:"default"`
	// Providers are tried in order. Nil means [AcceptLanguage]; an explicit
	// list must be nonempty and contain no duplicates.
	Providers []LocalizationProvider `json:"providers,omitempty"`
	// Aliases optionally map base tags to base tags without cycles.
	Aliases map[string]string `json:"aliases,omitempty"`
}

type requestLocalization struct {
	policy    *localization.Policy
	providers []LocalizationProvider
}

func newRequestLocalization(options *LocalizationOptions) (*requestLocalization, error) {
	if options == nil {
		return nil, nil
	}
	policy, err := localization.New(options.Languages, options.Default, options.Aliases)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalidOptions, err)
	}
	providers, err := requestLocalizationProviders(options.Providers)
	if err != nil {
		return nil, err
	}
	return &requestLocalization{policy: policy, providers: providers}, nil
}

func requestLocalizationProviders(configured []LocalizationProvider) ([]LocalizationProvider, error) {
	providers := slices.Clone(configured)
	if providers == nil {
		providers = []LocalizationProvider{AcceptLanguage}
	}
	if len(providers) == 0 {
		return nil, fmt.Errorf("%w: localization providers cannot be empty", ErrInvalidOptions)
	}
	for i, provider := range providers {
		if !knownLocalizationProvider(provider) || slices.Contains(providers[:i], provider) {
			return nil, fmt.Errorf("%w: unknown or duplicate localization provider %q", ErrInvalidOptions, provider)
		}
	}
	return providers, nil
}

func knownLocalizationProvider(provider LocalizationProvider) bool {
	switch provider {
	case AcceptLanguage, QueryString, Cookie:
		return true
	default:
		return false
	}
}

type uiLanguageKey struct{}

// UILanguage returns the UI tag in ctx, or the empty string when none was set.
func UILanguage(ctx context.Context) string {
	tag, _ := ctx.Value(uiLanguageKey{}).(string)
	return tag
}

// WithUILanguage derives a context with the caller's chosen UI tag, without
// negotiating or modifying the parent. For jobs, pass the recipient's supported
// tag (or an explicit application default). An empty tag clears the choice.
func WithUILanguage(ctx context.Context, tag string) context.Context {
	return context.WithValue(ctx, uiLanguageKey{}, tag)
}
