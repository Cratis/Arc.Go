// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"context"
	"fmt"
)

// publishArtifacts publishes module-relative OpenAPI/Screenplay files without
// TypeScript output. The manifest lives in the module root; Go adapters keep
// their existing marker-only ownership and are never part of this manifest.
func publishArtifacts(ctx context.Context, moduleRoot string, profile ApplicationProfile, graph *Graph, tags string, outputs []ownedOutput, check bool, fail func(string, string) error) error {
	for _, output := range outputs {
		if kind := outputRootKind(output.Path); kind != openAPIRoot && kind != screenplayRoot {
			return fmt.Errorf("%s: not a publishable artifact", output.Path)
		}
	}
	return outputPublication{check: check, fail: fail, outputs: outputs}.publish(ctx, moduleRoot, moduleRoot, publicationScope{profile.Name, graph, tags})
}

func (p outputPublication) includesScope(layout outputLayout, next ownedManifest) (bool, error) {
	if p.typescript || len(p.outputs) != 0 {
		return true, nil
	}
	// An unrelated adapter-only invocation must not reconcile another
	// profile's artifacts or claim its module-root publication scope.
	return moduleManifestMatches(layout.moduleRoot, next)
}
