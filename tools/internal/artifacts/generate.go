// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"context"
	"io"
)

// Config selects the package boundary. Dir defaults to the current directory;
// Patterns defaults to ".". Tags is the standard comma-separated build-tag list.
// Check verifies output without writing. Only the selected build configuration
// is generated; use separate packages for incompatible artifact sets.
type Config struct {
	Dir        string
	Patterns   []string
	Tags       string
	Check      bool
	ConfigFile string
	// BindingsConfigFile opts into a separate versioned constructor-service plan.
	BindingsConfigFile string
	Profile            *ApplicationProfile
	TypeScriptOut      string
	// OpenAPIOut overrides the profile's openapi.out .json file. The profile
	// must still declare the openapi section and server assertions.
	OpenAPIOut string
	// ScreenplayOut overrides or enables the profile's screenplay.out .play file.
	ScreenplayOut string
	EmitGo        *bool
	// Report receives the successful supported-family inventory, if nonnil.
	Report io.Writer
}

// Generate type-checks selected main-module packages without executing user code.
// It validates all selected packages before changing output. Writes are atomic
// per file, not across packages; any write failure is returned to the caller.
// Existing owned output is overlaid during analysis, so stale adapters cannot
// prevent regeneration. Handwritten files and dependency modules are never edited.
func Generate(ctx context.Context, config Config) error {
	servicesConfig, err := loadGenerationServiceConfig(config.BindingsConfigFile)
	if err != nil {
		return err
	}
	profile, err := loadGenerationProfile(config)
	if err != nil {
		return err
	}
	sources, err := loadGenerationSources(ctx, config, profile)
	if err != nil {
		return err
	}
	services, err := planServiceBindings(sources.analyses, servicesConfig, config.Report)
	if err != nil {
		return err
	}
	if err := validateServiceImports(sources.load, sources.patterns, services); err != nil {
		return err
	}
	graph, err := buildGraph(sources.analyses, withoutArtifactOuts(profile), profile.TypeScript.Out != "")
	if err != nil {
		return err
	}
	plan, err := renderGenerationPlan(sources.analyses, profile, graph, services)
	if err != nil {
		return err
	}
	return plan.publish(ctx, config, services)
}
