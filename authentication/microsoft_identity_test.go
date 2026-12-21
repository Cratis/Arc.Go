package authentication_test

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cratis/arc.go/authentication"
	"github.com/cratis/arc.go/identity"
)

func TestForwardedIdentityExplicitTrustAndReservedClaims(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("x-ms-client-principal-id", "verified")
	r.Header.Set("x-ms-client-principal-name", "required")
	r.Header.Set("x-ms-client-principal", base64.StdEncoding.EncodeToString([]byte(`{"identityProvider":"trusted","userDetails":"name","userRoles":["admin"],"claims":[{"typ":"sub","val":"forged"},{"typ":"URN:CRATIS:ARC:IDENTITY:PROVIDER","val":"forged"}]}`)))
	for _, trust := range []bool{false, true} {
		handler := newMicrosoftIdentityTestHandler(t, trust)
		result, err := handler.Authenticate(t.Context(), r)
		if err != nil {
			t.Fatal(err)
		}
		principal, ok := result.Principal()
		if !trust {
			if ok || result.Failure() != nil {
				t.Fatal("untrusted header used")
			}
			continue
		}
		assertTrustedMicrosoftIdentity(t, principal, ok)
	}
	assertInvalidMicrosoftIdentityHeaders(t, r)
}

func newMicrosoftIdentityTestHandler(t *testing.T, trust bool) authentication.Handler {
	t.Helper()
	handler, err := authentication.MicrosoftIdentityPlatform(authentication.MicrosoftIdentityOptions{TrustForwardedIdentityHeaders: trust})
	if err != nil {
		t.Fatal(err)
	}
	return handler
}

func assertTrustedMicrosoftIdentity(t *testing.T, principal identity.Principal, ok bool) {
	t.Helper()
	switch {
	case !ok, principal.ID() != "verified", !principal.HasRole("admin"):
		t.Fatal(principal)
	}
	if sub, _ := principal.Claim("sub"); sub != "verified" {
		t.Fatal(sub)
	}
	if provider, _ := principal.Claim(authentication.MicrosoftIdentityProviderClaim); provider != "trusted" {
		t.Fatal(provider)
	}
}

func assertInvalidMicrosoftIdentityHeaders(t *testing.T, r *http.Request) {
	t.Helper()
	handler := newMicrosoftIdentityTestHandler(t, true)
	for _, value := range []string{"invalid", "bnVsbA=="} {
		r.Header.Set("x-ms-client-principal", value)
		assertMicrosoftIdentityHeaderRejected(t, handler, r)
	}
	r.Header.Add("x-ms-client-principal-id", "duplicate")
	assertMicrosoftIdentityHeaderRejected(t, handler, r)
	r.Header.Del("x-ms-client-principal-id")
	result, err := handler.Authenticate(t.Context(), r)
	if err != nil || result.Failure() != nil {
		t.Fatal(result, err)
	}
}

func assertMicrosoftIdentityHeaderRejected(t *testing.T, handler authentication.Handler, r *http.Request) {
	t.Helper()
	result, err := handler.Authenticate(t.Context(), r)
	if err != nil || result.Failure() == nil {
		t.Fatal(result, err)
	}
}
