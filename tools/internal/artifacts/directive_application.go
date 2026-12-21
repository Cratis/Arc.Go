// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/cratis/arc.go/metadata"
	"github.com/cratis/arc.go/validation"
)

func (d *directives) applyDirective(name directiveName, opts directiveOptions) error {
	switch name {
	case "validator", "policy":
		return d.applyValidatorOrPolicy(name, opts)
	case "command", "readmodel", "query", "enum", "model":
		return d.applyArtifact(name, opts)
	case "derived":
		return d.applyDerived(opts)
	case "authorize":
		return d.applyAuthorize(opts)
	case "allow-anonymous":
		return d.applyAllowAnonymous()
	case "exclude-from-discovery":
		d.exclude = true
	case "ignore":
		d.ignore = true
	}
	return nil
}

func (d *directives) applyValidatorOrPolicy(name directiveName, opts directiveOptions) error {
	if d.kind != "" {
		return fmt.Errorf("conflicting artifact directives")
	}
	d.kind = string(name)
	for key, target := range map[string]*bool{"concept": &d.concept, "evaluates-anonymous": &d.evaluatesAnonymous} {
		if err := opts.readBool(key, target); err != nil {
			return err
		}
	}
	if name == "policy" {
		return d.applyPolicyName(opts)
	}
	return nil
}

func (d *directives) applyPolicyName(opts directiveOptions) error {
	d.name = opts["name"]
	if d.name == "" {
		return fmt.Errorf("arc:policy requires name=<policy name>")
	}
	if strings.IndexFunc(d.name, unicode.IsControl) >= 0 {
		return fmt.Errorf("policy name must not contain control characters")
	}
	return nil
}

func (d *directives) applyArtifact(name directiveName, opts directiveOptions) error {
	if d.kind != "" {
		return fmt.Errorf("conflicting artifact directives")
	}
	d.kind = string(name)
	d.name, d.model, d.http = opts["name"], opts["model"], opts["http"]
	d.path, d.hasPath = opts["path"]
	d.response = opts["response"]
	d.parse = opts["parse"]
	if d.parse != "" && d.parse != "int32" {
		return fmt.Errorf("enum parse must be int32")
	}
	if err := opts.readBool("flags", &d.flags); err != nil {
		return err
	}
	if err := d.applyEnumMembers(opts); err != nil {
		return err
	}
	if err := d.validateHTTP(); err != nil {
		return err
	}
	return d.applyBlockOn(opts)
}

func (d *directives) validateHTTP() error {
	invalid := d.http != "" && d.http != "GET" && d.http != "QUERY"
	if invalid {
		return fmt.Errorf("http must be GET or QUERY")
	}
	return nil
}

func (d *directives) applyEnumMembers(opts directiveOptions) error {
	value := opts["members"]
	if value == "" {
		return nil
	}
	d.members = map[string]string{}
	for _, item := range strings.Split(value, ",") {
		if err := d.addEnumMember(item); err != nil {
			return err
		}
	}
	return nil
}

func (d *directives) addEnumMember(item string) error {
	key, member, ok := strings.Cut(item, ":")
	invalid := !ok || key == "" || member == "" || d.members[key] != ""
	if invalid {
		return fmt.Errorf("invalid enum member mapping")
	}
	d.members[key] = member
	return nil
}

func (d *directives) applyBlockOn(opts directiveOptions) error {
	if value, ok := opts["block-on"]; ok {
		severity, valid := map[string]validation.Severity{"unknown": validation.Unknown, "information": validation.Information, "warning": validation.Warning, "error": validation.Error}[value]
		if !valid {
			return fmt.Errorf("invalid block-on severity %q", value)
		}
		d.severity = &severity
	}
	return nil
}

func (d *directives) applyDerived(opts directiveOptions) error {
	d.derivedID, d.derivedBase, d.targetInterface = opts["id"], opts["base"], opts["interface"]
	if d.targetInterface == "" {
		return fmt.Errorf("derived declaration requires an interface")
	}
	if d.derivedID != "" && d.derivedBase == "" {
		return fmt.Errorf("derived declaration requires an explicit base model")
	}
	return nil
}

func (d *directives) applyAuthorize(opts directiveOptions) error {
	if d.auth != nil && d.auth.AllowAnonymous {
		return fmt.Errorf("anonymous and authorization declarations conflict")
	}
	if d.auth == nil {
		d.auth = &metadata.Authorization{}
	}
	r := metadata.AuthorizationRequirement{Policy: opts["policy"]}
	if roles, ok := opts["roles"]; ok {
		r.Roles = strings.Split(roles, ",")
	}
	d.auth.Requirements = append(d.auth.Requirements, r)
	return nil
}

func (d *directives) applyAllowAnonymous() error {
	if d.auth != nil {
		return fmt.Errorf("anonymous and authorization declarations conflict")
	}
	d.auth = &metadata.Authorization{AllowAnonymous: true}
	return nil
}
