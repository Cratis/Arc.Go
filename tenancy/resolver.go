// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package tenancy

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cratis/arc.go/identity"
)

var (
	// ErrInvalidOptions identifies malformed selector configuration.
	ErrInvalidOptions = errors.New("invalid tenant resolver options")
	// ErrAmbiguousSelection identifies multiple selector values.
	ErrAmbiguousSelection = errors.New("ambiguous tenant selection")
	// ErrUnsupportedHost identifies non-ASCII host/base-domain input.
	ErrUnsupportedHost = errors.New("non-ASCII tenant host unsupported")
	// ErrNotSet identifies a required but absent tenant.
	ErrNotSet = errors.New("tenant not set")
)

// Strategy selects exactly one source; it does not establish membership.
type Strategy uint8

const (
	// Header selects a request header; this is the zero/default strategy.
	Header Strategy = iota
	// Query selects a query-string parameter.
	Query
	// Claim selects the first matching authenticated principal claim.
	Claim
	// Subdomain selects one label before BaseDomain, else the header.
	Subdomain
	// Fixed selects deployment configuration independently of the request.
	Fixed
)

// Options is copied by NewResolver. Empty selector names use defaults.
type Options struct {
	// Strategy selects the tenant source.
	Strategy Strategy
	// Header names the header selector and subdomain fallback.
	Header string
	// QueryParameter names the query selector.
	QueryParameter string
	// ClaimType names the verified claim selector.
	ClaimType string
	// BaseDomain is required for Subdomain; ASCII/punycode only.
	BaseDomain string
	// FixedID is used by Fixed; zero selects development.
	FixedID ID
}

// DefaultOptions returns header tenancy and independent selector defaults.
func DefaultOptions() Options {
	return Options{Header: "x-cratis-tenant-id", QueryParameter: "tenantId", ClaimType: "tenant_id", FixedID: ID{text: "development"}}
}

// Resolver selects a tenant synchronously without authorizing membership. Request
// data is borrowed for the call; shared resolvers must support concurrent calls.
type Resolver interface {
	Resolve(context.Context, *http.Request) (ID, error)
}

// ResolverFunc adapts a tenant selector callback.
type ResolverFunc func(context.Context, *http.Request) (ID, error)

// Resolve invokes f with borrowed request data.
func (f ResolverFunc) Resolve(ctx context.Context, request *http.Request) (ID, error) {
	return f(ctx, request)
}

type selector struct {
	options    Options
	baseDomain string
}

// NewResolver copies/validates options without reading any request. The result is
// immutable and concurrent-safe. It never trusts forwarded host/identity headers.
func NewResolver(options Options) (Resolver, error) {
	options = withSelectorDefaults(options)
	if !validSelectorOptions(options) {
		return nil, ErrInvalidOptions
	}
	base, err := selectorBaseDomain(options)
	if err != nil {
		return nil, err
	}
	return &selector{options: options, baseDomain: base}, nil
}

func withSelectorDefaults(options Options) Options {
	defaults := DefaultOptions()
	if options.Header == "" {
		options.Header = defaults.Header
	}
	if options.QueryParameter == "" {
		options.QueryParameter = defaults.QueryParameter
	}
	if options.ClaimType == "" {
		options.ClaimType = defaults.ClaimType
	}
	if !options.FixedID.IsSet() {
		options.FixedID = defaults.FixedID
	}
	return options
}

func validSelectorOptions(options Options) bool {
	if options.Strategy > Fixed || !headerName(options.Header) {
		return false
	}
	return selectorName(options.QueryParameter) && selectorName(options.ClaimType)
}

func selectorBaseDomain(options Options) (string, error) {
	if options.Strategy != Subdomain {
		return "", nil
	}
	base, err := normalizeHost(options.BaseDomain)
	if err != nil {
		return "", errors.Join(ErrInvalidOptions, err)
	}
	if base == "" || len(strings.Split(base, ".")) < 2 {
		return "", ErrInvalidOptions
	}
	return base, nil
}

func (s *selector) Resolve(ctx context.Context, request *http.Request) (ID, error) {
	if ctx == nil {
		return ID{}, ErrInvalidOptions
	}
	if err := ctx.Err(); err != nil {
		return ID{}, err
	}
	switch s.options.Strategy {
	case Fixed:
		return s.options.FixedID, nil
	case Claim:
		return selectClaim(ctx, s.options.ClaimType)
	}
	return s.resolveRequest(request)
}

func (s *selector) resolveRequest(request *http.Request) (ID, error) {
	if request == nil {
		return ID{}, nil
	}
	switch s.options.Strategy {
	case Header:
		return selectHeader(request, s.options.Header)
	case Query:
		return selectQuery(request, s.options.QueryParameter)
	case Subdomain:
		return s.selectSubdomain(request)
	}
	return ID{}, ErrInvalidOptions
}

func selectClaim(ctx context.Context, claimType string) (ID, error) {
	principal, _ := identity.PrincipalFrom(ctx)
	if !principal.IsAuthenticated() {
		return ID{}, nil
	}
	text, _ := principal.Claim(claimType)
	return ParseID(text)
}

func selectQuery(request *http.Request, name string) (ID, error) {
	if request.URL == nil {
		return ID{}, nil
	}
	values, err := queryValues(request.URL.RawQuery, name)
	if err != nil {
		return ID{}, ErrInvalidID
	}
	return selectValues(values)
}

// queryValues decodes only the entries for name, so a malformed entry under another key (for
// example a caller-identity key that the query endpoint discards) does not fail tenant resolution.
// Entries for name follow url.ParseQuery: a semicolon or an invalid escape is an error.
func queryValues(raw, name string) ([]string, error) {
	var values []string
	for entry := range strings.SplitSeq(raw, "&") {
		key, value, _ := strings.Cut(entry, "=")
		if decoded, err := url.QueryUnescape(key); err != nil || decoded != name {
			continue
		}
		if strings.Contains(entry, ";") {
			return nil, ErrInvalidID
		}
		decoded, err := url.QueryUnescape(value)
		if err != nil {
			return nil, ErrInvalidID
		}
		values = append(values, decoded)
	}
	return values, nil
}

func (s *selector) selectSubdomain(request *http.Request) (ID, error) {
	host, err := normalizeHost(request.Host)
	if err != nil {
		return ID{}, err
	}
	if label, ok := tenantLabel(host, s.baseDomain); ok {
		return ParseID(label)
	}
	return selectHeader(request, s.options.Header)
}

func tenantLabel(host, baseDomain string) (string, bool) {
	suffix := "." + baseDomain
	if !strings.HasSuffix(host, suffix) {
		return "", false
	}
	label := strings.TrimSuffix(host, suffix)
	return label, dnsLabel(label)
}

func selectHeader(request *http.Request, name string) (ID, error) {
	var values []string
	for key, entries := range request.Header {
		if strings.EqualFold(key, name) {
			values = append(values, entries...)
		}
	}
	return selectValues(values)
}
func selectValues(values []string) (ID, error) {
	if len(values) > 1 {
		return ID{}, ErrAmbiguousSelection
	}
	if len(values) == 0 {
		return ID{}, nil
	}
	return ParseID(values[0])
}
func selectorName(name string) bool {
	if name == "" || !utf8.ValidString(name) {
		return false
	}
	for _, c := range name {
		if unicode.IsSpace(c) || unicode.IsControl(c) {
			return false
		}
	}
	return true
}
func headerName(name string) bool {
	if name == "" {
		return false
	}
	for _, c := range name {
		if !headerRune(c) {
			return false
		}
	}
	return true
}

func headerRune(c rune) bool {
	if asciiLetter(c) || asciiDigit(c) {
		return true
	}
	return strings.ContainsRune("!#$%&'*+-.^_`|~", c)
}

func asciiLetter(c rune) bool {
	if c >= 'a' && c <= 'z' {
		return true
	}
	return c >= 'A' && c <= 'Z'
}

func asciiDigit(c rune) bool {
	return c >= '0' && c <= '9'
}
