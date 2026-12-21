// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"fmt"
	"go/ast"
	"go/token"
	"strings"

	"github.com/cratis/arc.go/metadata"
	"github.com/cratis/arc.go/validation"
)

type directives struct {
	kind, name, path, model, http           string
	namespace                               string
	hasNamespace, hasPath                   bool
	ignore, exclude                         bool
	auth                                    *metadata.Authorization
	severity                                *validation.Severity
	pos                                     token.Pos
	flags                                   bool
	parse                                   string
	members                                 map[string]string
	response                                string
	derivedID, derivedBase, targetInterface string
	// concept selects concept-leaf validator registration on arc:validator.
	concept bool
	// evaluatesAnonymous opts an arc:policy into guest evaluation.
	evaluatesAnonymous bool
}

type directiveName string

type directiveOptions map[string]string

var allowedDirectiveOptions = map[directiveName]string{
	"command":                " name path block-on response ",
	"readmodel":              " name path ",
	"model":                  " name ",
	"enum":                   " name flags members parse ",
	"derived":                " id base interface ",
	"query":                  " model name path http ",
	"authorize":              " roles policy ",
	"validator":              " concept ",
	"policy":                 " name evaluates-anonymous ",
	"allow-anonymous":        "",
	"exclude-from-discovery": "",
	"ignore":                 "",
}

func parseDirectives(group *ast.CommentGroup) (directives, error) {
	var d directives
	seen := map[directiveName]bool{}
	if group == nil {
		return d, nil
	}
	for _, comment := range group.List {
		if err := d.parseComment(comment, seen); err != nil {
			return d, err
		}
	}
	err := d.finalize()
	return d, err
}

func (d *directives) parseComment(comment *ast.Comment, seen map[directiveName]bool) error {
	text := strings.TrimSpace(strings.TrimPrefix(comment.Text, "//"))
	if !strings.HasPrefix(text, "arc:") {
		if strings.Contains(comment.Text, "arc:") && strings.HasPrefix(comment.Text, "/*") {
			return fmt.Errorf("arc directives require line comments")
		}
		return nil
	}
	d.pos = comment.Pos()
	words := strings.Fields(strings.TrimPrefix(text, "arc:"))
	if len(words) == 0 {
		return fmt.Errorf("empty arc directive")
	}
	name := directiveName(words[0])
	if seen[name] && name != "authorize" {
		return fmt.Errorf("duplicate arc:%s", name)
	}
	seen[name] = true
	return d.parseNamedDirective(name, words)
}

func (d *directives) parseNamedDirective(name directiveName, words []string) error {
	allowed, takesOptions, err := d.readDirectiveSyntax(name, words)
	if err != nil {
		return err
	}
	if !takesOptions {
		return nil
	}
	opts, err := parseDirectiveOptions(name, allowed, words[1:])
	if err != nil {
		return err
	}
	return d.applyDirective(name, opts)
}

func (d *directives) readDirectiveSyntax(name directiveName, words []string) (string, bool, error) {
	switch name {
	case "codec":
		return "", false, fmt.Errorf("arc:codec is not implemented: complex-key dictionaries, geospatial, Type/Uri, enumerable-model-to-concept")
	case "namespace":
		return "", false, d.applyNamespace(words)
	default:
		allowed, known := allowedDirectiveOptions[name]
		if !known {
			return "", false, fmt.Errorf("unknown arc:%s", name)
		}
		return allowed, true, nil
	}
}

func (d *directives) applyNamespace(words []string) error {
	if len(words) != 2 {
		return fmt.Errorf("arc:namespace requires one logical namespace")
	}
	d.namespace, d.hasNamespace = words[1], true
	return nil
}

func parseDirectiveOptions(name directiveName, allowed string, words []string) (directiveOptions, error) {
	opts := directiveOptions{}
	for _, word := range words {
		if err := opts.add(name, allowed, word); err != nil {
			return nil, err
		}
	}
	return opts, nil
}

func (opts directiveOptions) add(name directiveName, allowed, word string) error {
	key, value, ok := strings.Cut(word, "=")
	if !ok || !strings.Contains(allowed, " "+key+" ") {
		return fmt.Errorf("unsupported option %q on arc:%s", word, name)
	}
	if _, exists := opts[key]; exists {
		return fmt.Errorf("duplicate option %q", key)
	}
	if value == "" && key != "path" {
		return fmt.Errorf("empty option %q", key)
	}
	opts[key] = value
	return nil
}

func (opts directiveOptions) readBool(key string, target *bool) error {
	value, supplied := opts[key]
	if !supplied {
		return nil
	}
	if value != "true" && value != "false" {
		return fmt.Errorf("%s must be true or false", key)
	}
	*target = value == "true"
	return nil
}

func (d *directives) finalize() error {
	if d.targetInterface != "" && d.kind == "" {
		d.kind = "model"
	}
	if d.isNonWireDerived() {
		return fmt.Errorf("derived declarations require a wire model")
	}
	if d.isValidatorOrPolicy() && d.hasAdditionalDirectives() {
		return fmt.Errorf("arc:%s cannot be combined with other directives", d.kind)
	}
	if d.ignoresDeclaredArtifact() {
		return fmt.Errorf("arc:ignore cannot be combined with other directives")
	}
	return nil
}

func (d *directives) isNonWireDerived() bool {
	return d.targetInterface != "" && d.kind != "model" && d.kind != "readmodel"
}

func (d *directives) isValidatorOrPolicy() bool {
	return d.kind == "validator" || d.kind == "policy"
}

func (d *directives) ignoresDeclaredArtifact() bool {
	return d.ignore && (d.kind != "" || d.hasAdditionalDirectives())
}

func (d *directives) hasAdditionalDirectives() bool {
	return d.auth != nil || d.exclude || d.hasNamespace || d.targetInterface != ""
}
