package arc_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/authentication"
	"github.com/cratis/arc.go/authorization"
	"github.com/cratis/arc.go/commands"
	"github.com/cratis/arc.go/identity"
	"github.com/cratis/arc.go/metadata"
	"github.com/cratis/arc.go/queries"
)

func TestIdentityFreshUnwrappedAndLegacyCookieExpired(t *testing.T) {
	calls := 0
	b, err := arc.NewBuilder(arc.Options{Authentication: []authentication.Handler{authentication.HostPrincipal()}})
	if err != nil {
		t.Fatal(err)
	}
	if err := arc.RegisterIdentityDetails(b, "custom", identity.DetailsProviderFunc[builderModel](func(context.Context, identity.Context) (identity.Details[builderModel], error) {
		calls++
		return identity.Details[builderModel]{IsUserAuthorized: true, Value: builderModel{Name: "fresh"}}, nil
	})); err != nil {
		t.Fatal(err)
	}
	a, err := buildStarted(t, b)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatal("Build activated provider")
	}
	for _, authenticated := range []bool{false, true, true} {
		checkFreshIdentityRequest(t, a, authenticated)
	}
	if calls != 2 {
		t.Fatal(calls)
	}
}

func checkFreshIdentityRequest(t *testing.T, a *arc.Application, authenticated bool) {
	t.Helper()
	r := httptest.NewRequest("GET", "/.cratis/me", nil)
	r.Header.Set("Cookie", ".cratis-identity=forged")
	if authenticated {
		r = r.WithContext(identity.WithPrincipal(t.Context(), identity.System("admin")))
	}
	w := httptest.NewRecorder()
	w.Header().Set("Vary", "Origin")
	a.ServeHTTP(w, r)
	requireFreshIdentityHeaders(t, w)
	requireFreshIdentityBody(t, w, authenticated)
}

func requireFreshIdentityHeaders(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	switch {
	case w.Header().Get("Cache-Control") != "no-store, private",
		w.Header().Get("Vary") != "Origin, Cookie",
		!strings.Contains(w.Header().Get("Set-Cookie"), "Expires="):
		t.Fatal(w.Header())
	}
}

func requireFreshIdentityBody(t *testing.T, w *httptest.ResponseRecorder, authenticated bool) {
	t.Helper()
	if authenticated {
		switch {
		case w.Code != 200, !strings.Contains(w.Body.String(), `"name":"fresh"`), strings.Contains(w.Body.String(), "isSuccess"):
			t.Fatal(w.Code, w.Body.String())
		}
		return
	}
	switch {
	case w.Code != 401, w.Body.Len() != 0:
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestHostedIdentityDisplayRolesDoNotAuthorizeOperations(t *testing.T) {
	a := buildDisplayRolesApp(t)
	caller := identity.NewPrincipal(identity.PrincipalData{ID: "caller", AuthenticationType: "verified", Roles: []string{"Z", "a", "", "Z"}})
	withRole := identity.NewPrincipal(identity.PrincipalData{ID: caller.ID(), AuthenticationType: "verified", Roles: []string{"B"}})

	t.Run("shared example and legacy cookie", func(t *testing.T) {
		w := send(a, http.MethodGet, "/.cratis/me", &caller, "Cookie", ".cratis-identity=stale")
		requireDisplayRolesView(t, w)
		requireExpiredIdentityCookie(t, w.Result())
	})

	t.Run("provider denial", func(t *testing.T) {
		denied := identity.NewPrincipal(identity.PrincipalData{ID: "denied", AuthenticationType: "verified"})
		w := send(a, http.MethodGet, "/.cratis/me", &denied)
		switch {
		case w.Code != http.StatusForbidden, w.Body.Len() != 0:
			t.Fatalf("denied identity status = %d, body = %s", w.Code, w.Body)
		}
	})

	for _, operation := range []struct{ name, method string }{{"command", http.MethodPost}, {"query", http.MethodGet}} {
		t.Run(operation.name, func(t *testing.T) {
			w := send(a, operation.method, "/protected", &caller)
			switch {
			case w.Code != http.StatusForbidden, !strings.Contains(w.Body.String(), `"isAuthorized":false`):
				t.Fatalf("details-only role must be denied, got %d: %s", w.Code, w.Body)
			}
			w = send(a, operation.method, "/protected", &withRole)
			if w.Code != http.StatusOK {
				t.Fatalf("trusted role must be allowed, got %d: %s", w.Code, w.Body)
			}
		})
	}
}

type displayRolesProfile struct{ Roles []string }

func buildDisplayRolesApp(t *testing.T) *arc.Application {
	t.Helper()
	b, err := arc.NewBuilder(arc.Options{Authentication: []authentication.Handler{authentication.HostPrincipal()}})
	if err != nil {
		t.Fatal(err)
	}
	provider := identity.DetailsWithRolesProviderFunc[displayRolesProfile](func(_ context.Context, caller identity.Context) (identity.DetailsWithRoles[displayRolesProfile], error) {
		return identity.DetailsWithRoles[displayRolesProfile]{
			Details: identity.Details[displayRolesProfile]{IsUserAuthorized: caller.ID() != "denied", Value: displayRolesProfile{Roles: []string{"NestedOnly"}}},
			Roles:   []string{"a", "A", "B", " \t"},
		}, nil
	})
	if err := arc.RegisterIdentityDetails(b, "display", provider); err != nil {
		t.Fatal(err)
	}
	if err := b.Policies().Register("RequiresB", authorization.PolicyFunc(func(_ context.Context, value authorization.Context) (authorization.Decision, error) {
		if value.Principal.HasRole("B") {
			return authorization.Allow(), nil
		}
		return authorization.Deny("missing role"), nil
	}), authorization.PolicyOptions{}); err != nil {
		t.Fatal(err)
	}
	registerDisplayRolesProtectedOperations(t, b)
	a, err := buildStarted(t, b)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func registerDisplayRolesProtectedOperations(t *testing.T, b *arc.Builder) {
	t.Helper()
	commandAccess := metadata.Authorization{Requirements: []metadata.AuthorizationRequirement{{Roles: []string{"B"}}}}
	if err := commands.Register[builderCommand](b, commands.WithPath[builderCommand]("/protected"), commands.WithAuthorization[builderCommand](commandAccess)); err != nil {
		t.Fatal(err)
	}
	queryAccess := metadata.Authorization{Requirements: []metadata.AuthorizationRequirement{{Policy: "RequiresB"}}}
	if err := queries.Register[builderModel](b, "All", queries.Function(func(context.Context, queries.NoArguments) ([]builderModel, error) {
		return []builderModel{}, nil
	}), queries.WithPath[queries.NoArguments]("/protected"), queries.WithAuthorization[queries.NoArguments](queryAccess)); err != nil {
		t.Fatal(err)
	}
}

func requireDisplayRolesView(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("identity status = %d, body = %s", w.Code, w.Body)
	}
	var view identity.View[displayRolesProfile]
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if want := []string{"A", "B", "Z", "a"}; !slices.Equal(view.Roles, want) {
		t.Fatalf("roles = %q, want %q", view.Roles, want)
	}
	if want := []string{"NestedOnly"}; !slices.Equal(view.Details.Roles, want) {
		t.Fatalf("details.roles = %q, want %q", view.Details.Roles, want)
	}
}

func requireExpiredIdentityCookie(t *testing.T, response *http.Response) {
	t.Helper()
	cookies := response.Cookies()
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if len(cookies) != 1 {
		t.Fatalf("expected only legacy cookie expiry, got %v", cookies)
	}
	cookie := cookies[0]
	switch {
	case cookie.Name != ".cratis-identity", cookie.Value != "":
		t.Fatalf("expected empty legacy cookie, got %v", cookie)
	}
	switch {
	case cookie.Expires.IsZero(), !cookie.Expires.Before(time.Now()):
		t.Fatalf("expected expired legacy cookie, got %v", cookie)
	}
}

func TestLegacyCookieExpiryPreservesRemovalAttributesWithSecureDefault(t *testing.T) {
	b, err := arc.NewBuilder(arc.Options{})
	if err != nil {
		t.Fatal(err)
	}
	a, err := buildStarted(t, b)
	if err != nil {
		t.Fatal(err)
	}
	for _, scheme := range []string{"http", "https"} {
		for _, present := range []bool{false, true} {
			serveLegacyCookieExpiry(t, a, scheme, present)
		}
	}
}

func serveLegacyCookieExpiry(t *testing.T, a *arc.Application, scheme string, present bool) {
	t.Helper()
	r := httptest.NewRequest("GET", scheme+"://example.invalid/.cratis/me", nil)
	if present {
		r.Header.Set("Cookie", ".cratis-identity=SECRET")
	}
	w := httptest.NewRecorder()
	a.ServeHTTP(w, r)
	response := w.Result()
	cookies := response.Cookies()
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	switch {
	case present:
		requireLegacyCookieRemoval(t, cookies, scheme)
		requireLegacyCookieRedaction(t, w)
	case len(cookies) != 0:
		t.Fatal(cookies)
	}
}

func requireLegacyCookieRemoval(t *testing.T, cookies []*http.Cookie, scheme string) {
	t.Helper()
	if len(cookies) != 1 {
		t.Fatal(cookies)
	}
	c := cookies[0]
	switch {
	case c.Name != ".cratis-identity", c.Value != "", c.Path != "/", c.Domain != "",
		c.HttpOnly, !c.Secure, c.SameSite != 0, c.MaxAge != 0,
		!c.Expires.Before(time.Now()), c.Expires.Before(time.Now().Add(-25 * time.Hour)):
		t.Fatal(scheme, c)
	}
}

func requireLegacyCookieRedaction(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	for _, attribute := range []string{"HttpOnly", "SameSite", "Max-Age", "SECRET"} {
		if strings.Contains(w.Header().Get("Set-Cookie"), attribute) {
			t.Fatal(w.Header())
		}
	}
}

func TestIdentityAmbiguityFailsWithoutActivation(t *testing.T) {
	b, err := arc.NewBuilder(arc.Options{})
	if err != nil {
		t.Fatal(err)
	}
	p := identity.DetailsProviderFunc[struct{}](func(context.Context, identity.Context) (identity.Details[struct{}], error) {
		t.Fatal("activated")
		return identity.Details[struct{}]{}, nil
	})
	if err := arc.RegisterIdentityDetails(b, "one", p); err != nil {
		t.Fatal(err)
	}
	if err := arc.RegisterIdentityDetails(b, "two", p); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Build(); err == nil {
		t.Fatal("ambiguous provider accepted")
	}
}
