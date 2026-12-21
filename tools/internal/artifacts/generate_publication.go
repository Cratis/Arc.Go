// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
)

type generationPlan struct {
	moduleRoot string
	profile    ApplicationProfile
	graph      *Graph
	adapters   []ownedOutput
	proxies    []typescriptOutput
	artifacts  []ownedOutput
}

func renderGenerationPlan(analyses []*analysis, profile ApplicationProfile, graph *Graph, services *serviceBindingsPlan) (generationPlan, error) {
	var proxies []typescriptOutput
	if profile.TypeScript.Out != "" {
		var err error
		proxies, err = renderTypeScriptQueries(graph)
		if err != nil {
			return generationPlan{}, err
		}
	}
	moduleRoot := analyses[0].pkg.Module.Dir
	artifacts, err := renderArtifacts(moduleRoot, profile, graph)
	if err != nil {
		return generationPlan{}, err
	}
	adapters, err := renderGoAdapters(analyses, services)
	if err != nil {
		return generationPlan{}, err
	}
	return generationPlan{moduleRoot: moduleRoot, profile: profile, graph: graph, adapters: adapters, proxies: proxies, artifacts: artifacts}, nil
}

func (plan generationPlan) publish(ctx context.Context, config Config, services *serviceBindingsPlan) error {
	if plan.profile.TypeScript.Out != "" {
		if err := plan.publishTypeScript(ctx, config); err != nil {
			return err
		}
	} else if err := plan.publishWithoutTypeScript(ctx, config); err != nil {
		return err
	}
	return reportServices(config.Report, services, config.Check)
}

func (plan generationPlan) publishTypeScript(ctx context.Context, config Config) error {
	outRoot := plan.profile.TypeScript.Out
	if !filepath.IsAbs(outRoot) {
		outRoot = filepath.Join(plan.moduleRoot, outRoot)
	}
	outputs := plan.typeScriptPublicationOutputs(outRoot)
	if err := publishOwned(ctx, plan.moduleRoot, outRoot, plan.profile, plan.graph, config.Tags, outputs, config.Check, nil); err != nil {
		return err
	}
	if err := plan.reportTypeScript(config.Report, config.Check); err != nil {
		return err
	}
	return reportArtifacts(config.Report, plan.artifacts, config.Check)
}

func (plan generationPlan) typeScriptPublicationOutputs(outRoot string) []ownedOutput {
	outputs := make([]ownedOutput, 0, len(plan.adapters)+len(plan.proxies))
	outputs = append(outputs, plan.adapters...)
	for _, out := range plan.proxies {
		outputs = append(outputs, ownedOutput{Path: filepath.Join(outRoot, filepath.FromSlash(out.path)), Content: out.content})
	}
	return append(outputs, plan.artifacts...)
}

func (plan generationPlan) reportTypeScript(report io.Writer, check bool) error {
	if report == nil {
		return nil
	}
	adapters := 0
	for _, out := range plan.adapters {
		if out.Content != nil {
			adapters++
		}
	}
	_, err := fmt.Fprintf(report, "arc-gen: %d Go adapters and %d TypeScript model/command/query/barrel files %s (profile %s, fingerprint %s)\n", adapters, len(plan.proxies), map[bool]string{true: "verified", false: "published"}[check], plan.profile.Name, plan.graph.Fingerprint)
	return err
}

func (plan generationPlan) publishWithoutTypeScript(ctx context.Context, config Config) error {
	if err := preflightGoAdapters(plan.adapters, config.Check); err != nil {
		return err
	}
	// Artifacts publish transactionally under their own module-root manifest,
	// after every Go adapter passed its ownership preflight and before any
	// adapter write.
	if err := plan.reconcileArtifacts(ctx, config); err != nil {
		return err
	}
	if config.Check {
		return nil
	}
	return writeGoAdapters(ctx, plan.adapters)
}

func (plan generationPlan) reconcileArtifacts(ctx context.Context, config Config) error {
	if !plan.hasArtifactsToReconcile(config) {
		return nil
	}
	if err := publishArtifacts(ctx, plan.moduleRoot, plan.profile, plan.graph, config.Tags, plan.artifacts, config.Check, nil); err != nil {
		return err
	}
	return reportArtifacts(config.Report, plan.artifacts, config.Check)
}

func (plan generationPlan) hasArtifactsToReconcile(config Config) bool {
	if len(plan.artifacts) > 0 {
		return true
	}
	// A configured profile that stopped requesting artifacts reconciles
	// only its own matching package/build scope, removing stale files.
	configured := config.ConfigFile != "" || config.Profile != nil
	return configured && moduleManifestExists(plan.moduleRoot)
}
