// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"flag"
	"go/ast"
	"go/constant"
	"go/types"
	"strings"

	goanalysis "golang.org/x/tools/go/analysis"
)

// ReadModelWriteDiagnostic identifies a write to a Chronicle-backed read model.
const ReadModelWriteDiagnostic = "ARCCHR0041"

// ReadModelWriteAnalyzer reports application code that writes a Chronicle-backed
// read model through the MongoDB driver. A projection or reducer is the only
// writer of such a model; arcmongodb.Collection has no write method at all, so a
// write has to go through the driver's own collection.
//
// A type is a Chronicle-backed read model when a package registers it with
// chronicle.RegisterReadModel, RegisterReducer or RegisterReducerHandlers (the
// fact travels to every package that imports the registering one), or when it is
// named by the -models flag. A write is reported when a typed document argument
// of InsertOne, InsertMany, ReplaceOne or FindOneAndReplace is such a type, or
// when any write is made on db.Collection("name") with a name from -collections.
var ReadModelWriteAnalyzer = newReadModelWriteAnalyzer()

type readModelFact struct{}

func (*readModelFact) AFact()         {}
func (*readModelFact) String() string { return "chronicleReadModel" }

type readModelWrites struct {
	models      map[string]bool
	collections map[string]bool
}

func newReadModelWriteAnalyzer() *goanalysis.Analyzer {
	var models, collections string
	flags := flag.NewFlagSet("arcreadmodelwrites", flag.ContinueOnError)
	flags.StringVar(&models, "models", "", "comma-separated import/path.Type names of read models registered outside the analyzed packages")
	flags.StringVar(&collections, "collections", "", "comma-separated names of read model collections, for writes the document type cannot identify")
	return &goanalysis.Analyzer{
		Name:      "arcreadmodelwrites",
		Doc:       "report ARCCHR0041 when application code writes a Chronicle-backed read model through the MongoDB driver",
		Flags:     *flags,
		FactTypes: []goanalysis.Fact{new(readModelFact)},
		Run: func(pass *goanalysis.Pass) (any, error) {
			return runReadModelWrites(pass, readModelWrites{models: nameSet(models), collections: nameSet(collections)}), nil
		},
	}
}

func nameSet(list string) map[string]bool {
	result := map[string]bool{}
	for _, item := range strings.Split(list, ",") {
		if item = strings.TrimSpace(item); item != "" {
			result[item] = true
		}
	}
	return result
}

// Each of these takes the document it writes at the given argument position.
var typedWrites = map[string]int{"InsertOne": 1, "InsertMany": 1, "ReplaceOne": 2, "FindOneAndReplace": 2}

var untypedWrites = map[string]bool{
	"UpdateOne": true, "UpdateMany": true, "DeleteOne": true, "DeleteMany": true, "FindOneAndUpdate": true,
	"FindOneAndDelete": true, "BulkWrite": true, "Drop": true, "Rename": true,
}

var registrations = map[string]int{"RegisterReadModel": 0, "RegisterReducer": 1, "RegisterReducerHandlers": 0}

type readModelWriteScan struct {
	pass       *goanalysis.Pass
	configured readModelWrites
	local      map[*types.TypeName]bool
}

func runReadModelWrites(pass *goanalysis.Pass, configured readModelWrites) any {
	scan := readModelWriteScan{pass: pass, configured: configured, local: map[*types.TypeName]bool{}}
	for _, file := range pass.Files {
		ast.Inspect(file, scan.recordRegistration)
	}
	for _, file := range pass.Files {
		if !ast.IsGenerated(file) {
			ast.Inspect(file, scan.checkWrite)
		}
	}
	return nil
}

func (scan readModelWriteScan) recordRegistration(node ast.Node) bool {
	call, ok := node.(*ast.CallExpr)
	if !ok {
		return true
	}
	model := registeredModel(scan.pass, call)
	if model == nil {
		return true
	}
	scan.local[model] = true
	if model.Pkg() == scan.pass.Pkg {
		scan.pass.ExportObjectFact(model, new(readModelFact))
	}
	return true
}

func (scan readModelWriteScan) checkWrite(node ast.Node) bool {
	call, ok := node.(*ast.CallExpr)
	if !ok {
		return true
	}
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || !isDriverCollection(scan.pass, selector) {
		return true
	}
	method := selector.Sel.Name
	if model := scan.writtenModel(call, method); model != nil {
		report(scan.pass, call, method, model.Name())
		return true
	}
	if isCollectionWrite(method) {
		scan.checkCollectionWrite(call, selector)
	}
	return true
}

func (scan readModelWriteScan) writtenModel(call *ast.CallExpr, method string) *types.TypeName {
	position, typed := typedWrites[method]
	if !typed || position >= len(call.Args) {
		return nil
	}
	name := documentTypeName(scan.pass.TypesInfo.TypeOf(call.Args[position]))
	if name != nil && scan.isBacked(name) {
		return name
	}
	return nil
}

func isCollectionWrite(method string) bool {
	_, typed := typedWrites[method]
	return typed || untypedWrites[method]
}

func (scan readModelWriteScan) checkCollectionWrite(call *ast.CallExpr, selector *ast.SelectorExpr) {
	name := collectionName(scan.pass, selector.X)
	if name != "" && scan.configured.collections[name] {
		report(scan.pass, call, selector.Sel.Name, name)
	}
}

func (scan readModelWriteScan) isBacked(name *types.TypeName) bool {
	return scan.local[name] || scan.configured.models[qualified(name)] || scan.pass.ImportObjectFact(name, new(readModelFact))
}

func documentTypeName(t types.Type) *types.TypeName {
	for {
		switch value := types.Unalias(t).(type) {
		case *types.Pointer:
			t = value.Elem()
		case *types.Slice:
			t = value.Elem()
		case *types.Named:
			return value.Obj()
		default:
			return nil
		}
	}
}

func report(pass *goanalysis.Pass, call *ast.CallExpr, method, model string) {
	pass.Report(goanalysis.Diagnostic{
		Pos:      call.Pos(),
		Category: ReadModelWriteDiagnostic,
		Message: ReadModelWriteDiagnostic + ": " + method + " writes to read model " + model +
			", which only its Chronicle projection or reducer may change; append an event instead",
	})
}

func qualified(name *types.TypeName) string {
	if name.Pkg() == nil {
		return name.Name()
	}
	return name.Pkg().Path() + "." + name.Name()
}

// registeredModel finds the read model type argument of a Chronicle registration call.
func registeredModel(pass *goanalysis.Pass, call *ast.CallExpr) *types.TypeName {
	identifier := registrationIdentifier(call.Fun)
	if identifier == nil {
		return nil
	}
	position, registers := registrationModelPosition(pass.TypesInfo.Uses[identifier])
	if !registers {
		return nil
	}
	instance, instantiated := pass.TypesInfo.Instances[identifier]
	if !instantiated || position >= instance.TypeArgs.Len() {
		return nil
	}
	if named, ok := types.Unalias(instance.TypeArgs.At(position)).(*types.Named); ok {
		return named.Obj()
	}
	return nil
}

func registrationIdentifier(expr ast.Expr) *ast.Ident {
	function := ast.Unparen(expr)
	switch value := function.(type) {
	case *ast.IndexExpr:
		function = value.X
	case *ast.IndexListExpr:
		function = value.X
	}
	switch value := function.(type) {
	case *ast.Ident:
		return value
	case *ast.SelectorExpr:
		return value.Sel
	default:
		return nil
	}
}

func registrationModelPosition(object types.Object) (int, bool) {
	function, ok := object.(*types.Func)
	if !ok || function.Pkg() == nil {
		return 0, false
	}
	if !strings.HasSuffix(function.Pkg().Path(), "chronicle.go") {
		return 0, false
	}
	position, registers := registrations[function.Name()]
	return position, registers
}

// isDriverCollection recognizes a method called on the MongoDB driver's Collection.
func isDriverCollection(pass *goanalysis.Pass, selector *ast.SelectorExpr) bool {
	selection := pass.TypesInfo.Selections[selector]
	if selection == nil || selection.Kind() != types.MethodVal {
		return false
	}
	receiver := selection.Recv()
	if pointer, ok := types.Unalias(receiver).(*types.Pointer); ok {
		receiver = pointer.Elem()
	}
	named, ok := types.Unalias(receiver).(*types.Named)
	if !ok || named.Obj().Name() != "Collection" {
		return false
	}
	pkg := named.Obj().Pkg()
	if pkg == nil {
		return false
	}
	path := pkg.Path()
	return strings.Contains(path, "go.mongodb.org/mongo-driver") && strings.HasSuffix(path, "/mongo")
}

// collectionName returns the constant name in db.Collection("name") when that is the receiver.
func collectionName(pass *goanalysis.Pass, receiver ast.Expr) string {
	call, ok := ast.Unparen(receiver).(*ast.CallExpr)
	if !ok || len(call.Args) == 0 {
		return ""
	}
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "Collection" {
		return ""
	}
	value := pass.TypesInfo.Types[call.Args[0]].Value
	if value == nil || value.Kind() != constant.String {
		return ""
	}
	return constant.StringVal(value)
}
