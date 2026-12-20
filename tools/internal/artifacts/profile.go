// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/cratis/arc.go/metadata"
)

// ApplicationProfile is versioned static application configuration. Nil routing
// retains metadata.DefaultOptions; omitted booleans retain documented defaults.
// A namespace may be explicitly global (the empty string).
type ApplicationProfile struct {
	FormatVersion     int                                 `json:"formatVersion"`
	Name              string                              `json:"name"`
	DefaultNamespace  *string                             `json:"defaultNamespace,omitempty"`
	PackageNamespaces map[string]string                   `json:"packageNamespaces,omitempty"`
	Routes            *RouteProfile                       `json:"routes,omitempty"`
	TypeScript        TypeScriptProfile                   `json:"typescript"`
	Responses         map[string]string                   `json:"responses,omitempty"`
	ClientHTTP        map[string]string                   `json:"clientHttp,omitempty"`
	TypeRoots         []string                            `json:"typeRoots,omitempty"`
	Imports           map[string]ImportMapping            `json:"imports,omitempty"`
	OpenAPI           *OpenAPIProfile                     `json:"openapi,omitempty"`
	Screenplay        *ScreenplayProfile                  `json:"screenplay,omitempty"`
	Server            *ServerProfile                      `json:"server,omitempty"`
	WireSchemas       map[string]WireSchemas              `json:"wireSchemas,omitempty"`
	ResponseFields    map[string]map[string]ResponseField `json:"responseFields,omitempty"`
}

// RouteProfile overrides only explicitly supplied route values.
type RouteProfile struct {
	RoutePrefix           *string `json:"routePrefix,omitempty"`
	SegmentsToSkip        *int    `json:"segmentsToSkip,omitempty"`
	IncludeCommandName    *bool   `json:"includeCommandName,omitempty"`
	IncludeQueryName      *bool   `json:"includeQueryName,omitempty"`
	EnableQueryHTTPMethod *bool   `json:"enableQueryHttpMethod,omitempty"`
}

// TypeScriptProfile controls files only, never deployment base paths.
type TypeScriptProfile struct {
	Out               string          `json:"out,omitempty"`
	EmitGo            *bool           `json:"emitGo,omitempty"`
	SegmentsToSkip    *int            `json:"segmentsToSkip,omitempty"`
	NamespaceRoots    []NamespaceRoot `json:"namespaceRoots,omitempty"`
	ProxyFileSuffix   bool            `json:"proxyFileSuffix,omitempty"`
	SourceGrouping    bool            `json:"sourceGrouping,omitempty"`
	Interfaces        bool            `json:"interfaces,omitempty"`
	Library           bool            `json:"library,omitempty"`
	ExcludeTypes      []string        `json:"excludeTypes,omitempty"`
	ExcludeNamespaces []string        `json:"excludeNamespaces,omitempty"`
	ClientVersion     string          `json:"clientVersion,omitempty"`
}

// ScreenplayProfile requests the partial Screenplay metadata export. Out names
// a module-relative .play file; it is an output location, not contract identity.
type ScreenplayProfile struct {
	Out string `json:"out,omitempty"`
}

// NamespaceRoot maps the longest exact/dot-prefix namespace to a safe folder.
type NamespaceRoot struct {
	Namespace string `json:"namespace"`
	Folder    string `json:"folder"`
}

// ImportMapping declares an opaque application's wire type and runtime constructor.
// It is not concept recognition; concept methods remain diagnostic until #15.
type ImportMapping struct {
	Type        string `json:"type"`
	Constructor string `json:"constructor"`
	Module      string `json:"module"`
}

func readProfile(path string) (ApplicationProfile, error) {
	file, err := os.Open(path)
	if err != nil {
		return ApplicationProfile{}, err
	}
	defer func() { _ = file.Close() }()
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	var profile ApplicationProfile
	if err := decoder.Decode(&profile); err != nil {
		return profile, fmt.Errorf("generator configuration: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return profile, fmt.Errorf("trailing generator configuration")
	}
	return profile, validateProfile(profile)
}

func validateProfile(profile ApplicationProfile) error {
	if err := validateProfileVersion(profile); err != nil {
		return err
	}
	if err := validateProfileOutputs(profile); err != nil {
		return err
	}
	if err := validateContractProfile(profile); err != nil {
		return err
	}
	if err := validateProfileClient(profile); err != nil {
		return err
	}
	return validateProfileImports(profile)
}

func validateProfileVersion(profile ApplicationProfile) error {
	if !hasSupportedProfileVersion(profile) {
		return fmt.Errorf("unsupported generator configuration format %d", profile.FormatVersion)
	}
	if profile.FormatVersion == GraphVersion && hasContractAssertions(profile) {
		return fmt.Errorf("server/OpenAPI/schema assertions require explicit profile formatVersion 2")
	}
	if profile.FormatVersion == GraphVersion && profile.Screenplay != nil {
		return fmt.Errorf("screenplay export requires explicit profile formatVersion 2 for exact scalar descriptors")
	}
	return nil
}

func hasSupportedProfileVersion(profile ApplicationProfile) bool {
	return profile.FormatVersion == GraphVersion || profile.FormatVersion == ContractGraphVersion
}

func hasContractAssertions(profile ApplicationProfile) bool {
	return profile.OpenAPI != nil || profile.Server != nil || len(profile.WireSchemas) > 0 || len(profile.ResponseFields) > 0
}

func validateProfileClient(profile ApplicationProfile) error {
	if profile.Name == "" {
		return fmt.Errorf("generator profile requires a stable name")
	}
	if !hasSupportedClientVersion(profile.TypeScript) {
		return fmt.Errorf("unsupported frontend compatibility profile %q", profile.TypeScript.ClientVersion)
	}
	if hasNegativeSegmentStripping(profile) {
		return fmt.Errorf("namespace segment stripping must not be negative")
	}
	return validateNamespaceRoots(profile.TypeScript.NamespaceRoots)
}

func hasSupportedClientVersion(profile TypeScriptProfile) bool {
	return profile.ClientVersion == "" || profile.ClientVersion == "22.48.2"
}

func hasNegativeSegmentStripping(profile ApplicationProfile) bool {
	return profile.routeOptions().SegmentsToSkip < 0 || profile.TypeScript.SegmentsToSkip != nil && *profile.TypeScript.SegmentsToSkip < 0
}

func validateProfileImports(profile ApplicationProfile) error {
	for _, mapping := range profile.Imports {
		if mapping.isIncompleteOrUnsafe() {
			return fmt.Errorf("incomplete or unsafe import mapping")
		}
	}
	return nil
}

func (mapping ImportMapping) isIncompleteOrUnsafe() bool {
	return mapping.Type == "" || mapping.Constructor == "" || mapping.Module == "" || strings.ContainsAny(mapping.Module, "\n\r'\"\\")
}

func (profile ApplicationProfile) routeOptions() metadata.Options {
	options := metadata.DefaultOptions()
	if profile.Routes == nil {
		return options
	}
	route := profile.Routes
	if route.RoutePrefix != nil {
		options.RoutePrefix = *route.RoutePrefix
	}
	if route.SegmentsToSkip != nil {
		options.SegmentsToSkip = *route.SegmentsToSkip
	}
	if route.IncludeCommandName != nil {
		options.IncludeCommandName = *route.IncludeCommandName
	}
	if route.IncludeQueryName != nil {
		options.IncludeQueryName = *route.IncludeQueryName
	}
	if route.EnableQueryHTTPMethod != nil {
		options.EnableQueryHTTPMethod = *route.EnableQueryHTTPMethod
	}
	return options
}
