// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/cratis/arc.go/authorization"
	"github.com/cratis/arc.go/metadata"
	"github.com/cratis/arc.go/queries"
)

// authorizationPath is the route of the authorization manifest.
const authorizationPath = "/.cratis/authorization"

type commandCatalogEntry struct {
	Name                 string `json:"name"`
	Namespace            string `json:"namespace"`
	Route                string `json:"route"`
	Type                 string `json:"type"`
	DocumentationSummary string `json:"documentationSummary"`
	PayloadSchema        any    `json:"payloadSchema"`
}
type queryCatalogEntry struct {
	Name                 string `json:"name"`
	Namespace            string `json:"namespace"`
	Route                string `json:"route"`
	FullyQualifiedName   string `json:"fullyQualifiedName"`
	Type                 string `json:"type"`
	DocumentationSummary string `json:"documentationSummary"`
	ArgumentsSchema      any    `json:"argumentsSchema"`
}

func (a *Application) compileCatalogs() error {
	a.catalogJSON = make(map[string]json.RawMessage)
	if a.discovery == discoveryUnavailable {
		return nil
	}
	if err := a.compileIdentitySchema(); err != nil {
		return err
	}
	if a.options.Introspection.Enabled != nil && !*a.options.Introspection.Enabled {
		return nil
	}
	commands, err := a.commandCatalogEntries()
	if err != nil {
		return err
	}
	queryEntries, err := a.queryCatalogEntries()
	if err != nil {
		return err
	}
	slices.SortFunc(commands, func(a, b commandCatalogEntry) int { return strings.Compare(a.Type, b.Type) })
	slices.SortFunc(queryEntries, func(a, b queryCatalogEntry) int { return strings.Compare(a.FullyQualifiedName, b.FullyQualifiedName) })
	if err := a.saveCatalogJSON("/.cratis/commands", commands); err != nil {
		return err
	}
	if err := a.saveCatalogJSON("/.cratis/queries", queryEntries); err != nil {
		return err
	}
	return a.compileAuthorization()
}

func (a *Application) compileIdentitySchema() error {
	identitySchema := any(map[string]any{})
	if a.details.name != "" {
		var err error
		identitySchema, err = a.schema(a.details.typ)
		if err != nil {
			return err
		}
	}
	return a.saveCatalogJSON("/.cratis/identity-details/schema", identitySchema)
}

func (a *Application) saveCatalogJSON(path string, value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	a.catalogJSON[path] = body
	return nil
}

func (a *Application) commandCatalogEntries() ([]commandCatalogEntry, error) {
	commands := []commandCatalogEntry{}
	for _, c := range a.catalog.Commands {
		if c.ExcludeFromDiscovery {
			continue
		}
		identity := c.Type.Identity()
		r, _ := a.commands.Lookup(identity)
		schema, err := a.schema(r.CommandType())
		if err != nil {
			return nil, &ConfigurationError{Component: "command schema", Name: identity, Cause: err}
		}
		route := a.catalogRoute(identity, false)
		commands = append(commands, commandCatalogEntry{c.Type.Name, a.catalogNamespace(c.Type.Namespace), route, identity, c.DocumentationSummary, schema})
	}
	return commands, nil
}

func (a *Application) queryCatalogEntries() ([]queryCatalogEntry, error) {
	queryEntries := []queryCatalogEntry{}
	for _, q := range a.catalog.Queries {
		if q.ExcludeFromDiscovery {
			continue
		}
		identity := q.Identity()
		r, _ := a.queries.Lookup(queries.FullyQualifiedQueryName(identity))
		schema, err := a.queryCatalogArgumentsSchema(identity, r)
		if err != nil {
			return nil, err
		}
		route := a.catalogRoute(identity, true)
		queryEntries = append(queryEntries, queryCatalogEntry{q.Name, a.catalogNamespace(q.ReadModel.Namespace), route, identity, q.ReadModel.Identity(), q.DocumentationSummary, schema})
	}
	return queryEntries, nil
}

func (a *Application) queryCatalogArgumentsSchema(identity string, r queries.Registration) (map[string]any, error) {
	properties := map[string]any{}
	required := []string{}
	for _, parameter := range r.Parameters() {
		schema, err := a.schema(parameter.Type)
		if err != nil {
			return nil, &ConfigurationError{Component: "query schema", Name: identity + "." + parameter.Name, Cause: err}
		}
		properties[parameter.Name] = schema
		if parameter.Required && !parameter.HasDefault {
			required = append(required, parameter.Name)
		}
	}
	return map[string]any{"type": "object", "properties": properties, "required": required}, nil
}

func (a *Application) catalogRoute(identity string, includeValidation bool) string {
	for _, e := range a.endpoints {
		if e.Identity != identity {
			continue
		}
		if !includeValidation && e.ValidateOnly {
			continue
		}
		return e.Path
	}
	return ""
}

// compileAuthorization builds the manifest GET /.cratis/authorization answers: the declared roles and the effective
// authorization of every command and query, where an undeclared operation takes the fallback.
func (a *Application) compileAuthorization() error {
	fallback := a.options.Authorization.Fallback
	operations := make([]authorization.Operation, 0, len(a.catalog.Commands)+len(a.catalog.Queries))
	for _, c := range a.catalog.Commands {
		declared := c.Authorization
		if declared == nil {
			declared = fallback
		}
		operations = append(operations, authorization.Operation{Kind: authorization.OperationKindCommand, Name: c.Type.Identity(), Authorization: declared})
	}
	for _, q := range a.catalog.Queries {
		declared := queryCatalogAuthorization(q, fallback)
		operations = append(operations, authorization.Operation{Kind: authorization.OperationKindQuery, Name: q.Identity(), Authorization: declared})
	}
	manifest, err := authorization.BuildManifest(a.options.Authorization.Roles, operations)
	if err != nil {
		return &ConfigurationError{Component: "authorization manifest", Name: "roles", Cause: err}
	}
	return a.saveCatalogJSON(authorizationPath, manifest)
}

func queryCatalogAuthorization(q metadata.Query, fallback *metadata.Authorization) *metadata.Authorization {
	if q.Authorization != nil {
		return q.Authorization
	}
	if q.ReadModelAuthorization != nil {
		return q.ReadModelAuthorization
	}
	return fallback
}

func (a *Application) catalogNamespace(namespace string) string {
	if namespace == "" {
		return ""
	}
	parts := strings.Split(namespace, ".")
	if a.options.Routes.SegmentsToSkip >= len(parts) {
		return ""
	}
	return strings.Join(parts[a.options.Routes.SegmentsToSkip:], ".")
}
