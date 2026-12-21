// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"path"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"text/template"

	"github.com/cratis/arc.go/metadata"
	"github.com/cratis/arc.go/validation"
)

//go:embed templates/command.ts.tmpl
var commandTemplate string

type tsCommandProperty struct {
	tsProperty
	WireName, Backing, AccessType string
	Optional                      bool
}
type tsCommand struct {
	Name, Route, Identity, Roles, Response, ResponseConstructor          string
	Command, Validator, Descriptor, Fields, Hook, SetValues, ClearValues string
	Imports, Rules                                                       []string
	Properties                                                           []tsCommandProperty
	Enumerable, Warnings                                                 bool
	Severity                                                             string
}

// renderTypeScriptCommands returns one complete in-memory command/model/barrel
// family. It never publishes files or enables Generate's public TS success mode.
// Response is the finalized graph contract, not the server Handle return type.
func renderTypeScriptCommands(graph *Graph) ([]typescriptOutput, error) {
	if !supportsCommandGraph(graph) {
		return nil, fmt.Errorf("unsupported command graph format")
	}
	if err := validateProfile(graph.Profile); err != nil {
		return nil, err
	}
	endpoints, err := finalizedCommandEndpoints(graph)
	if err != nil {
		return nil, err
	}
	commands := orderedTypeScriptCommands(graph.Commands)
	inputs, err := validateCommandDeclarations(commands, graph.Catalog.Commands)
	if err != nil {
		return nil, err
	}
	family, err := collectCommandFamily(graph, inputs, endpoints)
	if err != nil {
		return nil, err
	}
	if err := family.plan(commands); err != nil {
		return nil, err
	}
	return family.render()
}

func supportsCommandGraph(graph *Graph) bool {
	if graph == nil {
		return false
	}
	return graph.FormatVersion == GraphVersion || graph.FormatVersion == ContractGraphVersion
}

func finalizedCommandEndpoints(graph *Graph) ([]metadata.Endpoint, error) {
	endpoints, err := metadata.Resolve(graph.Catalog, graph.Profile.routeOptions())
	if err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(endpoints, graph.Endpoints) {
		return nil, fmt.Errorf("command graph endpoints disagree with finalized catalog")
	}
	return endpoints, nil
}

func orderedTypeScriptCommands(commands []CommandDescriptor) []CommandDescriptor {
	ordered := append([]CommandDescriptor(nil), commands...)
	sort.Slice(ordered, func(i, j int) bool {
		return ordered[i].Declaration.Type.Identity() < ordered[j].Declaration.Type.Identity()
	})
	return ordered
}

func validateCommandDeclarations(commands []CommandDescriptor, declarations []metadata.Command) (map[string]bool, error) {
	catalog := map[string]metadata.Command{}
	for _, declaration := range declarations {
		catalog[declaration.Type.Identity()] = declaration
	}
	inputs := map[string]bool{}
	seen := map[string]bool{}
	for _, command := range commands {
		identity := command.Declaration.Type.Identity()
		if seen[identity] || !matchesCommandDeclaration(command, inputs, catalog[identity]) {
			return nil, fmt.Errorf("%s: duplicate or unfinalized command declaration", identity)
		}
		seen[identity], inputs[command.TypeKey] = true, true
	}
	if len(seen) != len(catalog) {
		return nil, fmt.Errorf("command graph omits finalized catalog declarations")
	}
	return inputs, nil
}

func matchesCommandDeclaration(command CommandDescriptor, inputs map[string]bool, declaration metadata.Command) bool {
	return command.TypeKey != "" && !inputs[command.TypeKey] && reflect.DeepEqual(command.Declaration, declaration)
}

type tsCommandFamily struct {
	models    Graph
	nodes     map[string]TypeDescriptor
	paths     map[string]string
	endpoints []metadata.Endpoint
	views     map[string]tsCommand
	exports   map[string]string
}

func collectCommandFamily(graph *Graph, inputs map[string]bool, endpoints []metadata.Endpoint) (tsCommandFamily, error) {
	family := tsCommandFamily{
		models: *graph, nodes: map[string]TypeDescriptor{}, paths: map[string]string{},
		endpoints: endpoints, views: map[string]tsCommand{}, exports: map[string]string{},
	}
	family.models.Types = nil
	for _, node := range graph.Types {
		if node.TSIncluded != nil && !*node.TSIncluded {
			continue
		}
		if inputs[node.Key] {
			continue
		}
		if err := family.addModel(node); err != nil {
			return tsCommandFamily{}, err
		}
	}
	return family, nil
}

func (family *tsCommandFamily) addModel(node TypeDescriptor) error {
	if _, exists := family.nodes[node.Key]; exists {
		return fmt.Errorf("duplicate model key %s", node.Key)
	}
	family.nodes[node.Key] = node
	file, err := modelPath(node.Name, family.models.Profile)
	if err != nil {
		return err
	}
	family.paths[node.Key] = file
	family.models.Types = append(family.models.Types, node)
	return nil
}

func (family tsCommandFamily) plan(commands []CommandDescriptor) error {
	for _, node := range family.models.Types {
		if err := family.reserveModelExports(node); err != nil {
			return err
		}
	}
	for _, command := range commands {
		if command.Excluded {
			continue
		}
		if err := family.planCommandFile(command); err != nil {
			return err
		}
	}
	return nil
}

func (family tsCommandFamily) reserveModelExports(node TypeDescriptor) error {
	names := []string{node.Name.Name}
	if node.Flags {
		names = append(names, "all"+node.Name.Name)
	}
	return family.reserveExports(family.paths[node.Key], node.Key, names)
}

func (family tsCommandFamily) reserveExports(file, owner string, names []string) error {
	directory := strings.ToLower(path.Dir(file))
	for _, name := range names {
		key := directory + "/" + name
		if previous, exists := family.exports[key]; exists {
			return fmt.Errorf("TypeScript barrel export collision: %s and %s", previous, owner)
		}
		family.exports[key] = owner
	}
	return nil
}

func (family tsCommandFamily) planCommandFile(command CommandDescriptor) error {
	file, err := modelPath(command.Declaration.Type, family.models.Profile)
	if err != nil {
		return err
	}
	family.paths[command.TypeKey] = file
	view, err := family.planCommand(command)
	if err != nil {
		return fmt.Errorf("%s: %w", command.Declaration.Type.Identity(), err)
	}
	if err := family.reserveExports(file, command.TypeKey, view.exportNames()); err != nil {
		return err
	}
	if _, exists := family.views[file]; exists {
		return fmt.Errorf("TypeScript command output collision: %s", file)
	}
	family.views[file] = view
	return nil
}

func (view tsCommand) exportNames() []string {
	names := []string{view.Name, "I" + view.Name}
	if len(view.Rules) > 0 {
		names = append(names, view.Name+"Validator")
	}
	return names
}

func (family tsCommandFamily) render() ([]typescriptOutput, error) {
	barrels, err := family.planBarrels()
	if err != nil {
		return nil, err
	}
	modelOutputs, err := renderTypeScriptModels(&family.models)
	if err != nil {
		return nil, err
	}
	outputs := commandModelFiles(modelOutputs)
	commandOutputs, err := family.renderCommands()
	if err != nil {
		return nil, err
	}
	outputs = append(outputs, commandOutputs...)
	for directory, names := range barrels {
		outputs = append(outputs, typescriptOutput{path.Join(directory, "index.ts"), renderCommandBarrel(names)})
	}
	sort.Slice(outputs, func(i, j int) bool { return outputs[i].path < outputs[j].path })
	return outputs, nil
}

// planBarrels preflights the complete command/model/barrel layout before rendering files.
func (family tsCommandFamily) planBarrels() (map[string][]string, error) {
	barrels := map[string][]string{}
	files := []string{}
	for _, node := range family.models.Types {
		files = append(files, family.paths[node.Key])
	}
	for file := range family.views {
		files = append(files, file)
	}
	for _, file := range files {
		directory := path.Dir(file)
		barrels[directory] = append(barrels[directory], strings.TrimSuffix(path.Base(file), ".ts"))
	}
	for directory := range barrels {
		files = append(files, path.Join(directory, "index.ts"))
	}
	if err := validateCommandPaths(files); err != nil {
		return nil, err
	}
	return barrels, nil
}

func commandModelFiles(modelOutputs []typescriptOutput) []typescriptOutput {
	var outputs []typescriptOutput
	for _, output := range modelOutputs {
		if path.Base(output.path) != "index.ts" {
			outputs = append(outputs, output)
		}
	}
	return outputs
}

func (family tsCommandFamily) renderCommands() ([]typescriptOutput, error) {
	tmpl, err := template.New("command").Parse(commandTemplate)
	if err != nil {
		return nil, err
	}
	var outputs []typescriptOutput
	for file, view := range family.views {
		var buffer bytes.Buffer
		if err := tmpl.Execute(&buffer, view); err != nil {
			return nil, err
		}
		outputs = append(outputs, typescriptOutput{file, buffer.Bytes()})
	}
	return outputs, nil
}

func renderCommandBarrel(names []string) []byte {
	sort.Strings(names)
	var buffer strings.Builder
	buffer.WriteString("// Code generated by arc-gen TypeScript commands; DO NOT EDIT.\n")
	for _, name := range names {
		fmt.Fprintf(&buffer, "export * from './%s';\n", name)
	}
	return []byte(buffer.String())
}

type commandPaths struct {
	files, directories map[string]string
}

func validateCommandPaths(files []string) error {
	sort.Strings(files)
	layout := commandPaths{files: map[string]string{}, directories: map[string]string{}}
	for _, file := range files {
		if err := layout.add(file); err != nil {
			return err
		}
	}
	return layout.validateDirectories()
}

func (layout commandPaths) add(file string) error {
	folded := strings.ToLower(file)
	if previous, exists := layout.files[folded]; exists {
		return fmt.Errorf("TypeScript output collision: %s and %s", previous, file)
	}
	layout.files[folded] = file
	for directory := path.Dir(file); directory != "."; directory = path.Dir(directory) {
		key := strings.ToLower(directory)
		if previous, exists := layout.directories[key]; exists && previous != directory {
			return fmt.Errorf("TypeScript directory case collision: %s and %s", previous, directory)
		}
		layout.directories[key] = directory
	}
	return nil
}

func (layout commandPaths) validateDirectories() error {
	for directory := range layout.directories {
		if _, exists := layout.files[directory]; exists {
			return fmt.Errorf("TypeScript file/directory collision: %s", directory)
		}
	}
	return nil
}

func (family tsCommandFamily) planCommand(command CommandDescriptor) (tsCommand, error) {
	view, err := initialCommandView(command, family.endpoints)
	if err != nil {
		return view, err
	}
	imports := prepareCommandImports(view.Name)
	if err := appendCommandRules(&view, command.Fields); err != nil {
		return view, err
	}
	if len(view.Rules) > 0 {
		imports.validator = imports.symbols.add("@cratis/arc/commands", "CommandValidator", true)
	}
	node := TypeDescriptor{Key: command.TypeKey, Name: command.Declaration.Type, Kind: "model", Fields: append([]FieldDescriptor(nil), command.Fields...)}
	if err := planCommandResponse(command, &view, &node); err != nil {
		return view, err
	}
	model, err := planModelUsingImports(node, family.nodes, family.paths, imports.symbols, false)
	if err != nil {
		return view, err
	}
	imports.apply(&view, model.Imports)
	applyCommandProperties(&view, command, model.Properties)
	return view, nil
}

func initialCommandView(command CommandDescriptor, endpoints []metadata.Endpoint) (tsCommand, error) {
	identity := command.Declaration.Type.Identity()
	view := tsCommand{Name: command.Declaration.Type.Name, Identity: tsQuote(identity), ResponseConstructor: "Object"}
	view.Route = commandRoute(identity, endpoints)
	if view.Route == "" {
		return view, fmt.Errorf("missing finalized command endpoint")
	}
	roles := command.Roles
	if roles == nil {
		roles = []string{}
	}
	data, err := json.Marshal(roles)
	if err != nil {
		return view, err
	}
	view.Roles = string(data)
	return viewWithCommandSeverity(view, command.Declaration.BlockOnValidationSeverity)
}

func commandRoute(identity string, endpoints []metadata.Endpoint) string {
	var route string
	for _, endpoint := range endpoints {
		if isCommandExecutionEndpoint(endpoint, identity) {
			route = tsQuote(endpoint.Path)
		}
	}
	return route
}

func isCommandExecutionEndpoint(endpoint metadata.Endpoint, identity string) bool {
	return endpoint.Identity == identity && endpoint.Method == "POST" && !endpoint.ValidateOnly
}

func viewWithCommandSeverity(view tsCommand, severity *validation.Severity) (tsCommand, error) {
	if severity == nil {
		return view, nil
	}
	if *severity < validation.Unknown || *severity > validation.Error {
		return view, fmt.Errorf("unsupported command severity")
	}
	view.Severity = strconv.Itoa(int(*severity))
	view.Warnings = *severity <= validation.Warning
	return view, nil
}

type commandImports struct {
	symbols                                                *tsImports
	base, descriptor, fields, hook, setValues, clearValues tsImport
	validator                                              tsImport
}

func prepareCommandImports(name string) commandImports {
	symbols := &tsImports{requests: map[tsImport]bool{}, aliases: map[tsImport]string{}, own: name, reserved: []string{"I" + name, name + "Validator"}}
	return commandImports{
		symbols:     symbols,
		base:        symbols.add("@cratis/arc/commands", "Command", true),
		descriptor:  symbols.add("@cratis/arc/reflection", "PropertyDescriptor", true),
		fields:      symbols.add("@cratis/fundamentals", "Fields", true),
		hook:        symbols.add("@cratis/arc.react/commands", "useCommand", true),
		setValues:   symbols.add("@cratis/arc.react/commands", "SetCommandValues", false),
		clearValues: symbols.add("@cratis/arc.react/commands", "ClearCommandValues", false),
	}
}

func (imports commandImports) apply(view *tsCommand, lines []string) {
	aliases := imports.symbols.aliases
	view.Imports = lines
	view.Command, view.Validator, view.Descriptor, view.Fields = aliases[imports.base], aliases[imports.validator], aliases[imports.descriptor], aliases[imports.fields]
	view.Hook, view.SetValues, view.ClearValues = aliases[imports.hook], aliases[imports.setValues], aliases[imports.clearValues]
}

func appendCommandRules(view *tsCommand, fields []FieldDescriptor) error {
	for _, field := range fields {
		if err := appendCommandFieldRules(view, field); err != nil {
			return err
		}
	}
	return nil
}

func appendCommandFieldRules(view *tsCommand, field FieldDescriptor) error {
	if commandReserved(field.Name) {
		return fmt.Errorf("wire field %q collides with command runtime", field.Name)
	}
	if field.HasDefault {
		return fmt.Errorf("command defaults require an explicit portable wire-value contract")
	}
	for _, rule := range field.Rules {
		line, err := commandRule(field, rule)
		if err != nil {
			return err
		}
		view.Rules = append(view.Rules, line)
	}
	return nil
}

func planCommandResponse(command CommandDescriptor, view *tsCommand, node *TypeDescriptor) error {
	switch command.ResponseKind {
	case "none":
		if command.Response != nil {
			return fmt.Errorf("no-response command contains response metadata")
		}
	case "value":
		if !supportedCommandResponse(command.Response) {
			return fmt.Errorf("unsupported or missing finalized response metadata")
		}
		view.Enumerable = command.Response.Kind == "array"
		node.Fields = append(node.Fields, FieldDescriptor{Name: "__arcResponse", Type: *command.Response})
	default:
		return fmt.Errorf("unsupported finalized response kind %q (no implicit any)", command.ResponseKind)
	}
	return nil
}

func supportedCommandResponse(response *WireType) bool {
	if response == nil || response.Kind == "record" {
		return false
	}
	return !response.Nullable || response.Kind == "array"
}

func applyCommandProperties(view *tsCommand, command CommandDescriptor, properties []tsProperty) {
	if command.Response != nil {
		response := properties[len(properties)-1]
		// Pinned C# uses the element generic even for lists. Retain that annotation
		// mismatch; enumerable constructor metadata still hydrates a runtime list.
		view.Response = strings.TrimSuffix(response.Type, "[]")
		view.ResponseConstructor = response.Constructor
		properties = properties[:len(properties)-1]
	}
	for index, property := range properties {
		view.Properties = append(view.Properties, newCommandProperty(command.Fields[index], property, index))
	}
}

func newCommandProperty(field FieldDescriptor, property tsProperty, index int) tsCommandProperty {
	optional := field.Optional || field.Type.Nullable
	accessType := property.Type
	if optional {
		accessType += " | undefined"
	}
	return tsCommandProperty{tsProperty: property, WireName: tsQuote(field.Name), Backing: "_value" + strconv.Itoa(index), AccessType: accessType, Optional: optional}
}

func commandReserved(name string) bool {
	if strings.HasPrefix(name, "_") {
		return true
	}
	switch name {
	case "constructor", "prototype", "__proto__", "route", "commandName", "validation", "roles", "propertyDescriptors", "requestParameters", "treatWarningsAsErrors", "blockOnValidationSeverity", "hasChanges", "execute", "validate", "validateClientSide", "clear", "revertChanges", "propertyChanged", "onPropertyChanged", "setInitialValues", "setInitialValuesFromCurrentValues", "setMicroservice", "setApiBasePath", "setOrigin", "setHttpHeadersCallback", "buildPayload", "validateRequiredProperties", "filterValidationResultsBySeverity", "buildHeaders", "performRequest", "updateHasChanges":
		return true
	}
	return false
}

func commandRule(field FieldDescriptor, rule validation.RuleDescriptor) (string, error) {
	if strings.Contains(rule.Message, "{PropertyName}") {
		return "", fmt.Errorf("field %q: client message substitution has no portable server equivalent", field.Name)
	}
	if !portableCommandRule(rule, field) {
		return "", fmt.Errorf("field %q: rule requires unsupported server-only/optional/concept semantics", field.Name)
	}
	kind := commandRuleKind(field.Type)
	if err := validateCommandRule(field, rule, kind); err != nil {
		return "", err
	}
	return renderCommandRule(field, rule), nil
}

func portableCommandRule(rule validation.RuleDescriptor, field FieldDescriptor) bool {
	return !rule.ServerOnly && !rule.Optional && !rule.Concept && rule.Property == field.Name
}

func commandRuleKind(wire WireType) string {
	switch wire.Kind {
	case "array":
		return "collection"
	case "string", "number", "boolean", "collection":
		return wire.Kind
	default:
		return "object"
	}
}

func validateCommandRule(field FieldDescriptor, rule validation.RuleDescriptor, kind string) error {
	data, err := json.Marshal([]validation.RuleDescriptor{rule})
	if err != nil {
		return err
	}
	if _, err := validation.ParseRules(string(data), field.Name, kind); err != nil {
		return err
	}
	if !supportedClientCommandRule(rule) {
		return fmt.Errorf("field %q: unsupported client portable rule %q", field.Name, rule.Name)
	}
	if rule.Name == "notEmpty" && !supportsCommandNotEmpty(kind) {
		return fmt.Errorf("field %q: notEmpty requires proved string/collection semantics", field.Name)
	}
	return nil
}

// Bounded rules with paired semantic fixtures. Format and regex projections
// remain diagnostic until their cross-language corpus is delivered.
func supportedClientCommandRule(rule validation.RuleDescriptor) bool {
	switch rule.Name {
	case "notNull", "notEmpty", "minLength", "maxLength", "length", "greaterThan", "greaterThanOrEqual", "lessThan", "lessThanOrEqual":
		return true
	}
	return false
}

func supportsCommandNotEmpty(kind string) bool {
	return kind == "string" || kind == "collection"
}

func renderCommandRule(field FieldDescriptor, rule validation.RuleDescriptor) string {
	var arguments []string
	for _, argument := range rule.Arguments {
		arguments = append(arguments, string(argument))
	}
	line := "this.ruleFor(c => c[" + tsQuote(field.Name) + "])." + rule.Name + "(" + strings.Join(arguments, ", ") + ").withMessage(" + tsQuote(rule.Message) + ")"
	if rule.Severity != nil {
		line += ".withSeverity(" + strconv.Itoa(int(*rule.Severity)) + ")"
	}
	return line + ";"
}
