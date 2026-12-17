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

func runReadModelWrites(pass *goanalysis.Pass, configured readModelWrites) any {
	local := map[*types.TypeName]bool{}
	for _, file := range pass.Files {
		ast.Inspect(file, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok {
				if model := registeredModel(pass, call); model != nil {
					local[model] = true
					if model.Pkg() == pass.Pkg {
						pass.ExportObjectFact(model, new(readModelFact))
					}
				}
			}
			return true
		})
	}
	backed := func(t types.Type) *types.TypeName {
		for {
			switch value := types.Unalias(t).(type) {
			case *types.Pointer:
				t = value.Elem()
				continue
			case *types.Slice:
				t = value.Elem()
				continue
			case *types.Named:
				name := value.Obj()
				if local[name] || configured.models[qualified(name)] || pass.ImportObjectFact(name, new(readModelFact)) {
					return name
				}
			}
			return nil
		}
	}
	for _, file := range pass.Files {
		if ast.IsGenerated(file) {
			continue
		}
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
			if !ok || !isDriverCollection(pass, selector) {
				return true
			}
			method := selector.Sel.Name
			if position, typed := typedWrites[method]; typed && position < len(call.Args) {
				if model := backed(pass.TypesInfo.TypeOf(call.Args[position])); model != nil {
					report(pass, call, method, model.Name())
					return true
				}
			}
			if _, typed := typedWrites[method]; !typed && !untypedWrites[method] {
				return true
			}
			if name := collectionName(pass, selector.X); name != "" && configured.collections[name] {
				report(pass, call, method, name)
			}
			return true
		})
	}
	return nil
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
	function := ast.Unparen(call.Fun)
	switch value := function.(type) {
	case *ast.IndexExpr:
		function = value.X
	case *ast.IndexListExpr:
		function = value.X
	}
	var identifier *ast.Ident
	switch value := function.(type) {
	case *ast.Ident:
		identifier = value
	case *ast.SelectorExpr:
		identifier = value.Sel
	default:
		return nil
	}
	object, ok := pass.TypesInfo.Uses[identifier].(*types.Func)
	if !ok || object.Pkg() == nil || !strings.HasSuffix(object.Pkg().Path(), "chronicle.go") {
		return nil
	}
	position, registers := registrations[object.Name()]
	instance, instantiated := pass.TypesInfo.Instances[identifier]
	if !registers || !instantiated || position >= instance.TypeArgs.Len() {
		return nil
	}
	if named, ok := types.Unalias(instance.TypeArgs.At(position)).(*types.Named); ok {
		return named.Obj()
	}
	return nil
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
	if !ok || named.Obj().Name() != "Collection" || named.Obj().Pkg() == nil {
		return false
	}
	path := named.Obj().Pkg().Path()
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
