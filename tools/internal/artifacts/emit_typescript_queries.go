// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"bytes"
	_ "embed"
	"fmt"
	"math"
	"path"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"text/template"

	"github.com/cratis/arc.go/metadata"
	"github.com/cratis/arc.go/validation"
)

//go:embed templates/query.ts.tmpl
var queryTemplate string

type tsQueryParameter struct {
	tsProperty
	WireName, Optional string
}
type tsQuerySort struct{ Name, WireName, Backing string }
type tsQuery struct {
	Name, Route, Identity, Roles, Data, Constructor, Base, Descriptor, HTTP string
	ParametersName, Required, Actions, QueryActions, Item                   string
	Validator                                                               string
	Imports, Hooks, Rules, EmptyAsMissing                                   []string
	Parameters                                                              []tsQueryParameter
	SortFields                                                              []tsQuerySort
	Enumerable, Observable                                                  bool
}

// renderTypeScriptQueries coordinates a complete in-memory query/model/command
// family. It delegates transport and hooks to the locked Arc runtime, and never
// publishes outputs or infers a provider's paging/sorting contract.
func renderTypeScriptQueries(graph *Graph) ([]typescriptOutput, error) {
	if !supportsQueryGraph(graph) {
		return nil, fmt.Errorf("unsupported query graph format")
	}
	if err := validateProfile(graph.Profile); err != nil {
		return nil, err
	}
	base, err := renderTypeScriptCommands(graph)
	if err != nil {
		return nil, err
	}
	queries, err := renderQueryFiles(graph)
	if err != nil {
		return nil, err
	}
	outputs := append(queryModuleFiles(base), queries...)
	return appendQueryBarrels(outputs)
}

func supportsQueryGraph(graph *Graph) bool {
	if graph == nil {
		return false
	}
	return graph.FormatVersion == GraphVersion || graph.FormatVersion == ContractGraphVersion
}

type queryModels struct {
	nodes map[string]TypeDescriptor
	paths map[string]string
}

func collectQueryModels(graph *Graph) (queryModels, error) {
	models := queryModels{nodes: map[string]TypeDescriptor{}, paths: map[string]string{}}
	inputs := map[string]bool{}
	for _, command := range graph.Commands {
		inputs[command.TypeKey] = true
	}
	for _, node := range graph.Types {
		if node.TSIncluded != nil && !*node.TSIncluded {
			continue
		}
		if inputs[node.Key] {
			continue
		}
		file, err := modelPath(node.Name, graph.Profile)
		if err != nil {
			return queryModels{}, err
		}
		models.nodes[node.Key], models.paths[node.Key] = node, file
	}
	return models, nil
}

type queryExports map[string]string

func (exports queryExports) reserve(file, owner string, names ...string) error {
	directory := strings.ToLower(path.Dir(file))
	for _, name := range names {
		key := directory + "/" + name
		if previous, exists := exports[key]; exists {
			return fmt.Errorf("TypeScript barrel export collision: %s and %s", previous, owner)
		}
		exports[key] = owner
	}
	return nil
}

func (exports queryExports) reserveModels(models queryModels) error {
	for _, key := range sortedKeys(models.nodes) {
		node := models.nodes[key]
		names := []string{node.Name.Name}
		if node.Flags {
			names = append(names, "all"+node.Name.Name)
		}
		if err := exports.reserve(models.paths[node.Key], node.Key, names...); err != nil {
			return err
		}
	}
	return nil
}

func (exports queryExports) reserveCommands(graph *Graph) error {
	for _, command := range graph.Commands {
		if command.Excluded {
			continue
		}
		file, err := modelPath(command.Declaration.Type, graph.Profile)
		if err != nil {
			return err
		}
		if err := exports.reserve(file, command.TypeKey, queryCommandExports(command)...); err != nil {
			return err
		}
	}
	return nil
}

func queryCommandExports(command CommandDescriptor) []string {
	name := command.Declaration.Type.Name
	names := []string{name, "I" + name}
	for _, field := range command.Fields {
		if len(field.Rules) > 0 {
			return append(names, name+"Validator")
		}
	}
	return names
}

type queryDeclarations struct {
	catalog map[string]metadata.Query
	seen    map[string]bool
}

func collectQueryDeclarations(graph *Graph) queryDeclarations {
	declarations := queryDeclarations{catalog: map[string]metadata.Query{}, seen: map[string]bool{}}
	for _, declaration := range graph.Catalog.Queries {
		declarations.catalog[declaration.Identity()] = declaration
	}
	return declarations
}

func (declarations queryDeclarations) validate(query QueryDescriptor) error {
	identity := query.Declaration.Identity()
	declaration := query.Declaration
	// Wire analysis attaches the declared identity field after route resolution.
	// It affects hydration, not endpoint identity. Validate it below separately.
	declaration.ReadModelIdentityMember = declarations.catalog[identity].ReadModelIdentityMember
	if declarations.seen[identity] || !reflect.DeepEqual(declaration, declarations.catalog[identity]) {
		return fmt.Errorf("%s: duplicate or unfinalized query declaration", identity)
	}
	declarations.seen[identity] = true
	return nil
}

type queryFileRenderer struct {
	graph        *Graph
	models       queryModels
	exports      queryExports
	declarations queryDeclarations
	template     *template.Template
}

func renderQueryFiles(graph *Graph) ([]typescriptOutput, error) {
	models, err := collectQueryModels(graph)
	if err != nil {
		return nil, err
	}
	declarations := collectQueryDeclarations(graph)
	queries := append([]QueryDescriptor(nil), graph.Queries...)
	sort.Slice(queries, func(i, j int) bool { return queries[i].Declaration.Identity() < queries[j].Declaration.Identity() })
	exports := queryExports{}
	if err := exports.reserveModels(models); err != nil {
		return nil, err
	}
	if err := exports.reserveCommands(graph); err != nil {
		return nil, err
	}
	tmpl, err := template.New("query").Parse(queryTemplate)
	if err != nil {
		return nil, err
	}
	renderer := queryFileRenderer{graph, models, exports, declarations, tmpl}
	return renderer.render(queries)
}

func (renderer queryFileRenderer) render(queries []QueryDescriptor) ([]typescriptOutput, error) {
	var outputs []typescriptOutput
	for _, query := range queries {
		if err := renderer.declarations.validate(query); err != nil {
			return nil, err
		}
		if query.Excluded {
			continue
		}
		output, err := renderer.renderFile(query)
		if err != nil {
			return nil, err
		}
		outputs = append(outputs, output)
	}
	if len(renderer.declarations.seen) != len(renderer.declarations.catalog) {
		return nil, fmt.Errorf("query graph omits finalized catalog declarations")
	}
	return outputs, nil
}

func (renderer queryFileRenderer) renderFile(query QueryDescriptor) (typescriptOutput, error) {
	declaration := query.Declaration
	file, err := modelPath(metadata.TypeName{Namespace: declaration.ReadModel.Namespace, Name: declaration.Name}, renderer.graph.Profile)
	if err != nil {
		return typescriptOutput{}, err
	}
	identity := declaration.Identity()
	view, err := planQuery(query, file, renderer.models, renderer.graph.Endpoints)
	if err != nil {
		return typescriptOutput{}, fmt.Errorf("%s: %w", identity, err)
	}
	if err := renderer.exports.reserve(file, identity, view.exportNames()...); err != nil {
		return typescriptOutput{}, err
	}
	var buffer bytes.Buffer
	if err := renderer.template.Execute(&buffer, view); err != nil {
		return typescriptOutput{}, err
	}
	return typescriptOutput{file, buffer.Bytes()}, nil
}

func (view tsQuery) exportNames() []string {
	var names []string
	if view.Name != "" {
		names = append(names, view.Name)
	}
	if view.ParametersName != "" {
		names = append(names, view.ParametersName)
	}
	if len(view.Rules) > 0 {
		names = append(names, view.Name+"Validator")
	}
	return names
}

func queryModuleFiles(base []typescriptOutput) []typescriptOutput {
	outputs := []typescriptOutput{}
	for _, output := range base {
		if path.Base(output.path) != "index.ts" {
			outputs = append(outputs, output)
		}
	}
	return outputs
}

func appendQueryBarrels(outputs []typescriptOutput) ([]typescriptOutput, error) {
	barrels := map[string][]string{}
	files := []string{}
	for _, output := range outputs {
		files = append(files, output.path)
		directory := path.Dir(output.path)
		barrels[directory] = append(barrels[directory], strings.TrimSuffix(path.Base(output.path), ".ts"))
	}
	for directory, names := range barrels {
		file := path.Join(directory, "index.ts")
		files = append(files, file)
		outputs = append(outputs, typescriptOutput{file, renderQueryBarrel(names)})
	}
	if err := validateCommandPaths(files); err != nil {
		return nil, err
	}
	sort.Slice(outputs, func(i, j int) bool { return outputs[i].path < outputs[j].path })
	return outputs, nil
}

func renderQueryBarrel(names []string) []byte {
	sort.Strings(names)
	var buffer strings.Builder
	buffer.WriteString("// Code generated by arc-gen TypeScript queries; DO NOT EDIT.\n")
	for _, name := range names {
		fmt.Fprintf(&buffer, "export * from './%s';\n", name)
	}
	return []byte(buffer.String())
}

func planQuery(query QueryDescriptor, file string, models queryModels, endpoints []metadata.Endpoint) (tsQuery, error) {
	view := tsQuery{Name: query.Declaration.Name, Identity: tsQuote(query.Declaration.Identity()), Roles: tsQuoteList(query.Roles)}
	if err := setQueryDelivery(&view, query); err != nil {
		return view, err
	}
	model, err := resolveQueryModel(&view, query, models.nodes)
	if err != nil {
		return view, err
	}
	preference, route, err := queryEndpoint(query, endpoints)
	if err != nil {
		return view, err
	}
	view.Route = tsQuote(route)
	if err := planQuerySorting(&view, query.SortFields, model.Fields); err != nil {
		return view, err
	}
	imports := prepareQueryImports(view, preference)
	required, err := planQueryParameters(&view, query)
	if err != nil {
		return view, err
	}
	if len(view.Rules) > 0 {
		imports.validator = imports.symbols.add("@cratis/arc/queries", "QueryValidator", true)
	}
	planned, err := planQueryWireTypes(query, file, models, imports.symbols)
	if err != nil {
		return view, err
	}
	imports.apply(&view, preference, planned.Imports)
	applyQueryProperties(&view, query.Parameters, planned.Properties, required)
	view.Hooks = imports.renderHooks(view)
	return view, nil
}

func setQueryDelivery(view *tsQuery, query QueryDescriptor) error {
	switch query.Delivery {
	case "snapshot", "observable":
	default:
		return fmt.Errorf("unsupported query delivery %q", query.Delivery)
	}
	view.Observable = query.Delivery == "observable"
	if view.Observable != query.Declaration.Observable {
		return fmt.Errorf("query delivery disagrees with finalized observable declaration")
	}
	if view.Observable && queryHasValidation(query) {
		return fmt.Errorf("observable query validation rules require paired client semantics")
	}
	return nil
}

func queryHasValidation(query QueryDescriptor) bool {
	if query.PortableRules {
		return true
	}
	for _, field := range query.Parameters {
		if len(field.Rules) > 0 {
			return true
		}
	}
	return false
}

func resolveQueryModel(view *tsQuery, query QueryDescriptor, nodes map[string]TypeDescriptor) (TypeDescriptor, error) {
	result := query.Result
	if result.Kind == "array" {
		if result.Element == nil || result.Element.Nullable {
			return TypeDescriptor{}, fmt.Errorf("unsupported %s collection result", query.Delivery)
		}
		view.Enumerable = true
		result = *result.Element
	}
	model, exists := nodes[result.Target]
	if !exists || !matchesQueryModel(result, query, model) {
		return TypeDescriptor{}, fmt.Errorf("snapshot result must match finalized model-owned wire data (no opaque provider or any)")
	}
	return model, validateQueryResult(view, query, model)
}

func matchesQueryModel(result WireType, query QueryDescriptor, model TypeDescriptor) bool {
	return result.Kind == "model" && model.Kind == "model" &&
		result.Target == query.TypeKey && model.Name == query.Declaration.ReadModel
}

func validateQueryResult(view *tsQuery, query QueryDescriptor, model TypeDescriptor) error {
	identity := query.Declaration.ReadModelIdentityMember
	if view.observableCollection() {
		if err := validateQueryCollectionIdentity(identity, model); err != nil {
			return err
		}
	}
	if query.Paged && !view.Enumerable {
		return fmt.Errorf("paged snapshot must have enumerable wire data")
	}
	if identity != "" && !hasQueryModelIdentity(model, identity) {
		return fmt.Errorf("unfinalized read-model identity field")
	}
	return nil
}

func (view tsQuery) observableCollection() bool { return view.Observable && view.Enumerable }

func validateQueryCollectionIdentity(identity string, model TypeDescriptor) error {
	if identity != "" && identity != "id" {
		return fmt.Errorf("observable collection identity metadata must select id; other identity layouts are unsupported")
	}
	return validateObservableIdentity(model)
}

func hasQueryModelIdentity(model TypeDescriptor, identity string) bool {
	for _, field := range model.Fields {
		if field.Name == identity && field.Identity {
			return true
		}
	}
	return false
}

func queryEndpoint(query QueryDescriptor, endpoints []metadata.Endpoint) (string, string, error) {
	methods := map[string]string{}
	identity := query.Declaration.Identity()
	for _, endpoint := range endpoints {
		if endpoint.Identity == identity {
			methods[endpoint.Method] = endpoint.Path
		}
	}
	get, queryRoute := methods["GET"], methods["QUERY"]
	preference, err := queryHTTPPreference(query.ClientHTTP, get != "", queryRoute != "")
	if err != nil {
		return "", "", err
	}
	route, err := selectQueryRoute(get, queryRoute)
	return preference, route, err
}

func queryHTTPPreference(preference string, hasGet, hasQuery bool) (string, error) {
	var available bool
	switch preference {
	case "":
		if !hasGet && hasQuery {
			return "Query", nil
		}
		return "", nil
	case "Get", "Auto":
		available = hasGet
	case "Query":
		available = hasQuery
	default:
		return "", fmt.Errorf("invalid client HTTP preference %q", preference)
	}
	if !available {
		return "", fmt.Errorf("client HTTP preference is incompatible with finalized endpoints")
	}
	return preference, nil
}

func selectQueryRoute(get, query string) (string, error) {
	if get == "" {
		if query != "" {
			return query, nil
		}
	} else if query == "" || query == get {
		return get, nil
	}
	return "", fmt.Errorf("missing or inconsistent finalized query endpoint")
}

func planQuerySorting(view *tsQuery, names []string, fields []FieldDescriptor) error {
	declared := map[string]FieldDescriptor{}
	for _, field := range fields {
		declared[field.Name] = field
	}
	sortFields := append([]string(nil), names...)
	sort.Strings(sortFields)
	for index, name := range sortFields {
		duplicate := index > 0 && name == sortFields[index-1]
		if err := validateQuerySortField(name, declared[name], duplicate); err != nil {
			return err
		}
		if view.Enumerable {
			view.SortFields = append(view.SortFields, newQuerySort(name, index))
		}
	}
	return nil
}

func validateQuerySortField(name string, field FieldDescriptor, duplicate bool) error {
	if !field.Sortable || duplicate {
		return fmt.Errorf("sorting requires unique declared sortable result-wire fields: %q", name)
	}
	switch field.Type.Kind {
	case "string", "number", "boolean", "enum":
		if field.Type.Nullable {
			return fmt.Errorf("unsupported nullable sortable result field %q", name)
		}
	default:
		return fmt.Errorf("unsupported sortable result field %q", name)
	}
	if querySortReserved(name) {
		return fmt.Errorf("sorting helper member collision %q", name)
	}
	return nil
}

func querySortReserved(name string) bool {
	switch name {
	case "constructor", "prototype", "query":
		return true
	}
	return strings.HasPrefix(name, "_")
}

func newQuerySort(name string, index int) tsQuerySort {
	property := name
	if !tsName(name) {
		property = tsQuote(name)
	}
	return tsQuerySort{property, tsQuote(name), "_field" + strconv.Itoa(index)}
}

type queryImports struct {
	symbols                                                  *tsImports
	base, descriptor, http, actions, queryActions, validator tsImport
	hooks                                                    map[string]tsImport
}

func prepareQueryImports(view tsQuery, preference string) queryImports {
	reserved := []string{view.Name + "Parameters", view.Name + "Validator", view.Name + "SortBy", view.Name + "SortByWithoutQuery"}
	symbols := &tsImports{requests: map[tsImport]bool{}, aliases: map[tsImport]string{}, own: view.Name, reserved: reserved}
	baseName := "QueryFor"
	if view.Observable {
		baseName = "ObservableQueryFor"
	}
	imports := queryImports{symbols: symbols}
	imports.base = symbols.add("@cratis/arc/queries", baseName, true)
	imports.descriptor = symbols.add("@cratis/arc/reflection", "ParameterDescriptor", true)
	if preference != "" {
		imports.http = symbols.add("@cratis/arc/queries", "QueryHttpMethod", true)
	}
	if len(view.SortFields) > 0 {
		imports.addSorting(view.Observable)
	}
	// Hook imports must be registered before the shared type/constructor planner
	// resolves aliases, including collisions with locally named result models.
	imports.hooks = queryHookImports(view, symbols)
	return imports
}

func (imports *queryImports) addSorting(observable bool) {
	imports.actions = imports.symbols.add("@cratis/arc/queries", "SortingActions", true)
	actionsName := "SortingActionsForQuery"
	if observable {
		actionsName = "SortingActionsForObservableQuery"
	}
	imports.queryActions = imports.symbols.add("@cratis/arc/queries", actionsName, true)
}

func (imports queryImports) apply(view *tsQuery, preference string, lines []string) {
	aliases := imports.symbols.aliases
	view.Imports, view.Base, view.Descriptor = lines, aliases[imports.base], aliases[imports.descriptor]
	view.Actions, view.QueryActions = aliases[imports.actions], aliases[imports.queryActions]
	view.Validator = aliases[imports.validator]
	if preference != "" {
		view.HTTP = aliases[imports.http] + "." + preference
	}
}

func (imports queryImports) renderHooks(view tsQuery) []string {
	if view.Observable {
		return observableQueryHooks(view, imports.hooks, imports.symbols)
	}
	return queryHooks(view, imports.hooks, imports.symbols)
}

func planQueryParameters(view *tsQuery, query QueryDescriptor) ([]string, error) {
	required := []string{}
	for _, field := range query.Parameters {
		if err := planQueryParameter(view, field); err != nil {
			return nil, err
		}
		if field.Required {
			required = append(required, tsQuote(field.Name))
		}
	}
	if query.PortableRules != (len(view.Rules) > 0) {
		return nil, fmt.Errorf("query portable rule metadata disagrees with parameter rules")
	}
	return required, nil
}

func planQueryParameter(view *tsQuery, field FieldDescriptor) error {
	// Arc 22.48.2 UrlHelpers interpolates keys into a RegExp without
	// escaping. Even literal snapshot routes pass through that helper.
	if strings.ContainsAny(field.Name, `\.^$*+?()[]{}|`) {
		return fmt.Errorf("query parameter %q is incompatible with Arc 22.48.2 route parameter helper", field.Name)
	}
	if view.parameterReserved(field.Name) {
		return fmt.Errorf("parameter %q collides with query runtime", field.Name)
	}
	if err := appendQueryRules(view, field); err != nil {
		return err
	}
	if field.HasDefault {
		if err := validateQueryDefault(field); err != nil {
			return err
		}
	}
	return validateQueryParameterType(field.Type)
}

func (view tsQuery) parameterReserved(name string) bool {
	return queryReserved(name) || view.Observable && observableQueryReserved(name)
}

func appendQueryRules(view *tsQuery, field FieldDescriptor) error {
	if len(field.Rules) == 0 {
		return nil
	}
	if field.Type.Nullable && !field.Required {
		view.EmptyAsMissing = append(view.EmptyAsMissing, tsQuote(field.Name))
	}
	for _, rule := range field.Rules {
		line, err := queryRule(field, rule)
		if err != nil {
			return err
		}
		view.Rules = append(view.Rules, line)
	}
	return nil
}

func validateQueryParameterType(wire WireType) error {
	switch wire.Kind {
	case "string", "number", "boolean", "Guid", "Date", "DateOnly", "TimeOnly", "TimeSpan", "enum":
		return nil
	case "array":
		if !queryParameterElementSupported(wire.Element) {
			return fmt.Errorf("unsupported query parameter collection")
		}
		return nil
	default:
		return fmt.Errorf("unsupported query parameter wire kind %q", wire.Kind)
	}
}

func queryParameterElementSupported(element *WireType) bool {
	if element == nil {
		return false
	}
	return element.Kind != "model" && element.Kind != "record"
}

func planQueryWireTypes(query QueryDescriptor, file string, models queryModels, imports *tsImports) (tsModel, error) {
	key := "query:" + query.Declaration.Identity()
	localPaths := map[string]string{}
	for key, value := range models.paths {
		localPaths[key] = value
	}
	localPaths[key] = file
	fields := append([]FieldDescriptor(nil), query.Parameters...)
	fields = append(fields, FieldDescriptor{Name: "__arcResult", Type: query.Result})
	if query.Delivery == "observable" && query.Result.Kind == "array" {
		fields = append(fields, FieldDescriptor{Name: "__arcItem", Type: *query.Result.Element})
	}
	return planModelUsingImports(TypeDescriptor{Key: key, Name: metadata.TypeName{Name: query.Declaration.Name}, Kind: "model", Fields: fields}, models.nodes, localPaths, imports, false)
}

func applyQueryProperties(view *tsQuery, parameters []FieldDescriptor, properties []tsProperty, required []string) {
	response := properties[len(parameters)]
	view.Data, view.Constructor = response.Type, response.Constructor
	if view.observableCollection() {
		view.Item = properties[len(parameters)+1].Type
	}
	for index, property := range properties[:len(parameters)] {
		view.Parameters = append(view.Parameters, newQueryParameter(parameters[index], property))
	}
	view.Required = "[" + strings.Join(required, ", ") + "]"
	if len(view.Parameters) > 0 {
		view.ParametersName = view.Name + "Parameters"
	}
}

func newQueryParameter(field FieldDescriptor, property tsProperty) tsQueryParameter {
	optional := ""
	if !field.Required {
		optional = "?"
	}
	return tsQueryParameter{property, tsQuote(field.Name), optional}
}

// queryRule admits only the snapshot string family with paired server/client
// evidence. Compiler representation facts must survive either graph format:
// NewPortable inspects the Go value, not ConceptValue or a custom wire codec.
// Missing optional non-nullable Go strings become empty strings, while
// the client sees undefined; defaults are also applied only on the server. Refuse
// those shapes rather than silently changing the rules or the query arguments.
// The generated validator copies nullable optional arguments and maps empty
// strings to undefined, matching builtin GET/QUERY binding before portable rules.
func queryRule(field FieldDescriptor, rule validation.RuleDescriptor) (string, error) {
	if field.Type.Kind != "string" {
		return "", fmt.Errorf("query parameter %q: rules require paired client semantics for scalar strings", field.Name)
	}
	if !supportsQueryStringRules(field.QueryRules) {
		return "", fmt.Errorf("query parameter %q: portable rules require proven Go string representation without custom codecs", field.Name)
	}
	if !supportsQueryRuleBinding(field.Binding) {
		return "", fmt.Errorf("query parameter %q: portable rules require builtin empty/null-as-missing binding", field.Name)
	}
	if !usesClientQueryRuleValue(field) {
		return "", fmt.Errorf("query parameter %q: portable rules require required or nullable strings without server defaults", field.Name)
	}
	switch rule.Name {
	case "notNull", "notEmpty", "minLength", "maxLength", "length":
	default:
		return "", fmt.Errorf("query parameter %q: unsupported client portable rule %q", field.Name, rule.Name)
	}
	return commandRule(field, rule)
}

func supportsQueryStringRules(rules *QueryRuleRepresentation) bool {
	if rules == nil {
		return false
	}
	return rules.GoKind == "string" && !rules.CustomCodec && rules.PointerDepth <= 1
}

func supportsQueryRuleBinding(binding *QueryBinding) bool {
	if binding == nil {
		return true
	}
	return binding.Reader == "builtin" && !binding.PreservePresence && binding.EmptyAsMissing && binding.NullAsMissing
}

func usesClientQueryRuleValue(field FieldDescriptor) bool {
	return !field.HasDefault && (field.Required || field.Type.Nullable)
}

func tsQuoteList(values []string) string {
	quoted := []string{}
	for _, value := range values {
		quoted = append(quoted, tsQuote(value))
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

func queryHooks(view tsQuery, keys map[string]tsImport, imports *tsImports) []string {
	alias := func(name string) string { return imports.aliases[keys[name]] }
	generic := view.Data + ", " + view.Name
	args, parameters, passed, perform := "", "", "", alias("PerformQuery")
	if view.ParametersName != "" {
		args = "args?: " + view.ParametersName
		parameters = ", " + view.ParametersName
		generic += parameters
		passed = ", args"
		perform += "<" + view.ParametersName + ">"
	}
	if view.Enumerable {
		if args != "" {
			args += ", "
		}
		args += "sorting?: " + alias("Sorting")
		if passed == "" {
			passed = ", undefined"
		}
		passed += ", sorting"
	}
	tuple := "[" + alias("QueryResultWithState") + "<" + view.Data + ">, " + perform + ", " + alias("SetSorting") + "]"
	lines := []string{}
	for _, pair := range [][2]string{{"use", "useQuery"}, {"useSuspense", "useSuspenseQuery"}} {
		lines = append(lines, "static "+pair[0]+"("+args+"): "+tuple+" {\n        return "+alias(pair[1])+"<"+generic+">("+view.Name+passed+");\n    }")
	}
	if view.Enumerable {
		pagingTuple := "[" + alias("QueryResultWithState") + "<" + view.Data + ">, " + alias("PerformQuery") + ", " + alias("SetSorting") + ", " + alias("SetPage") + ", " + alias("SetPageSize") + "]"
		for _, pair := range [][2]string{{"useWithPaging", "useQueryWithPaging"}, {"useSuspenseWithPaging", "useSuspenseQueryWithPaging"}} {
			lines = append(lines, "static "+pair[0]+"(pageSize: number, "+args+"): "+pagingTuple+" {\n        return "+alias(pair[1])+"<"+view.Data+", "+view.Name+">("+view.Name+", new "+alias("Paging")+"(0, pageSize)"+passed+");\n    }")
		}
	}
	when := alias("QueryWhen") + "<" + view.Name + ", " + view.Data + parameters + ">"
	lines = append(lines, "static when(condition: boolean): "+when+" {\n        return new "+when+"("+view.Name+", condition);\n    }")
	return lines
}

func queryReserved(name string) bool {
	if strings.HasPrefix(name, "_") {
		return true
	}
	switch name {
	case "constructor", "prototype", "__proto__", "route", "queryName", "validation", "roles", "parameterDescriptors", "requiredRequestParameters", "defaultValue", "treatWarningsAsErrors", "abortController", "sorting", "paging", "parameters", "modelType", "enumerable", "sortBy", "perform", "setMicroservice", "setApiBasePath", "setOrigin", "setHttpHeadersCallback", "setHttpMethod":
		return true
	}
	return false
}

// Defaults belong to server binding. Supported primitive defaults are validated
// but never assigned on the proxy, so omission still reaches the server as omission.
func validateQueryDefault(field FieldDescriptor) error {
	if field.Required {
		return fmt.Errorf("query parameter %q cannot be required and defaulted", field.Name)
	}
	switch field.Type.Kind {
	case "string":
		return nil
	case "boolean":
		if value := strings.ToLower(strings.TrimSpace(field.Default)); value == "true" || value == "false" {
			return nil
		}
	case "number":
		value, err := strconv.ParseFloat(field.Default, 64)
		if err == nil && math.Abs(value) <= 9007199254740991 {
			return nil
		}
	}
	return fmt.Errorf("query parameter %q has unsupported server default", field.Name)
}
