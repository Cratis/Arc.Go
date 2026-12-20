// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package authentication

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/cratis/arc.go/identity"
)

// MicrosoftIdentityProviderClaim is Arc-authored forwarded provider metadata.
const MicrosoftIdentityProviderClaim = "urn:cratis:arc:identity:provider"

// MicrosoftIdentityOptions configures the unsigned forwarded-principal adapter.
// TrustForwardedIdentityHeaders requires an isolating, credential-validating
// ingress which strips caller headers, writes verified replacements and prevents
// direct backend access. Base64 is not authentication proof. Zero trust ignores
// all headers. MaxPrincipalBytes zero selects 64 KiB; negative is invalid.
type MicrosoftIdentityOptions struct {
	TrustForwardedIdentityHeaders bool
	MaxPrincipalBytes             int
	// Logger receives a warning once per process when untrusted forwarded headers
	// are ignored. Nil disables diagnostics; header values are never logged.
	Logger *slog.Logger
}

var untrustedForwardedIdentityReported atomic.Bool

// MicrosoftIdentityPlatform explicitly constructs a borrowed concurrent-safe
// handler; it is never registered automatically and does not validate JWTs.
func MicrosoftIdentityPlatform(options MicrosoftIdentityOptions) (Handler, error) {
	if options.MaxPrincipalBytes < 0 {
		return nil, ErrInvalidHandler
	}
	if options.MaxPrincipalBytes == 0 {
		options.MaxPrincipalBytes = 64 << 10
	}
	return HandlerFunc(func(ctx context.Context, r *http.Request) (Result, error) {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		if !options.TrustForwardedIdentityHeaders {
			// Without a logger, untrusted requests never inspect header names.
			if options.Logger != nil && shouldWarnUntrustedMicrosoftIdentity(r.Header) {
				// Report configuration guidance, not any part of the
				// caller-supplied identity.
				options.Logger.WarnContext(ctx, "Forwarded identity headers (x-ms-client-principal*) were ignored because this host does not trust them; the request is anonymous. Opt in with MicrosoftIdentityOptions.TrustForwardedIdentityHeaders only behind an isolating, credential-validating ingress. Reported once per process.")
			}
			return Anonymous(), nil
		}
		return authenticateMicrosoftIdentity(r.Header, options.MaxPrincipalBytes)
	}), nil
}

func shouldWarnUntrustedMicrosoftIdentity(header http.Header) bool {
	for name := range header {
		if isMicrosoftIdentityHeader(name) {
			return untrustedForwardedIdentityReported.CompareAndSwap(false, true)
		}
	}
	return false
}

func isMicrosoftIdentityHeader(name string) bool {
	return strings.EqualFold(name, "x-ms-client-principal") || strings.EqualFold(name, "x-ms-client-principal-id") || strings.EqualFold(name, "x-ms-client-principal-name")
}

func authenticateMicrosoftIdentity(header http.Header, maxPrincipalBytes int) (Result, error) {
	forwarded, result, ok := readMicrosoftIdentityHeaders(header)
	if !ok {
		return result, nil
	}
	principal, ok := decodeMicrosoftClientPrincipal(forwarded.encodedPrincipal, maxPrincipalBytes)
	if !ok {
		return Failed("invalid forwarded identity"), nil
	}
	claims := microsoftIdentityClaims(principal, forwarded.id)
	return Authenticated(identity.NewPrincipal(identity.PrincipalData{
		ID:                 forwarded.id,
		Name:               principal.UserDetails,
		AuthenticationType: "MicrosoftIdentityPlatformAuthenticationHandler",
		Roles:              principal.UserRoles,
		Claims:             claims,
	}))
}

type microsoftIdentityHeaders struct {
	id, encodedPrincipal string
}

func readMicrosoftIdentityHeaders(header http.Header) (microsoftIdentityHeaders, Result, bool) {
	// The name header is required, but the display name comes from the principal.
	names := [...]string{"x-ms-client-principal-id", "x-ms-client-principal-name", "x-ms-client-principal"}
	var values [len(names)]string
	for i, name := range names {
		entries := microsoftIdentityHeaderEntries(header, name)
		if len(entries) == 0 {
			return microsoftIdentityHeaders{}, Anonymous(), false
		}
		if len(entries) != 1 {
			return microsoftIdentityHeaders{}, Failed("ambiguous forwarded identity"), false
		}
		values[i] = entries[0]
	}
	return microsoftIdentityHeaders{id: values[0], encodedPrincipal: values[2]}, Result{}, true
}

func microsoftIdentityHeaderEntries(header http.Header, name string) []string {
	var entries []string
	for key, v := range header {
		if strings.EqualFold(key, name) {
			entries = append(entries, v...)
		}
	}
	return entries
}

func decodeMicrosoftClientPrincipal(value string, maxPrincipalBytes int) (*identity.ClientPrincipal, bool) {
	if len(value) > base64.StdEncoding.EncodedLen(maxPrincipalBytes) {
		return nil, false
	}
	decoded, err := base64.StdEncoding.DecodeString(value)
	if err != nil || len(decoded) > maxPrincipalBytes {
		return nil, false
	}
	var principal *identity.ClientPrincipal
	if err := json.Unmarshal(decoded, &principal); err != nil || principal == nil {
		return nil, false
	}
	return principal, true
}

const microsoftSubjectClaim = "http://schemas.xmlsoap.org/ws/2005/05/identity/claims/nameidentifier"

func microsoftIdentityClaims(principal *identity.ClientPrincipal, id string) []identity.Claim {
	claims := []identity.Claim{}
	for _, claim := range principal.Claims {
		if isReservedMicrosoftIdentityClaim(claim.Type) {
			continue
		}
		claims = append(claims, identity.Claim(claim))
	}
	claims = append(claims,
		identity.Claim{Type: "http://schemas.xmlsoap.org/ws/2005/05/identity/claims/name", Value: principal.UserDetails},
		identity.Claim{Type: microsoftSubjectClaim, Value: id},
		identity.Claim{Type: "sub", Value: id},
	)
	if strings.TrimSpace(principal.IdentityProvider) != "" {
		claims = append(claims, identity.Claim{Type: MicrosoftIdentityProviderClaim, Value: principal.IdentityProvider})
	}
	for _, role := range principal.UserRoles {
		claims = append(claims, identity.Claim{Type: "http://schemas.microsoft.com/ws/2008/06/identity/claims/role", Value: role})
	}
	return claims
}

func isReservedMicrosoftIdentityClaim(claimType string) bool {
	return claimType == microsoftSubjectClaim || claimType == "sub" || strings.EqualFold(claimType, MicrosoftIdentityProviderClaim)
}
