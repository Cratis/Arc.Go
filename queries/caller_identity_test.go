// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package queries_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cratis/arc.go/identity"
	"github.com/cratis/arc.go/queries"
	"github.com/cratis/arc.go/serialization"
)

type identityArgs struct {
	Search string `json:"search"`
	Owner  string `json:"owner" query:"callerIdentity=id"`
	Who    string `json:"who" query:"callerIdentity=userName"`
}

func identityPipeline(t *testing.T, captured *identityArgs, calls *int) queries.Pipeline {
	t.Helper()
	var r queries.Registry
	mustRegister(t, queries.Register[Item](&r, "Mine", queries.Function(func(_ context.Context, a identityArgs) (Item, error) {
		*captured = a
		*calls++
		return Item{Name: a.Owner + "|" + a.Who}, nil
	}), public[identityArgs]()))
	return build(t, &r, queries.PipelineOptions{})
}

func principalWith(authenticated bool, claims ...identity.Claim) context.Context {
	data := identity.PrincipalData{ID: "not-the-subject", Name: "Fallback Name", Claims: claims}
	if authenticated {
		data.AuthenticationType = "test"
	}
	return identity.WithPrincipal(context.Background(), identity.NewPrincipal(data))
}

func TestCallerIdentityFillsFromTheSubClaimNeverThePrincipalID(t *testing.T) {
	var captured identityArgs
	calls := 0
	p := identityPipeline(t, &captured, &calls)
	for _, tc := range []struct {
		name         string
		claims       []identity.Claim
		owner, who   string
		wantRefusal  bool
		spoofRequest bool
	}{
		{name: "sub and preferred username are injected exactly as carried", claims: []identity.Claim{{Type: "sub", Value: " u1 "}, {Type: "preferred_username", Value: " ada "}}, owner: " u1 ", who: " ada "},
		{name: "name fallback", claims: []identity.Claim{{Type: "sub", Value: "u1"}}, owner: "u1", who: "Fallback Name"},
		{name: "missing sub", claims: []identity.Claim{{Type: "preferred_username", Value: "ada"}}, wantRefusal: true},
		{name: "blank sub", claims: []identity.Claim{{Type: "sub", Value: " \t"}}, wantRefusal: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls = 0
			captured = identityArgs{}
			arguments, err := queries.NewArguments(map[string]any{"OWNER": "evil", "Who": "evil", "search": "q"})
			if err != nil {
				t.Fatal(err)
			}
			result, err := p.Perform(principalWith(true, tc.claims...), "Item.Mine", queries.NewRequest(arguments, queries.Parameters{}))
			if tc.wantRefusal {
				if err != nil || result.IsAuthorized() || calls != 0 {
					t.Fatal(result.IsAuthorized(), calls, err)
				}
				return
			}
			if err != nil || !result.IsAuthorized() || captured.Owner != tc.owner || captured.Who != tc.who || captured.Search != "q" {
				t.Fatal(captured, err)
			}
		})
	}
}

func TestCallerIdentityRefusesAnUnauthenticatedPrincipalCarryingClaims(t *testing.T) {
	var captured identityArgs
	calls := 0
	p := identityPipeline(t, &captured, &calls)
	result, err := p.Perform(principalWith(false, identity.Claim{Type: "sub", Value: "u1"}), "Item.Mine", queries.NewRequest(queries.Arguments{}, queries.Parameters{}))
	if err != nil || result.IsAuthorized() || calls != 0 {
		t.Fatal(result.IsAuthorized(), calls, err)
	}
	result, err = p.Perform(context.Background(), "Item.Mine", queries.NewRequest(queries.Arguments{}, queries.Parameters{}))
	if err != nil || result.IsAuthorized() || calls != 0 {
		t.Fatal(result.IsAuthorized(), calls, err)
	}
}

func TestCallerIdentityRefusalPrecedesPagingValidation(t *testing.T) {
	var captured identityArgs
	calls := 0
	p := identityPipeline(t, &captured, &calls)
	result, err := p.Perform(context.Background(), "Item.Mine", queries.NewRequest(queries.Arguments{}, queries.Parameters{Paging: queries.Paging{IsPaged: true, Size: 0, Page: -1}}))
	if err != nil || result.IsAuthorized() || len(result.Details().ValidationResults) != 0 || calls != 0 {
		t.Fatal(result.IsAuthorized(), result.Details().ValidationResults, calls, err)
	}
}

func TestCallerIdentityParametersAreNotWireParameters(t *testing.T) {
	var r queries.Registry
	mustRegister(t, queries.Register[Item](&r, "Mine", queries.Function(func(context.Context, identityArgs) (Item, error) { return Item{}, nil }), public[identityArgs]()))
	registration, ok := build(t, &r, queries.PipelineOptions{}).Lookup("Item.Mine")
	if !ok {
		t.Fatal("not registered")
	}
	parameters := registration.Parameters()
	if len(parameters) != 1 || parameters[0].Name != "search" || !registration.RequiresCallerIdentity() {
		t.Fatal(parameters)
	}
}

type (
	ptrIdentity struct {
		Owner *string `json:"owner" query:"callerIdentity=id"`
	}
	intIdentity struct {
		Owner int `json:"owner" query:"callerIdentity=id"`
	}
	listIdentity struct {
		Owner []string `json:"owner" query:"callerIdentity=id"`
	}
	optionalIdentity struct {
		Owner serialization.Optional[string] `json:"owner" query:"callerIdentity=id"`
	}
	unknownPart struct {
		Owner string `json:"owner" query:"callerIdentity=sub"`
	}
	noPart struct {
		Owner string `json:"owner" query:"callerIdentity"`
	}
	miscased struct {
		Owner string `json:"owner" query:"CallerIdentity=id"`
	}
	withRequired struct {
		Owner string `json:"owner" query:"callerIdentity=id,required"`
	}
	withDefault struct {
		Owner string `json:"owner" query:"callerIdentity=id,default=x"`
	}
	unexportedTag struct {
		Search string `json:"search"`
		owner  string `query:"callerIdentity=id"`
	}
	hiddenTag struct {
		Search string `json:"search"`
		Owner  string `json:"-" query:"callerIdentity=id"`
	}
	nestedInner struct {
		Owner string `json:"owner" query:"callerIdentity=id"`
	}
	nestedIdentity struct {
		Inner nestedInner `json:"inner"`
	}
	listNested struct {
		Inner []nestedInner `json:"inner"`
	}
	mapNested struct {
		Inner map[string]nestedInner `json:"inner"`
	}
	pointerNested struct {
		Inner *nestedInner `json:"inner"`
	}
	declaredTwice struct {
		A string `json:"owner" query:"callerIdentity=id"`
		B string `json:"OWNER" query:"callerIdentity=userName"`
	}
	ordinarySameName struct {
		Owner string `json:"ownerId" query:"callerIdentity=id"`
		Other string `json:"OWNERID"`
	}
	declaredShadowsWire struct {
		Owner string `json:"x" query:"callerIdentity=id"`
		Other string `json:"owner"`
	}
	hostPage struct {
		Owner string `json:"Page" query:"callerIdentity=id"`
	}
	hostPageSize struct {
		Owner string `json:"pageSize" query:"callerIdentity=id"`
	}
	hostSortBy struct {
		Owner string `json:"SORTBY" query:"callerIdentity=id"`
	}
	hostSortDirection struct {
		Owner string `json:"sortDirection" query:"callerIdentity=id"`
	}
	hostWait struct {
		Owner string `json:"waitForFirstResult" query:"callerIdentity=id"`
	}
	hostWaitTimeout struct {
		Owner string `json:"waitForFirstResultTimeout" query:"callerIdentity=id"`
	}
	hostTenant struct {
		Owner string `json:"tenantId" query:"callerIdentity=id"`
	}
	hostRehearsal struct {
		Owner string `json:"rehearsal" query:"callerIdentity=id"`
	}
	hostCulture struct {
		Owner string `json:"ui-culture" query:"callerIdentity=id"`
	}
	hostDeclared struct {
		Page string `json:"owner" query:"callerIdentity=id"`
	}
	hostDeclaredCI struct {
		TenantID string `json:"x" query:"callerIdentity=id"`
	}
)

type wrap[T any] struct {
	Inner T `json:"inner"`
}

type deepMarker = wrap[wrap[wrap[wrap[wrap[wrap[wrap[wrap[wrap[wrap[wrap[wrap[wrap[wrap[nestedInner]]]]]]]]]]]]]]

// held reads the unexported field, which exists only to carry a misplaced marker.
func (u unexportedTag) held() string { return u.owner }

func registerIdentity[A any](name string) error {
	var r queries.Registry
	return queries.Register[Item](&r, name, queries.Function(func(context.Context, A) (Item, error) { return Item{}, nil }), public[A]())
}

func TestCallerIdentityUnsupportedDeclarationsFailRegistrationNamingTheParameter(t *testing.T) {
	for _, tc := range []struct {
		name      string
		register  func() error
		parameter string
	}{
		{"pointer to string", func() error { return registerIdentity[ptrIdentity]("Q") }, "Owner"},
		{"integer", func() error { return registerIdentity[intIdentity]("Q") }, "Owner"},
		{"list", func() error { return registerIdentity[listIdentity]("Q") }, "Owner"},
		{"optional", func() error { return registerIdentity[optionalIdentity]("Q") }, "Owner"},
		{"unknown part", func() error { return registerIdentity[unknownPart]("Q") }, "Owner"},
		{"missing part", func() error { return registerIdentity[noPart]("Q") }, "Owner"},
		{"miscased marker", func() error { return registerIdentity[miscased]("Q") }, "Owner"},
		{"combined with required", func() error { return registerIdentity[withRequired]("Q") }, "Owner"},
		{"combined with default", func() error { return registerIdentity[withDefault]("Q") }, "Owner"},
		{"unexported field", func() error { return registerIdentity[unexportedTag]("Q") }, "owner"},
		{"hidden from json", func() error { return registerIdentity[hiddenTag]("Q") }, "Owner"},
		{"nested struct", func() error { return registerIdentity[nestedIdentity]("Q") }, "Owner"},
		{"list of structs", func() error { return registerIdentity[listNested]("Q") }, "Owner"},
		{"map of structs", func() error { return registerIdentity[mapNested]("Q") }, "Owner"},
		{"pointer to struct", func() error { return registerIdentity[pointerNested]("Q") }, "Owner"},
		{"fourteen levels deep", func() error { return registerIdentity[deepMarker]("Q") }, "Owner"},
		{"declared twice under one name", func() error { return registerIdentity[declaredTwice]("Q") }, "B"},
		{"ordinary parameter with the same name", func() error { return registerIdentity[ordinarySameName]("Q") }, "Owner"},
		{"declared name shadows an ordinary wire name", func() error { return registerIdentity[declaredShadowsWire]("Q") }, "Owner"},
		{"page", func() error { return registerIdentity[hostPage]("Q") }, "Owner"},
		{"pageSize", func() error { return registerIdentity[hostPageSize]("Q") }, "Owner"},
		{"sortBy", func() error { return registerIdentity[hostSortBy]("Q") }, "Owner"},
		{"sortDirection", func() error { return registerIdentity[hostSortDirection]("Q") }, "Owner"},
		{"waitForFirstResult", func() error { return registerIdentity[hostWait]("Q") }, "Owner"},
		{"waitForFirstResultTimeout", func() error { return registerIdentity[hostWaitTimeout]("Q") }, "Owner"},
		{"tenantId", func() error { return registerIdentity[hostTenant]("Q") }, "Owner"},
		{"rehearsal", func() error { return registerIdentity[hostRehearsal]("Q") }, "Owner"},
		{"culture", func() error { return registerIdentity[hostCulture]("Q") }, "Owner"},
		{"declared name read by the host", func() error { return registerIdentity[hostDeclared]("Q") }, "Page"},
		{"declared tenant name", func() error { return registerIdentity[hostDeclaredCI]("Q") }, "TenantID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.register()
			var failure *queries.CallerIdentityError
			if !errors.Is(err, queries.ErrInvalidCallerIdentity) || !errors.As(err, &failure) || failure.Parameter != tc.parameter || !strings.Contains(err.Error(), tc.parameter) {
				t.Fatalf("got %v (%T), want a caller identity refusal naming %q", err, err, tc.parameter)
			}
		})
	}
}

func TestRegistrationRejectsRepeatedQueryTags(t *testing.T) {
	type (
		identitySecond struct {
			Owner string `json:"owner" query:"" query:"callerIdentity=id"` //nolint:staticcheck // A repeated query tag is the case under test.
		}
		identityFirst struct {
			Owner string `query:"callerIdentity=id" query:""` //nolint:staticcheck // A repeated query tag is the case under test.
		}
		noIdentity struct {
			Owner string `query:"" query:"default=x"` //nolint:staticcheck // A repeated query tag is the case under test.
		}
		hiddenIdentity struct {
			Hidden identitySecond `json:"-"`
		}
	)
	for _, tc := range []struct {
		name     string
		register func(string) error
	}{
		{"caller identity in the second tag", registerIdentity[identitySecond]},
		{"caller identity in the first tag", registerIdentity[identityFirst]},
		{"no caller identity", registerIdentity[noIdentity]},
		{"hidden nested field", registerIdentity[hiddenIdentity]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var declaration *queries.CallerIdentityError
			if err := tc.register("Q"); !errors.As(err, &declaration) || declaration.Parameter != "Owner" {
				t.Fatalf("expected a declaration error naming Owner, got %v", err)
			}
		})
	}
}

func TestCallerIdentityConfiguredTenantQueryKeyIsReservedAtBuild(t *testing.T) {
	type tenantKey struct {
		Owner string `json:"TenantKey" query:"callerIdentity=id"`
	}
	register := func() *queries.Registry {
		var r queries.Registry
		mustRegister(t, queries.Register[Item](&r, "Q", queries.Function(func(context.Context, tenantKey) (Item, error) { return Item{}, nil }), public[tenantKey]()))
		return &r
	}
	if _, err := register().Build(queries.PipelineOptions{}); err != nil {
		t.Fatal("not reserved without configuration:", err)
	}
	var failure *queries.CallerIdentityError
	if _, err := register().Build(queries.PipelineOptions{ReservedRequestKeys: []string{"tenantkey"}}); !errors.As(err, &failure) || failure.Parameter != "Owner" {
		t.Fatal(err)
	}
}

type (
	markerFree struct {
		Search   string `json:"callerIdentity"`
		TenantID string `json:"tenantId"`
		Purpose  string `json:"rehearsal"`
		Limit    int32  `json:"limit" query:"default=5"`
		hidden   string
	}
)

func (m markerFree) held() string { return m.hidden }

// Declarations that were valid before caller identity existed, and carry no marker, still register.
func TestDeclarationsWithoutACallerIdentityMarkerStillRegister(t *testing.T) {
	var r queries.Registry
	mustRegister(t, queries.Register[Item](&r, "Plain", queries.Function(func(context.Context, markerFree) (Item, error) { return Item{}, nil }), public[markerFree]()))
	p := build(t, &r, queries.PipelineOptions{ReservedRequestKeys: []string{"tenantkey"}})
	registration, ok := p.Lookup("Item.Plain")
	if !ok || registration.RequiresCallerIdentity() {
		t.Fatal("not registered as an ordinary query")
	}
	result, err := p.Perform(context.Background(), "Item.Plain", queries.NewRequest(queries.Arguments{}, queries.Parameters{}))
	if err != nil || !result.IsAuthorized() {
		t.Fatal(result.Details(), err)
	}
}

// The unexported members exist only to carry markers and defaults; they are never filled by Arc.
func TestUnexportedMembersAreNeverFilledByTheFramework(t *testing.T) {
	if (unexportedTag{}).held() != "" || (markerFree{}).held() != "" {
		t.Fatal("unexported members must stay zero")
	}
}

type aliasArgs struct {
	Search string `json:"search"`
	Owner  string `json:"owner" query:"callerIdentity=id"`
}

// A custom binding may target the identity field under another name; the claim must still win.
func TestCallerIdentityWinsOverAnAliasBindingThatTargetsTheIdentityField(t *testing.T) {
	var r queries.Registry
	var captured aliasArgs
	mustRegister(t, queries.Register[Item](&r, "Alias", queries.Function(func(_ context.Context, a aliasArgs) (Item, error) {
		captured = a
		return Item{}, nil
	}), public[aliasArgs](), queries.WithArguments(
		queries.BindArgument("alias", func(a *aliasArgs, s string) { a.Owner = s }, queries.ArgumentOptions[string]{DecodeText: func(s string) (string, error) { return s, nil }}),
	)))
	p := build(t, &r, queries.PipelineOptions{})
	arguments, err := queries.NewArguments(map[string]any{"alias": "evil"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := principalWith(true, identity.Claim{Type: "sub", Value: "u1"})
	if _, err := p.Perform(ctx, "Item.Alias", queries.NewRequest(arguments, queries.Parameters{})); err != nil || captured.Owner != "u1" {
		t.Fatalf("owner %q, err %v", captured.Owner, err)
	}
}

type sharedIdentity struct {
	Owner string `json:"owner" query:"callerIdentity=id"`
}
type pointerEmbedded struct {
	*sharedIdentity
	Search string `json:"search"`
}
type loop []loop
type hiddenLoop struct {
	Search string `json:"search"`
	Hidden loop   `json:"-"`
}
type markedLoop []markedLoopItem
type markedLoopItem struct {
	Items markedLoop
	Owner string `query:"callerIdentity=id"`
}
type hiddenMarkedLoop struct {
	Search string     `json:"search"`
	Hidden markedLoop `json:"-"`
}
type defaultNamedMarker struct {
	Search string `json:"search" query:"default=callerIdentity"`
}
type embeddedA struct {
	Owner string `json:"ownerA" query:"callerIdentity=id"`
}
type embeddedB struct {
	Owner string `json:"ownerB" query:"callerIdentity=id"`
}
type embeddedBoth struct {
	embeddedA
	embeddedB
}

func TestCallerIdentityReviewDeclarations(t *testing.T) {
	for _, tc := range []struct {
		name     string
		register func() error
		fails    bool
	}{
		{"pointer embedding on the path is refused", func() error { return registerIdentity[pointerEmbedded]("Q") }, true},
		{"a hidden self-referencing collection terminates", func() error { return registerIdentity[hiddenLoop]("Q") }, false},
		{"a marker inside a hidden self-referencing collection is refused", func() error { return registerIdentity[hiddenMarkedLoop]("Q") }, true},
		{"a marker word in a default value is not a marker", func() error { return registerIdentity[defaultNamedMarker]("Q") }, false},
		{"same Go name on two embedded paths is a duplicate", func() error { return registerIdentity[embeddedBoth]("Q") }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			done := make(chan error, 1)
			go func() { done <- tc.register() }()
			select {
			case err := <-done:
				if tc.fails != errors.Is(err, queries.ErrInvalidCallerIdentity) && (tc.fails || err != nil) {
					t.Fatalf("fails=%v, got %v", tc.fails, err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("registration hangs")
			}
		})
	}
}

type mapLoop map[*mapLoop]string
type hiddenMapLoop struct {
	Search string  `json:"search"`
	Hidden mapLoop `json:"-"`
}

// A hidden map that names itself in its key type must not exhaust the stack at registration.
func TestHiddenSelfReferencingMapKeyTerminatesAtRegistration(t *testing.T) {
	if err := registerIdentity[hiddenMapLoop]("Q"); err != nil {
		t.Fatal(err)
	}
}
