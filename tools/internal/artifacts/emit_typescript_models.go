// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"text/template"

	"github.com/cratis/arc.go/metadata"
)

// This renderer deliberately has no publisher and does not claim command/query
// output. Later emitters can share the validated layout and constructor planning.
type typescriptOutput struct {
	path    string
	content []byte
}

type tsProperty struct {
	Name, Type, Constructor, Decorator, Marker string
	Enumerable                                 bool
}
type tsModel struct {
	Name, Base, DerivedID string
	Imports               []string
	Properties            []tsProperty
	Members               []EnumMember
	Enum                  bool
	AllFlags              string
}

//go:embed templates/model.ts.tmpl
var modelTemplate string

var tsIdentifier = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)

func tsName(name string) bool {
	if !tsIdentifier.MatchString(name) {
		return false
	}
	switch name {
	case "Symbol", "String", "Number", "Boolean", "Object", "Date", "Record", "break", "case", "catch", "class", "const", "continue", "debugger", "default", "delete", "do", "else", "enum", "export", "extends", "false", "finally", "for", "function", "if", "import", "in", "instanceof", "new", "null", "return", "super", "switch", "this", "throw", "true", "try", "typeof", "var", "void", "while", "with", "yield", "let", "static", "implements", "interface", "package", "private", "protected", "public", "await", "eval", "arguments", "number", "string", "boolean", "any", "unknown", "never", "object", "undefined":
		return false
	}
	return true
}

var derivedIdentifier = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func modelPath(name metadata.TypeName, profile ApplicationProfile) (string, error) {
	if !tsName(name.Name) || name.Name == "index" {
		return "", fmt.Errorf("invalid TypeScript export name %q", name.Name)
	}
	folder, segments := modelNamespacePath(name.Namespace, profile)
	for _, segment := range segments {
		if !tsIdentifier.MatchString(segment) {
			return "", fmt.Errorf("unsafe TypeScript namespace segment %q", segment)
		}
	}
	suffix := ".ts"
	if profile.TypeScript.ProxyFileSuffix {
		suffix = ".proxy.ts"
	}
	result := path.Join(append([]string{folder}, append(segments, name.Name+suffix)...)...)
	if !safeRelative(result) {
		return "", fmt.Errorf("unsafe TypeScript model path %q", result)
	}
	return result, nil
}

func modelNamespacePath(namespace string, profile ApplicationProfile) (string, []string) {
	root := selectModelNamespaceRoot(namespace, profile.TypeScript.NamespaceRoots)
	if root.Namespace != "" {
		remaining := strings.TrimPrefix(strings.TrimPrefix(namespace, root.Namespace), ".")
		return root.Folder, splitModelNamespace(remaining)
	}
	segments := splitModelNamespace(namespace)
	skip := profile.routeOptions().SegmentsToSkip
	if profile.TypeScript.SegmentsToSkip != nil {
		skip = *profile.TypeScript.SegmentsToSkip
	}
	return "", segments[min(skip, len(segments)):]
}

func selectModelNamespaceRoot(namespace string, roots []NamespaceRoot) NamespaceRoot {
	var selected NamespaceRoot
	for _, root := range roots {
		if len(root.Namespace) <= len(selected.Namespace) {
			continue
		}
		if namespace == root.Namespace || strings.HasPrefix(namespace, root.Namespace+".") {
			selected = root
		}
	}
	return selected
}

func splitModelNamespace(namespace string) []string {
	if namespace == "" {
		return nil
	}
	return strings.Split(namespace, ".")
}

// renderTypeScriptModels returns a complete, deterministic in-memory model plan,
// or no output on any failure. It accepts only the normalized shared wire graph.
// Filesystem ownership/publication and full proxy families are intentionally absent.
func renderTypeScriptModels(graph *Graph) ([]typescriptOutput, error) {
	if !supportsModelGraph(graph) {
		return nil, fmt.Errorf("unsupported model graph format")
	}
	if err := validateProfile(graph.Profile); err != nil {
		return nil, err
	}
	if !supportsModelProfile(graph.Profile.TypeScript) {
		return nil, fmt.Errorf("model renderer supports per-type classes only")
	}
	ordered := orderedTypeScriptModels(graph.Types)
	layout, err := planTypeScriptModelLayout(ordered, graph.Profile)
	if err != nil {
		return nil, err
	}
	if err := rejectConstructorCycles(ordered); err != nil {
		return nil, err
	}
	tmpl, err := template.New("model").Parse(modelTemplate)
	if err != nil {
		return nil, err
	}
	return layout.render(ordered, tmpl)
}

func supportsModelGraph(graph *Graph) bool {
	if graph == nil {
		return false
	}
	return graph.FormatVersion == GraphVersion || graph.FormatVersion == ContractGraphVersion
}

func supportsModelProfile(profile TypeScriptProfile) bool {
	return !profile.SourceGrouping && !profile.Interfaces && !profile.Library
}

func orderedTypeScriptModels(types []TypeDescriptor) []TypeDescriptor {
	ordered := make([]TypeDescriptor, 0, len(types))
	for _, node := range types {
		if node.TSIncluded == nil || *node.TSIncluded {
			ordered = append(ordered, node)
		}
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Key < ordered[j].Key })
	return ordered
}

type tsModelLayout struct {
	nodes       map[string]TypeDescriptor
	paths       map[string]string
	files       map[string]string
	directories map[string]string
	exports     map[string]string
	derivedIDs  map[string]string
}

func planTypeScriptModelLayout(ordered []TypeDescriptor, profile ApplicationProfile) (tsModelLayout, error) {
	layout := tsModelLayout{
		nodes: map[string]TypeDescriptor{}, paths: map[string]string{}, files: map[string]string{},
		directories: map[string]string{}, exports: map[string]string{}, derivedIDs: map[string]string{},
	}
	for _, node := range ordered {
		if err := layout.add(node, profile); err != nil {
			return tsModelLayout{}, err
		}
	}
	return layout, nil
}

func (layout tsModelLayout) add(node TypeDescriptor, profile ApplicationProfile) error {
	if err := layout.validateModel(node, profile); err != nil {
		return err
	}
	file, err := modelPath(node.Name, profile)
	if err != nil {
		return fmt.Errorf("%s: %w", node.Key, err)
	}
	if err := layout.reservePath(file, node.Key); err != nil {
		return err
	}
	if err := layout.reserveExports(file, node); err != nil {
		return err
	}
	if err := layout.reserveDerivedID(node); err != nil {
		return err
	}
	if len(node.Derivatives) != 0 {
		return fmt.Errorf("%s: interface derivative lists are not supported by the model renderer", node.Key)
	}
	layout.paths[node.Key], layout.nodes[node.Key] = file, node
	return nil
}

func (layout tsModelLayout) validateModel(node TypeDescriptor, profile ApplicationProfile) error {
	if node.Key == "" {
		return fmt.Errorf("model graph requires stable type keys")
	}
	if _, exists := layout.nodes[node.Key]; exists {
		return fmt.Errorf("duplicate model key %s", node.Key)
	}
	if node.Kind != "model" && node.Kind != "enum" {
		return fmt.Errorf("%s: unsupported model kind %q; custom codec/import mappings need executable wire evidence", node.Key, node.Kind)
	}
	if excluded(profile, node.Name.Identity()) {
		return fmt.Errorf("%s: model graph contains an excluded reachable type", node.Key)
	}
	return nil
}

func (layout tsModelLayout) reservePath(file, owner string) error {
	folded := strings.ToLower(file)
	if previous, exists := layout.files[folded]; exists {
		return fmt.Errorf("TypeScript output collision: %s and %s", previous, owner)
	}
	layout.files[folded] = owner
	for directory := path.Dir(file); directory != "."; directory = path.Dir(directory) {
		folded := strings.ToLower(directory)
		if previous, exists := layout.directories[folded]; exists && previous != directory {
			return fmt.Errorf("TypeScript directory case collision: %s and %s", previous, directory)
		}
		layout.directories[folded] = directory
	}
	return nil
}

func (layout tsModelLayout) reserveExports(file string, node TypeDescriptor) error {
	names := []string{node.Name.Name}
	if node.Kind == "enum" && node.Flags {
		names = append(names, "all"+node.Name.Name)
	}
	directory := strings.ToLower(path.Dir(file))
	for _, name := range names {
		export := directory + "/" + name
		if previous, exists := layout.exports[export]; exists {
			return fmt.Errorf("TypeScript barrel export collision: %s and %s", previous, node.Key)
		}
		layout.exports[export] = node.Key
	}
	return nil
}

func (layout tsModelLayout) reserveDerivedID(node TypeDescriptor) error {
	if node.DerivedID == "" {
		return nil
	}
	id := strings.ToLower(node.DerivedID)
	if !derivedIdentifier.MatchString(id) || id == "00000000-0000-0000-0000-000000000000" {
		return fmt.Errorf("%s: invalid derived UUID", node.Key)
	}
	if previous, exists := layout.derivedIDs[id]; exists {
		return fmt.Errorf("duplicate derived UUID: %s and %s", previous, node.Key)
	}
	layout.derivedIDs[id] = node.Key
	if node.Base == "" || node.Interface == "" {
		return fmt.Errorf("%s: polymorphic model requires an explicit concrete base and interface", node.Key)
	}
	return nil
}

func (layout tsModelLayout) render(ordered []TypeDescriptor, tmpl *template.Template) ([]typescriptOutput, error) {
	var outputs []typescriptOutput
	barrels := map[string][]string{}
	for _, node := range ordered {
		output, err := layout.renderModel(node, tmpl)
		if err != nil {
			return nil, err
		}
		outputs = append(outputs, output)
		directory := path.Dir(output.path)
		barrels[directory] = append(barrels[directory], strings.TrimSuffix(path.Base(output.path), ".ts"))
	}
	for directory, names := range barrels {
		outputs = append(outputs, typescriptOutput{path.Join(directory, "index.ts"), renderModelBarrel(names)})
	}
	sort.Slice(outputs, func(i, j int) bool { return outputs[i].path < outputs[j].path })
	if err := validateModelOutputPaths(outputs); err != nil {
		return nil, err
	}
	return outputs, nil
}

func (layout tsModelLayout) renderModel(node TypeDescriptor, tmpl *template.Template) (typescriptOutput, error) {
	view, err := planModel(node, layout.nodes, layout.paths)
	if err != nil {
		return typescriptOutput{}, fmt.Errorf("%s: %w", node.Key, err)
	}
	var buffer bytes.Buffer
	if err := tmpl.Execute(&buffer, view); err != nil {
		return typescriptOutput{}, err
	}
	return typescriptOutput{layout.paths[node.Key], buffer.Bytes()}, nil
}

func renderModelBarrel(names []string) []byte {
	sort.Strings(names)
	var buffer strings.Builder
	buffer.WriteString("// Code generated by arc-gen TypeScript models; DO NOT EDIT.\n")
	for _, name := range names {
		fmt.Fprintf(&buffer, "export * from './%s';\n", name)
	}
	return []byte(buffer.String())
}

func validateModelOutputPaths(outputs []typescriptOutput) error {
	// Barrels participate in the same file/case/directory preflight as models.
	allPaths, err := indexModelOutputPaths(outputs)
	if err != nil {
		return err
	}
	for _, output := range outputs {
		if directory := conflictingModelDirectory(output.path, allPaths); directory != "" {
			return fmt.Errorf("TypeScript file/directory collision: %s", directory)
		}
	}
	return nil
}

func indexModelOutputPaths(outputs []typescriptOutput) (map[string]string, error) {
	allPaths := map[string]string{}
	for _, output := range outputs {
		folded := strings.ToLower(output.path)
		if previous, exists := allPaths[folded]; exists {
			return nil, fmt.Errorf("TypeScript output collision: %s and %s", previous, output.path)
		}
		allPaths[folded] = output.path
	}
	return allPaths, nil
}

func conflictingModelDirectory(file string, files map[string]string) string {
	for directory := path.Dir(file); directory != "."; directory = path.Dir(directory) {
		if _, exists := files[strings.ToLower(directory)]; exists {
			return directory
		}
	}
	return ""
}

type tsImport struct {
	module, name string
}
type tsImports struct {
	requests map[tsImport]bool
	aliases  map[tsImport]string
	own      string
	reserved []string
}

func (i *tsImports) add(module, name string, value bool) tsImport {
	key := tsImport{module: module, name: name}
	i.requests[key] = i.requests[key] || value
	return key
}
func (i *tsImports) resolve() []string {
	used := map[string]bool{i.own: true, "Symbol": true, "String": true, "Number": true, "Boolean": true, "Object": true, "Date": true, "Record": true}
	for _, name := range i.reserved {
		used[name] = true
	}
	var lines []string
	for _, key := range i.sortedKeys() {
		alias := nextImportAlias(key.name, used)
		used[alias], i.aliases[key] = true, alias
		lines = append(lines, key.render(alias, i.requests[key]))
	}
	return lines
}

func (i *tsImports) sortedKeys() []tsImport {
	keys := make([]tsImport, 0, len(i.requests))
	for key := range i.requests {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(a, b int) bool {
		if keys[a].module != keys[b].module {
			return keys[a].module < keys[b].module
		}
		return keys[a].name < keys[b].name
	})
	return keys
}

func nextImportAlias(name string, used map[string]bool) string {
	alias := name
	for suffix := 2; used[alias]; suffix++ {
		alias = name + "_" + strconv.Itoa(suffix)
	}
	return alias
}

func (key tsImport) render(alias string, value bool) string {
	binding := key.name
	if alias != key.name {
		binding += " as " + alias
	}
	kind := ""
	if !value {
		kind = "type "
	}
	return "import " + kind + "{ " + binding + " } from " + tsQuote(key.module) + ";"
}

func tsQuote(value string) string { data, _ := json.Marshal(value); return string(data) }

func relativeModelImport(from, to string) (string, error) {
	rel, err := filepath.Rel(filepath.FromSlash(path.Dir(from)), filepath.FromSlash(strings.TrimSuffix(to, ".ts")))
	if err != nil {
		return "", err
	}
	rel = filepath.ToSlash(rel)
	if !strings.HasPrefix(rel, ".") {
		rel = "./" + rel
	}
	return rel, nil
}

func planModel(node TypeDescriptor, nodes map[string]TypeDescriptor, paths map[string]string) (tsModel, error) {
	imports := &tsImports{requests: map[tsImport]bool{}, aliases: map[tsImport]string{}, own: node.Name.Name}
	return planModelUsingImports(node, nodes, paths, imports, true)
}

// planModelUsingImports shares exact wire types and constructors with command
// planning. Commands register Fields explicitly because the pinned standard
// field decorator does not support accessors.
func planModelUsingImports(node TypeDescriptor, nodes map[string]TypeDescriptor, paths map[string]string, imports *tsImports, decorate bool) (tsModel, error) {
	view := tsModel{Name: node.Name.Name, Enum: node.Kind == "enum", DerivedID: strings.ToLower(node.DerivedID)}
	if view.Enum {
		return view.planEnum(node)
	}
	planner := tsModelPlanner{nodes: nodes, paths: paths, imports: imports, owner: node.Key}
	return planner.plan(view, node, decorate)
}

func (view tsModel) planEnum(node TypeDescriptor) (tsModel, error) {
	if !validEnumDescriptor(node) {
		return view, fmt.Errorf("invalid enum descriptor")
	}
	seen := map[string]bool{}
	var flags []string
	for _, member := range node.Members {
		value, err := parseTypeScriptEnumValue(member.Value, node.Flags)
		if err != nil {
			return view, err
		}
		if !validTypeScriptEnumMember(member.Name) || seen[member.Name] {
			return view, fmt.Errorf("invalid or duplicate enum member %q", member.Name)
		}
		seen[member.Name] = true
		emitted, access := typeScriptEnumMember(view.Name, member.Name, value)
		view.Members = append(view.Members, emitted)
		if value != 0 {
			flags = append(flags, access)
		}
	}
	if node.Flags {
		view.AllFlags = renderEnumFlags(flags)
	}
	return view, nil
}

func validEnumDescriptor(node TypeDescriptor) bool {
	return len(node.Fields) == 0 && len(node.Members) > 0 &&
		node.Base == "" && node.DerivedID == "" && node.Interface == ""
}

func parseTypeScriptEnumValue(text string, flags bool) (int64, error) {
	value, err := strconv.ParseInt(text, 10, 64)
	if err != nil || !fitsTypeScriptEnum(value, flags) {
		return 0, fmt.Errorf("enum value exceeds safe number/bitwise limits")
	}
	return value, nil
}

func fitsTypeScriptEnum(value int64, flags bool) bool {
	if flags {
		return value >= -2147483648 && value <= 2147483647
	}
	const maxSafeNumber = 9007199254740991
	return value >= -maxSafeNumber && value <= maxSafeNumber
}

func validTypeScriptEnumMember(name string) bool {
	return tsIdentifier.MatchString(name) && !reservedModelMember(name)
}

func reservedModelMember(name string) bool {
	switch name {
	case "constructor", "prototype", "__proto__":
		return true
	}
	return false
}

func typeScriptEnumMember(enum, name string, value int64) (EnumMember, string) {
	access := enum + "." + name
	if !tsName(name) {
		name = tsQuote(name)
		access = enum + "[" + name + "]"
	}
	return EnumMember{Name: name, Value: strconv.FormatInt(value, 10)}, access
}

func renderEnumFlags(flags []string) string {
	if len(flags) == 0 {
		return "0"
	}
	return strings.Join(flags, " | ")
}

type tsModelPlanner struct {
	nodes   map[string]TypeDescriptor
	paths   map[string]string
	imports *tsImports
	owner   string
}

func (planner tsModelPlanner) reference(key string, value bool) (tsImport, error) {
	target, exists := planner.nodes[key]
	if !exists {
		return tsImport{}, fmt.Errorf("missing referenced model %q", key)
	}
	module, err := relativeModelImport(planner.paths[planner.owner], planner.paths[key])
	if err != nil {
		return tsImport{}, err
	}
	return planner.imports.add(module, target.Name.Name, value), nil
}

func (planner tsModelPlanner) plan(view tsModel, node TypeDescriptor, decorate bool) (tsModel, error) {
	if len(node.Members) != 0 || node.Flags {
		return view, fmt.Errorf("invalid model descriptor")
	}
	fields, baseImport, err := planner.planInheritance(node)
	if err != nil {
		return view, err
	}
	decorators := planner.modelDecorators(len(fields) > 0 && decorate, node.DerivedID != "")
	properties, err := planner.planProperties(fields)
	if err != nil {
		return view, err
	}
	view.Imports = planner.imports.resolve()
	aliases := planner.imports.aliases
	if node.Base != "" {
		view.Base = aliases[baseImport]
	}
	for _, item := range properties {
		view.Properties = append(view.Properties, item.render(aliases, decorators.field))
	}
	decorators.applyDerived(&view, aliases)
	return view, nil
}

type tsModelDecorators struct{ field, derived tsImport }

func (planner tsModelPlanner) modelDecorators(fields, derived bool) tsModelDecorators {
	var decorators tsModelDecorators
	if fields {
		decorators.field = planner.imports.add("@cratis/fundamentals", "field", true)
	}
	if derived {
		decorators.derived = planner.imports.add("@cratis/fundamentals", "derivedType", true)
	}
	return decorators
}

func (decorators tsModelDecorators) applyDerived(view *tsModel, aliases map[tsImport]string) {
	if view.DerivedID != "" {
		view.DerivedID = aliases[decorators.derived] + "(" + tsQuote(view.DerivedID) + ")"
	}
}

func (planner tsModelPlanner) planInheritance(node TypeDescriptor) ([]FieldDescriptor, tsImport, error) {
	if node.Base == "" {
		return node.Fields, tsImport{}, nil
	}
	base := planner.nodes[node.Base]
	if !matchesModelBase(node, base) {
		return nil, tsImport{}, fmt.Errorf("derived model requires a matching declared base contract")
	}
	baseImport, err := planner.reference(node.Base, true)
	if err != nil {
		return nil, tsImport{}, err
	}
	fields, err := planLocalModelFields(node.Fields, base.Fields)
	return fields, baseImport, err
}

func matchesModelBase(node, base TypeDescriptor) bool {
	if node.Interface == "" || node.DerivedID == "" {
		return false
	}
	return base.Kind == "model" && base.Interface == node.Interface
}

func planLocalModelFields(all, parentFields []FieldDescriptor) ([]FieldDescriptor, error) {
	inherited := map[string]FieldDescriptor{}
	for _, field := range parentFields {
		inherited[field.Name] = field
	}
	var fields []FieldDescriptor
	for _, field := range all {
		parent, exists := inherited[field.Name]
		if !exists {
			fields = append(fields, field)
			continue
		}
		if !reflect.DeepEqual(parent, field) {
			return nil, fmt.Errorf("derived model changes base field %q", field.Name)
		}
		delete(inherited, field.Name)
	}
	if len(inherited) != 0 {
		return nil, fmt.Errorf("derived model omits base fields")
	}
	return fields, nil
}

type tsPlannedProperty struct {
	property  tsProperty
	typ, ctor tsImport
}

func (planner tsModelPlanner) planProperties(fields []FieldDescriptor) ([]tsPlannedProperty, error) {
	var properties []tsPlannedProperty
	seen := map[string]bool{}
	for _, field := range fields {
		if !validModelFieldName(field.Name) || seen[field.Name] {
			return nil, fmt.Errorf("invalid or duplicate wire field %q", field.Name)
		}
		seen[field.Name] = true
		item, err := planner.planProperty(field)
		if err != nil {
			return nil, err
		}
		properties = append(properties, item)
	}
	return properties, nil
}

func validModelFieldName(name string) bool {
	return name != "" && !reservedModelMember(name)
}

func (planner tsModelPlanner) planProperty(field FieldDescriptor) (tsPlannedProperty, error) {
	wire := field.Type
	property := tsProperty{Name: tsQuote(field.Name), Marker: "!"}
	if tsName(field.Name) {
		property.Name = field.Name
	}
	if field.Optional || wire.Nullable {
		property.Marker = "?"
	}
	if wire.Kind == "array" {
		if !supportedModelArrayElement(wire.Element) {
			return tsPlannedProperty{}, fmt.Errorf("field %q: nested/nullable collection elements lack supported hydration metadata", field.Name)
		}
		property.Enumerable = true
		wire = *wire.Element
	}
	item := tsPlannedProperty{property: property}
	err := planner.planPropertyType(&item, tsPropertyWireType{WireType: wire, fieldName: field.Name})
	return item, err
}

func supportedModelArrayElement(element *WireType) bool {
	if element == nil || element.Nullable {
		return false
	}
	return element.Kind != "array" && element.Kind != "record"
}

// tsPropertyWireType pairs the normalized wire type with the original field
// name for diagnostics, including when an array is planned through its element.
type tsPropertyWireType struct {
	WireType
	fieldName string
}

func (planner tsModelPlanner) planPropertyType(item *tsPlannedProperty, wire tsPropertyWireType) error {
	switch wire.Kind {
	case "string":
		item.property.Type, item.property.Constructor = "string", "String"
	case "boolean":
		item.property.Type, item.property.Constructor = "boolean", "Boolean"
	case "number":
		item.property.Type, item.property.Constructor = "number", "Number"
	case "Date":
		item.property.Type, item.property.Constructor = "Date", "Date"
	case "Guid", "DateOnly", "TimeOnly", "TimeSpan":
		item.typ = planner.imports.add("@cratis/fundamentals", wire.Kind, true)
		item.ctor = item.typ
	case "model", "enum":
		return planner.planReferenceProperty(item, wire)
	case "record":
		return planRecordProperty(item, wire)
	default:
		return fmt.Errorf("field %q: unsupported wire kind %q (no implicit any)", wire.fieldName, wire.Kind)
	}
	return nil
}

func (planner tsModelPlanner) planReferenceProperty(item *tsPlannedProperty, wire tsPropertyWireType) error {
	target := planner.nodes[wire.Target]
	if target.Kind != wire.Kind {
		return fmt.Errorf("field %q: missing or mismatched target %q", wire.fieldName, wire.Target)
	}
	typ, err := planner.reference(wire.Target, wire.Kind == "model")
	if err != nil {
		return err
	}
	item.typ = typ
	if wire.Kind == "enum" {
		item.property.Constructor = "Number"
	} else {
		item.ctor = typ
	}
	return nil
}

func planRecordProperty(item *tsPlannedProperty, wire tsPropertyWireType) error {
	element := wire.Element
	if element == nil || element.Nullable {
		return fmt.Errorf("field %q: unsupported dictionary values", wire.fieldName)
	}
	switch element.Kind {
	case "string", "number", "boolean":
		item.property.Type, item.property.Constructor = "Record<string, "+element.Kind+">", "Object"
		return nil
	default:
		return fmt.Errorf("field %q: dictionary requires primitive values", wire.fieldName)
	}
}

func (item tsPlannedProperty) render(aliases map[tsImport]string, fieldImport tsImport) tsProperty {
	property := item.property
	if item.typ.name != "" {
		property.Type = aliases[item.typ]
	}
	if item.ctor.name != "" {
		property.Constructor = aliases[item.ctor]
	}
	// Decorator names are planned too: local exports may be named field/derivedType.
	property.Decorator = aliases[fieldImport] + "(" + property.Constructor
	if property.Enumerable {
		property.Decorator += ", true"
		property.Type += "[]"
	}
	property.Decorator += ")"
	return property
}
