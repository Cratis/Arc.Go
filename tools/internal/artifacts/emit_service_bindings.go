// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"strings"

	di "github.com/cratis/fundamentals.go/dependencyinjection"
	bt "github.com/cratis/fundamentals.go/dependencyinjection/bindingtypes"
)

const serviceDIPath = "github.com/cratis/fundamentals.go/dependencyinjection"

func (e *emitter) emitServices(plan *serviceBindingsPlan) {
	if plan == nil {
		return
	}
	registrar := e.unique("arcRegistrar")
	catalog := e.unique("arcCatalog")
	resolver := e.unique("arcResolver")
	diName := e.imp(serviceDIPath)
	e.line("// RegisterServices registers deferred constructor services separately from artifacts.")
	e.line("// Existing lifetimes are caller attestations; Catalog, when available, checks presence only.")
	e.line("// No factory runs here. Errors propagate unchanged; discard partial composition after an error.")
	e.line("func RegisterServices(%s %s.Registrar) error {", registrar, diName)
	e.line("if %s == nil { return %s.ErrInvalidRegistration }", registrar, diName)
	bindings := serviceBindingEmitter{emitter: e, registrar: registrar, resolver: resolver, diName: diName}
	bindings.emitExistingServices(catalog, plan.existing)
	for _, binding := range plan.plan.Bindings {
		bindings.emitServiceBinding(binding)
	}
	e.line("return nil\n}")
}

type serviceBindingEmitter struct {
	*emitter
	registrar string
	resolver  string
	diName    string
}

func (e serviceBindingEmitter) emitExistingServices(catalog string, registrations []bt.Registration) {
	if len(registrations) == 0 {
		return
	}
	e.line("if %s, ok := %s.(%s.Catalog); ok {", catalog, e.registrar, e.diName)
	for _, existing := range registrations {
		e.line("if !%s.Contains(%s.KeyFor[%s]()) { return %s.Errorf(\"arc-gen: Existing key %%s is absent: %%w\", %s.KeyFor[%s](), %s.ErrMissing) }", catalog, e.diName, e.typ(existing.Service), e.imp("fmt"), e.diName, e.typ(existing.Service), e.diName)
	}
	e.line("}")
}

func (e serviceBindingEmitter) emitServiceBinding(binding bt.Binding) {
	if binding.Action == bt.RetainExisting {
		return
	}
	if binding.Forward != nil {
		e.emitForwardedService(binding)
		return
	}
	e.emitConstructedService(binding)
}

func serviceLifetimeName(lifetime di.Lifetime) string {
	return map[di.Lifetime]string{di.Singleton: "Singleton", di.Scoped: "Scoped", di.Transient: "Transient"}[lifetime]
}

func (e serviceBindingEmitter) emitForwardedService(binding bt.Binding) {
	lifetime := serviceLifetimeName(binding.Lifetime)
	e.line("if %s := %s.BindBorrowed(%s, %s.%s, func(%s %s.Context, %s %s.Resolver) (%s, error) {", e.err, e.diName, e.registrar, e.diName, lifetime, e.ctx, e.imp("context"), e.resolver, e.diName, e.typ(binding.Service))
	e.line("return %s.Resolve[%s](%s, %s)", e.diName, e.typ(binding.Forward), e.ctx, e.resolver)
	e.line("}, %s.KeyFor[%s]()); %s != nil { return %s }", e.diName, e.typ(binding.Forward), e.err, e.err)
}

func (e serviceBindingEmitter) emitConstructedService(binding bt.Binding) {
	function := binding.Constructor.Name()
	if pkg := binding.Constructor.Pkg(); pkg != e.analysis.pkg.Types {
		function = e.imp(pkg.Path()) + "." + function
	}
	arguments := make([]string, len(binding.Arguments))
	for i := range arguments {
		arguments[i] = e.unique("arcDependency")
	}
	arity := len(arguments)
	if arity >= 1 && arity <= 4 {
		e.emitTypedServiceFactory(binding, arguments)
	} else {
		e.emitResolvingServiceFactory(binding, arguments)
	}
	call := arguments
	if binding.PassContext {
		call = append([]string{e.ctx}, arguments...)
	}
	suffix := ", nil"
	if binding.ReturnsError {
		suffix = ""
	}
	e.line("return %s(%s)%s", function, strings.Join(call, ", "), suffix)
	tail := e.serviceDependencyKeyTail(binding)
	e.line("}%s); %s != nil { return %s }", tail, e.err, e.err)
}

func (e serviceBindingEmitter) emitTypedServiceFactory(binding bt.Binding, arguments []string) {
	adapter := []string{"", "BindFunc1", "BindFunc2", "BindFunc3", "BindFunc4"}[len(arguments)]
	lifetime := serviceLifetimeName(binding.Lifetime)
	e.line("if %s := %s.%s(%s, %s.%s, func(%s %s.Context,", e.err, e.diName, adapter, e.registrar, e.diName, lifetime, e.ctx, e.imp("context"))
	for i, argument := range arguments {
		e.line("%s %s,", argument, e.typ(binding.Arguments[i]))
	}
	e.line(") (%s, error) {", e.typ(binding.Service))
}

func (e serviceBindingEmitter) emitResolvingServiceFactory(binding bt.Binding, arguments []string) {
	lifetime := serviceLifetimeName(binding.Lifetime)
	e.line("if %s := %s.Bind(%s, %s.%s, func(%s %s.Context, %s %s.Resolver) (%s, error) {", e.err, e.diName, e.registrar, e.diName, lifetime, e.ctx, e.imp("context"), e.resolver, e.diName, e.typ(binding.Service))
	for i, argument := range arguments {
		e.line("%s, %s := %s.Resolve[%s](%s, %s)", argument, e.err, e.diName, e.typ(binding.Arguments[i]), e.ctx, e.resolver)
		e.line("if %s != nil { var %s %s; return %s, %s }", e.err, e.zero, e.typ(binding.Service), e.zero, e.err)
	}
}

func (e serviceBindingEmitter) serviceDependencyKeyTail(binding bt.Binding) string {
	if len(binding.Arguments) <= 4 || len(binding.Dependencies) == 0 {
		return ""
	}
	var keys []string
	for _, key := range binding.Dependencies {
		keys = append(keys, e.diName+".KeyFor["+e.typ(key)+"]()")
	}
	return ", " + strings.Join(keys, ", ")
}
