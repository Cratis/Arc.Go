// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"go/types"
	"strings"

	"github.com/cratis/arc.go/metadata"
)

type commandRegistration struct {
	command
	packageAlias    string
	receiverType    string
	handlingKeys    string
	preparationKeys string
}

func (e *emitter) emitCommand(c command) {
	if c.descriptor != nil {
		declaration := c.descriptor.Declaration
		c.d.name, c.d.path, c.d.auth, c.d.exclude, c.d.severity = declaration.Type.Name, declaration.Path, declaration.Authorization, declaration.ExcludeFromDiscovery, declaration.BlockOnValidationSeverity
	}
	cmd := e.imp(runtimePath + "/commands")
	validator := ""
	if e.verifiesEndpoints() && c.descriptor.PortableRules {
		validator = e.unique("arcValidator")
		e.emitPortableValidator(validator, e.imp(runtimePath+"/validation"), e.typ(c.receiver))
	}
	context := e.imp("context")
	ct := e.typ(c.receiver)
	hkeys := e.manifest(c.handle)
	pkeys := ""
	if c.provide != nil {
		pkeys = e.manifest(*c.provide)
	}
	out := cmd + ".NoResponse"
	if c.handle.output != nil {
		out = e.typ(c.handle.output)
	}
	registration := commandRegistration{command: c, packageAlias: cmd, receiverType: ct, handlingKeys: hkeys, preparationKeys: pkeys}
	e.line("if %s := %s.Register[%s](%s,", e.err, cmd, ct, e.builder)
	e.emitCommandInvocation(registration, context, out)
	e.emitCommandDeclaration(registration)
	response := e.commandResponse(c)
	if validator != "" {
		e.line("%s.WithValidator[%s](%s),", cmd, ct, validator)
	}
	if !e.emitCommandResponse(registration, response) {
		return
	}
	e.emitCommandExecutionOptions(registration)
	e.line("); %s != nil { return %s }", e.err, e.err)
}

func (e *emitter) emitPortableValidator(validator, validation, typ string) {
	e.line("%s, %s := %s.NewPortable[%s]()", validator, e.err, validation, typ)
	e.line("if %s != nil { return %s }", e.err, e.err)
}

func (e *emitter) emitCommandInvocation(c commandRegistration, context, out string) {
	cmd, ct := c.packageAlias, c.receiverType
	if c.provide == nil {
		e.line("%s.Invoke(func(%s %s.Context, %s *%s.Invocation, %s %s) (%s, error) {", cmd, e.ctx, context, e.inv, cmd, e.value, ct, out)
		e.emitCall(c.handle, invocation{name: e.value + ".Handle", output: out})
		e.line("}),")
		return
	}
	pt := "struct{}"
	if c.payload != nil {
		pt = e.typ(c.payload)
	}
	prep := cmd + ".Preparation[" + pt + "]"
	e.line("%s.Prepare(func(%s %s.Context, %s *%s.Invocation, %s %s) (%s, error) {", cmd, e.ctx, context, e.inv, cmd, e.value, ct, prep)
	e.emitCall(*c.provide, invocation{name: e.value + ".Provide", output: prep, provide: true, control: c.control})
	e.line("}, func(%s %s.Context, %s *%s.Invocation, %s %s, %s %s) (%s, error) {", e.ctx, context, e.inv, cmd, e.value, ct, e.prepared, pt, out)
	e.emitCall(c.handle, invocation{name: e.value + ".Handle", output: out})
	e.line("}),")
}

func (e *emitter) emitCommandDeclaration(c commandRegistration) {
	cmd, ct := c.packageAlias, c.receiverType
	e.line("%s.WithName[%s](%q), %s.WithPath[%s](%q),", cmd, ct, c.d.name, cmd, ct, c.d.path)
	if e.analysis.namespace != "" || e.analysis.staticNamespace {
		e.line("%s.WithNamespace[%s](%q),", cmd, ct, e.analysis.namespace)
	}
	if c.d.auth != nil {
		e.line("%s.WithAuthorization[%s](%s),", cmd, ct, strings.TrimPrefix(e.auth(c.d.auth), "&"))
	}
	if c.d.exclude {
		e.line("%s.WithExcludeFromDiscovery[%s](true),", cmd, ct)
	}
}

func (e *emitter) commandResponse(c command) string {
	response := c.d.response
	if e.verifiesEndpoints() {
		return c.descriptor.ResponseKind
	}
	if graph := e.analysis.graph; graph != nil {
		identity := metadata.TypeName{Namespace: e.analysis.namespace, Name: c.d.name}.Identity()
		if override, exists := graph.Profile.Responses[identity]; exists {
			response = override
		}
	}
	return response
}

func (e *emitter) emitCommandResponse(c commandRegistration, response string) bool {
	cmd, ct := c.packageAlias, c.receiverType
	switch response {
	case "none":
		e.line("%s.WithNoResponse[%s](),", cmd, ct)
	case "value":
		if c.handle.output == nil {
			return false
		}
		responseType := c.handle.output
		if namedType(responseType, runtimePath+"/commands", "Outcome") {
			responseType = types.Unalias(responseType).(*types.Named).TypeArgs().At(0)
		}
		e.line("%s.WithResponseType[%s, %s](),", cmd, ct, e.typ(responseType))
	}
	return true
}

func (e *emitter) emitCommandExecutionOptions(c commandRegistration) {
	cmd, ct := c.packageAlias, c.receiverType
	if c.d.severity != nil {
		e.line("%s.WithBlockOnValidationSeverity[%s](%s.Severity(%d)),", cmd, ct, e.imp(runtimePath+"/validation"), *c.d.severity)
	}
	if c.handlingKeys != "" {
		e.line("%s.WithHandlingDependencies[%s](%s...),", cmd, ct, c.handlingKeys)
	}
	if c.preparationKeys != "" {
		e.line("%s.WithPreparationDependencies[%s](%s...),", cmd, ct, c.preparationKeys)
	}
}

type queryRegistration struct {
	packageAlias  string
	argumentsType string
	validator     string
	keys          string
}

func (e *emitter) emitQuery(q query) {
	if q.descriptor != nil {
		declaration := q.descriptor.Declaration
		q.d.name, q.d.auth, q.d.http = declaration.Name, declaration.Authorization, string(declaration.HTTPMethod)
	}
	queries := e.imp(runtimePath + "/queries")
	args := queries + ".NoArguments"
	if q.args != nil {
		args = e.typ(q.args)
	}
	validator := ""
	if e.verifiesEndpoints() && q.descriptor.PortableRules {
		validator = e.unique("arcValidator")
		e.emitPortableValidator(validator, e.imp(runtimePath+"/validation"), args)
	}
	registration := queryRegistration{packageAlias: queries, argumentsType: args, validator: validator, keys: e.manifest(q.call)}
	e.emitQueryInvocation(q, registration)
	e.emitQueryOptions(q, registration)
	e.line("); %s != nil { return %s }", e.err, e.err)
}

func (e *emitter) emitQueryInvocation(q query, registration queryRegistration) {
	queries, args := registration.packageAlias, registration.argumentsType
	register := "Register[" + e.typ(q.model.typ) + "]"
	var out string
	if q.emission != nil {
		register = "RegisterObservable[" + e.typ(q.model.typ) + ", " + args + ", " + e.typ(q.emission) + "]"
		out = e.imp(runtimePath+"/observable") + ".Source[" + e.typ(q.emission) + "]"
	} else {
		out = e.typ(q.call.output)
	}
	e.line("if %s := %s.%s(%s, %q, %s.Invoke(func(%s %s.Context, %s *%s.Invocation, %s %s) (%s, error) {", e.err, queries, register, e.builder, q.d.name, queries, e.ctx, e.imp("context"), e.inv, queries, e.args, args, out)
	call := q.call.decl.Name.Name
	if q.call.decl.Recv != nil {
		call = "(" + e.typ(q.model.typ) + "{})." + call
	}
	e.emitCall(q.call, invocation{name: call, output: out})
	e.line("}),")
}

func (e *emitter) emitQueryOptions(q query, registration queryRegistration) {
	queries, args := registration.packageAlias, registration.argumentsType
	if q.d.auth != nil {
		e.line("%s.WithAuthorization[%s](%s),", queries, args, strings.TrimPrefix(e.auth(q.d.auth), "&"))
	}
	if q.d.http != "" {
		e.line("%s.WithHTTPMethod[%s](%q),", queries, args, q.d.http)
	}
	if q.d.exclude {
		e.line("%s.WithExcludeFromDiscovery[%s](true),", queries, args)
	}
	if q.d.hasPath {
		e.line("%s.WithPath[%s](%q),", queries, args, q.d.path)
	}
	if registration.validator != "" {
		e.line("%s.WithValidator[%s](%s),", queries, args, registration.validator)
	}
	if registration.keys != "" {
		e.line("%s.WithDependencies[%s](%s...),", queries, args, registration.keys)
	}
}

type invocation struct {
	name, output string
	provide      bool
	control      string
}

func (e *emitter) emitCall(m method, call invocation) {
	var args []string
	for _, p := range m.params {
		args = append(args, e.emitCallArgument(p, call.output))
	}
	expression := call.name + "(" + strings.Join(args, ", ") + ")"
	if m.output == nil {
		e.line("return %s.NoResponse{}, %s", e.imp(runtimePath+"/commands"), expression)
		return
	}
	if !call.provide {
		e.line("return %s", expression)
		return
	}
	e.emitProvideResult(call, expression)
}

func (e *emitter) emitCallArgument(p parameter, output string) string {
	switch p.kind {
	case "context":
		return e.ctx
	case "commandContext":
		return e.inv + ".CommandContext()"
	case "queryContext":
		return e.inv + ".QueryContext()"
	case "parameters":
		return e.inv + ".QueryContext().Parameters()"
	case "arguments":
		return e.args
	case "provided":
		return e.prepared
	default:
		value := e.unique("arcDependency")
		e.line("%s, %s := %s.arc%s(%s, %s.Scope())", value, e.err, e.bindings, e.dep(p.typ).field, e.ctx, e.inv)
		e.emitCallError(output)
		return value
	}
}

func (e *emitter) emitCallError(output string) {
	e.line("if %s != nil { var %s %s; return %s, %s }", e.err, e.zero, output, e.zero, e.err)
}

func (e *emitter) emitProvideResult(call invocation, expression string) {
	cmd := e.imp(runtimePath + "/commands")
	if call.control == "preparation" {
		e.line("return %s", expression)
		return
	}
	v := e.unique("arcProvided")
	e.line("%s, %s := %s", v, e.err, expression)
	e.emitCallError(call.output)
	id := e.inv + ".CommandContext().CorrelationID()"
	switch call.control {
	case "":
		e.line("return %s.Provided(%s), nil", cmd, v)
	case "validation":
		e.line("return %s.ProvidedWith(struct{}{}, %s.WithValidationResults(%s, %s)), nil", cmd, cmd, id, v)
	case "validations":
		e.line("return %s.ProvidedWith(struct{}{}, %s.WithValidationResults(%s, %s...)), nil", cmd, cmd, id, v)
	case "result":
		e.line("return %s.ProvidedWith(struct{}{}, %s), nil", cmd, v)
	case "authorization":
		e.line("if !%s.IsAllowed() { return %s.StopProviding[struct{}](%s.Unauthorized(%s, %s.Reason())), nil }", v, cmd, cmd, id, v)
		e.line("return %s.Provided(struct{}{}), nil", cmd)
	}
}
