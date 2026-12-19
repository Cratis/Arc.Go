// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/cratis/arc.go/authentication"
	"github.com/cratis/arc.go/commands"
	"github.com/cratis/arc.go/execution"
	"github.com/cratis/arc.go/tenancy"
	di "github.com/cratis/fundamentals.go/dependencyinjection"
)

func TestBuilderValidatesOptionsInOrder(t *testing.T) {
	scope := &struct{ di.ScopeFactory }{}
	open := func(context.Context) (execution.Resources, error) { return nil, nil }
	invalidTenancy := tenancy.Options{Strategy: tenancy.Subdomain}
	invalidAuthentication := []authentication.Handler{authentication.HandlerFunc(nil)}
	for _, tc := range []struct {
		name    string
		options Options
		want    error
	}{
		{"resource openers conflict", Options{ScopeFactory: scope, OpenResources: open}, ErrInvalidOptions},
		{"negative cleanup", Options{CleanupTimeout: -1}, ErrInvalidOptions},
		{"negative compensation", Options{CommandOperations: commands.OperationOptions{CompensationTimeout: -1}}, ErrInvalidOptions},
		{"tenant selection conflict", Options{TenantResolver: tenancy.ResolverFunc(nil), Tenancy: invalidTenancy}, ErrInvalidOptions},
		{"keepalive below minimum", Options{Observable: ObservableOptions{KeepAliveInterval: time.Millisecond - 1}}, ErrInvalidOptions},
		{"lifetime below minimum", Options{Observable: ObservableOptions{ConnectionLifetime: time.Second - 1}}, ErrInvalidOptions},
		{"malformed correlation header before tenancy", Options{HTTP: HTTPOptions{CorrelationHeader: "Bad:Name"}, Tenancy: invalidTenancy}, ErrInvalidOptions},
		{"controlled correlation header", Options{HTTP: HTTPOptions{CorrelationHeader: "aUtHoRiZaTiOn"}}, ErrInvalidOptions},
		{"non-ASCII correlation header", Options{HTTP: HTTPOptions{CorrelationHeader: "X-İd"}}, ErrInvalidOptions},
		{"tenancy before scope and authentication", Options{Tenancy: invalidTenancy, ScopeFactory: (*struct{ di.ScopeFactory })(nil), Authentication: invalidAuthentication}, tenancy.ErrInvalidOptions},
		{"nil scope before authentication", Options{ScopeFactory: (*struct{ di.ScopeFactory })(nil), Authentication: invalidAuthentication}, ErrInvalidOptions},
		{"nil tenant resolver", Options{TenantResolver: tenancy.ResolverFunc(nil)}, ErrInvalidOptions},
		{"nil membership", Options{Membership: tenancy.MembershipFunc(nil)}, ErrInvalidOptions},
		{"nil dependency catalog", Options{DependencyCatalog: (*struct{ di.Catalog })(nil)}, ErrInvalidOptions},
		{"nil authentication handler", Options{Authentication: invalidAuthentication}, authentication.ErrInvalidHandler},
		{"nil claims transformation", Options{ClaimsTransformations: []authentication.ClaimsTransformation{authentication.ClaimsTransformationFunc(nil)}}, authentication.ErrInvalidHandler},
		{"nil roles provider", Options{RolesProviders: []authentication.RolesProvider{authentication.RolesProviderFunc(nil)}}, authentication.ErrInvalidHandler},
		{"valid header token and observable minima", Options{
			HTTP:       HTTPOptions{CorrelationHeader: "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789!#$%&'*+-.^_`|~"},
			Observable: ObservableOptions{KeepAliveInterval: time.Millisecond, ConnectionLifetime: time.Second},
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewBuilder(tc.options)
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestBuilderDefaultsHTTPAndObservableLimits(t *testing.T) {
	b, err := NewBuilder(Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		got, want any
	}{
		{"HTTP", b.options.HTTP, HTTPOptions{
			MaxBodyBytes: 1 << 20, MaxQueryBytes: 8 << 10, MaxResponseBytes: 16 << 20,
			CorrelationHeader: "X-Correlation-ID", ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second,
			WriteTimeout: 30 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 1 << 20, ShutdownTimeout: 30 * time.Second,
		}},
		{"observable", b.options.Observable, ObservableOptions{
			MaxObservations: 1024, MaximumWait: 5 * time.Minute, CloseGrace: 5 * time.Second, WriteTimeout: 10 * time.Second,
			MaxConnections: 256, MaxConnectionsPerOwner: 8, MaxSubscriptions: 64, MaxOpenings: 32,
			MaxOpeningsPerConnection: 4, MaxQueryIDs: 1024, MaxOutboundJobs: 64, MaxQueuedBytes: 32 << 20,
			MaxStreamingBytes: 256 << 20, KeepAliveInterval: 30 * time.Second, ConnectionLifetime: 12 * time.Hour,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !reflect.DeepEqual(tc.got, tc.want) {
				t.Fatalf("defaults = %+v, want %+v", tc.got, tc.want)
			}
		})
	}
}
