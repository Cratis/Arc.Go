// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"fmt"
	"go/types"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/cratis/arc.go/metadata"
)

func (g *Graph) populateCatalog(analyses []*analysis, profile ApplicationProfile) error {
	for _, a := range analyses {
		if err := g.addPackage(a, profile); err != nil {
			return err
		}
	}
	if !g.verifyEndpoints {
		return nil
	}
	return validateGraphOverrides(g.Catalog, profile)
}

func (g *Graph) addPackage(a *analysis, profile ApplicationProfile) error {
	if err := validateGraphEnumParsers(a); err != nil {
		return err
	}
	applyGraphNamespace(a, profile)
	if g.verifyEndpoints && needsGraphNamespace(a) {
		return fmt.Errorf("%s: proxy generation requires a statically specified namespace default", a.pkg.PkgPath)
	}
	g.Packages = append(g.Packages, graphPackageDescriptor(a))
	if err := g.addPackageCommands(a, profile); err != nil {
		return err
	}
	return g.addPackageQueries(a, profile)
}

func validateGraphEnumParsers(a *analysis) error {
	for _, enum := range a.enums {
		if enum.d.parse != "int32" {
			continue
		}
		if _, err := int32EnumMembers(enum); err != nil {
			return diagnostic(a.pkg, enum.pos, "%v", err)
		}
	}
	return nil
}

func applyGraphNamespace(a *analysis, profile ApplicationProfile) {
	if namespace, ok := profile.PackageNamespaces[a.pkg.PkgPath]; ok {
		a.namespace = namespace
		a.staticNamespace = true
	} else if a.namespace == "" && profile.DefaultNamespace != nil {
		a.namespace = *profile.DefaultNamespace
		a.staticNamespace = true
	} else if a.namespace != "" {
		a.staticNamespace = true
	}
}

func needsGraphNamespace(a *analysis) bool {
	return !a.staticNamespace && len(a.commands)+len(a.models)+len(a.exports) > 0
}

func graphPackageDescriptor(a *analysis) PackageDescriptor {
	pkg := PackageDescriptor{GoPath: a.pkg.PkgPath, Namespace: a.namespace}
	for _, source := range a.pkg.GoFiles {
		if name := filepath.Base(source); name != Filename {
			pkg.Sources = append(pkg.Sources, name)
		}
	}
	sort.Strings(pkg.Sources)
	return pkg
}

func (g *Graph) addPackageCommands(a *analysis, profile ApplicationProfile) error {
	for i := range a.commands {
		if err := g.addGraphCommand(a, &a.commands[i], profile); err != nil {
			return err
		}
	}
	return nil
}

func (g *Graph) addGraphCommand(a *analysis, c *command, profile ApplicationProfile) error {
	declaration := metadata.Command{
		Type: metadata.TypeName{Namespace: a.namespace, Name: c.d.name},
		Path: c.d.path, Authorization: c.d.auth, ExcludeFromDiscovery: c.d.exclude,
		BlockOnValidationSeverity: c.d.severity,
	}
	g.Catalog.Commands = append(g.Catalog.Commands, declaration)
	identity := declaration.Type.Identity()
	descriptor := CommandDescriptor{
		Declaration: declaration, TypeKey: typeKey(c.typ),
		Source: filepath.Base(a.pkg.Fset.Position(c.pos).Filename), Roles: roles(c.d.auth),
		Excluded: excluded(profile, identity), ResponseKind: graphCommandResponseKind(c.handle.output),
	}
	if err := validateGraphCommandOverride(a, c, profile, identity); err != nil {
		return err
	}
	g.Commands = append(g.Commands, descriptor)
	c.descriptor = &g.Commands[len(g.Commands)-1]
	return nil
}

func graphCommandResponseKind(output types.Type) string {
	switch {
	case output == nil,
		namedType(output, runtimePath+"/commands", "NoResponse"),
		namedType(output, runtimePath+"/validation", "Result"),
		namedType(output, runtimePath+"/authorization", "Decision"):
		return "none"
	default:
		return "unknown"
	}
}

func validateGraphCommandOverride(a *analysis, c *command, profile ApplicationProfile, identity string) error {
	override := c.d.response
	if configured, supplied := profile.Responses[identity]; supplied {
		override = configured
	}
	switch override {
	case "", "none":
		return nil
	case "value":
		if c.handle.output == nil {
			return diagnostic(a.pkg, c.pos, "void command cannot declare a value response")
		}
		return nil
	default:
		return diagnostic(a.pkg, c.pos, "response override must be none or value")
	}
}

func (g *Graph) addPackageQueries(a *analysis, profile ApplicationProfile) error {
	for i := range a.queries {
		if err := g.addGraphQuery(a, &a.queries[i], profile); err != nil {
			return err
		}
	}
	return nil
}

func (g *Graph) addGraphQuery(a *analysis, q *query, profile ApplicationProfile) error {
	declaration := graphQueryDeclaration(a, q)
	g.Catalog.Queries = append(g.Catalog.Queries, declaration)
	preference, err := graphQueryHTTPPreference(a, q, profile, declaration.Identity())
	if err != nil {
		return err
	}
	delivery := "snapshot"
	if q.emission != nil {
		delivery = "observable"
	}
	descriptor := QueryDescriptor{
		Declaration: declaration, TypeKey: typeKey(q.model.typ),
		Source:     filepath.Base(a.pkg.Fset.Position(q.call.decl.Pos()).Filename),
		ClientHTTP: preference, Delivery: delivery, Roles: roles(q.d.auth, q.model.d.auth),
		Excluded: excluded(profile, declaration.Identity()),
	}
	g.Queries = append(g.Queries, descriptor)
	q.descriptor = &g.Queries[len(g.Queries)-1]
	return nil
}

func graphQueryDeclaration(a *analysis, q *query) metadata.Query {
	declaration := metadata.Query{
		ReadModel: metadata.TypeName{Namespace: a.namespace, Name: q.model.d.name},
		Name:      q.d.name, Observable: q.emission != nil, ReadModelPath: q.model.d.path,
		ReadModelAuthorization: q.model.d.auth, Authorization: q.d.auth,
		HTTPMethod: metadata.QueryHTTPMethod(q.d.http), ExcludeFromDiscovery: q.d.exclude || q.model.d.exclude,
	}
	if q.d.hasPath {
		value := q.d.path
		declaration.Path = &value
	}
	return declaration
}

func graphQueryHTTPPreference(a *analysis, q *query, profile ApplicationProfile, identity string) (string, error) {
	preference := profile.ClientHTTP[identity]
	if preference == "" && q.d.http == "QUERY" {
		preference = "Query"
	}
	switch preference {
	case "", "Get", "Query", "Auto":
	default:
		return "", diagnostic(a.pkg, q.call.decl.Pos(), "invalid client HTTP preference %q", preference)
	}
	if !graphQueryPreferenceCompatible(preference, q.d.http, profile) {
		return "", diagnostic(a.pkg, q.call.decl.Pos(), "client HTTP preference is incompatible with exposed endpoints")
	}
	return preference, nil
}

func graphQueryPreferenceCompatible(preference, method string, profile ApplicationProfile) bool {
	switch preference {
	case "Get", "Auto":
		return method != "QUERY"
	case "Query":
		return method != "GET" && profile.routeOptions().EnableQueryHTTPMethod
	default:
		return true
	}
}

func validateGraphOverrides(catalog metadata.Catalog, profile ApplicationProfile) error {
	commands, queries := map[string]bool{}, map[string]bool{}
	for _, declaration := range catalog.Commands {
		commands[declaration.Type.Identity()] = true
	}
	for _, declaration := range catalog.Queries {
		queries[declaration.Identity()] = true
	}
	unknown := unknownGraphOverrides(nil, profile.Responses, commands, "response: ")
	unknown = unknownGraphOverrides(unknown, profile.ClientHTTP, queries, "clientHttp: ")
	if len(unknown) == 0 {
		return nil
	}
	sort.Strings(unknown)
	return fmt.Errorf("unknown profile artifact overrides: %s", strings.Join(unknown, ", "))
}

func unknownGraphOverrides(unknown []string, overrides map[string]string, known map[string]bool, prefix string) []string {
	for identity := range overrides {
		if !known[identity] {
			unknown = append(unknown, prefix+identity)
		}
	}
	return unknown
}

// Attachments are relinked after slice growth; emitters never keep pointers
// into intermediate append storage or independently reclassify declarations.
func (g *Graph) linkAnalyses(analyses []*analysis) {
	for _, a := range analyses {
		for i := range a.commands {
			g.linkCommand(&a.commands[i])
		}
		for i := range a.queries {
			g.linkQuery(a, &a.queries[i])
		}
		a.graph = g
	}
}

func (g *Graph) linkCommand(c *command) {
	for j := range g.Commands {
		if g.Commands[j].TypeKey == typeKey(c.typ) {
			c.descriptor = &g.Commands[j]
		}
	}
}

func (g *Graph) linkQuery(a *analysis, q *query) {
	for j := range g.Queries {
		if g.Queries[j].Declaration.Identity() == (metadata.TypeName{Namespace: a.namespace, Name: q.model.d.name}).Identity()+"."+q.d.name {
			q.descriptor = &g.Queries[j]
		}
	}
}

func roles(declarations ...*metadata.Authorization) []string {
	result := []string{}
	seen := map[string]bool{}
	for _, declaration := range declarations {
		if declaration != nil {
			result = appendGraphAuthorizationRoles(result, seen, declaration)
		}
	}
	return result
}

func appendGraphAuthorizationRoles(result []string, seen map[string]bool, declaration *metadata.Authorization) []string {
	for _, requirement := range declaration.Requirements {
		result = appendUniqueGraphRoles(result, seen, requirement.Roles)
	}
	return result
}

func appendUniqueGraphRoles(result []string, seen map[string]bool, roles []string) []string {
	for _, role := range roles {
		if !seen[role] {
			seen[role] = true
			result = append(result, role)
		}
	}
	return result
}

func excluded(profile ApplicationProfile, identity string) bool {
	if slices.Contains(profile.TypeScript.ExcludeTypes, identity) {
		return true
	}
	return slices.ContainsFunc(profile.TypeScript.ExcludeNamespaces, func(namespace string) bool {
		namespace = strings.TrimSuffix(namespace, ".*")
		return identity == namespace || strings.HasPrefix(identity, namespace+".")
	})
}
