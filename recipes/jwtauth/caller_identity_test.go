// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package jwtauth_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/authentication"
	"github.com/cratis/arc.go/identity"
	"github.com/cratis/arc.go/metadata"
	"github.com/cratis/arc.go/queries"
	"github.com/cratis/arc.go/recipes/internal/fixture"
	"github.com/cratis/arc.go/recipes/jwtauth"
)

// The recipe module is pinned to a published arc.go, so this proves the contract callerIdentity
// parameters rely on: the verified token yields "sub" and "preferred_username" claims.
func TestVerifiedBearerTokenCarriesTheSubAndPreferredUsernameClaims(t *testing.T) {
	bearerHandler := jwtauth.Bearer(
		func(*jwt.Token) (any, error) { return signingKey, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}), jwt.WithIssuer(issuer), jwt.WithAudience(audience), jwt.WithExpirationRequired(),
	)
	app := fixture.New(t, arc.Options{Authentication: []authentication.Handler{bearerHandler}}, func(b *arc.Builder) error {
		return queries.Register[profile](b, "Claims", queries.Function(func(ctx context.Context, _ queries.NoArguments) (profile, error) {
			principal, _ := identity.PrincipalFrom(ctx)
			subject, _ := principal.Claim("sub")
			preferred, _ := principal.Claim("preferred_username")
			return profile{ID: subject, Name: preferred}, nil
		}), queries.WithPath[queries.NoArguments]("/api/claims"), queries.WithAuthorization[queries.NoArguments](metadata.Authorization{AllowAnonymous: true}))
	})
	server := fixture.Serve(t, app.App)
	for _, tc := range []struct {
		name   string
		mutate func(*jwtauth.Claims)
		body   string
	}{
		{"both claims", func(c *jwtauth.Claims) { c.PreferredUsername = "ada.l" }, `"id":"ada","name":"ada.l"`},
		{"no preferred username", nil, `"id":"ada","name":""`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := fixture.Do(t, server, http.MethodGet, "/api/claims", "", bearer(sign(t, jwt.SigningMethodHS256, signingKey, claims(tc.mutate))))
			if r.Status != http.StatusOK || !strings.Contains(r.Body, tc.body) {
				t.Fatalf("got %d %q", r.Status, r.Body)
			}
		})
	}
}
