// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package rehearsals_test

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/cratis/arc.go/rehearsals"
)

func TestARehearsalFallsBackToProductionKeyByKey(t *testing.T) {
	configuration := rehearsals.NewConfiguration(map[string]string{
		"PartnerApi:BaseUrl":                    "https://api.partner.com",
		"PartnerApi:ApiKey":                     "production-key-name",
		"rehearsals:Staging:PartnerApi:BaseUrl": "https://sandbox.partner.com",
	})
	if value, _ := configuration.For("").Value("PartnerApi:BaseUrl"); value != "https://api.partner.com" {
		t.Fatal(value)
	}
	staging := configuration.For("staging")
	if value, _ := staging.Value("partnerapi:baseurl"); value != "https://sandbox.partner.com" {
		t.Fatal(value)
	}
	if value, ok := staging.Value("PartnerApi:ApiKey"); !ok || value != "production-key-name" {
		t.Fatal(value)
	}
	assertRehearsalConfigurationSection(t, staging.Section("PartnerApi"))
	if keys := configuration.For("").Section("").Keys(); !slices.Equal(keys, []string{"partnerapi:apikey", "partnerapi:baseurl"}) {
		t.Fatal("production never sees rehearsal overlays", keys)
	}
	set, _ := rehearsals.NewSet(rehearsals.Definition{Name: "Staging"}, rehearsals.Definition{Name: "Trial"})
	if gaps := configuration.Gaps(set, "PartnerApi"); len(gaps) != 1 || gaps[0] != (rehearsals.Gap{Rehearsal: "Trial", Section: "PartnerApi"}) {
		t.Fatal(gaps)
	}
	ctx, _ := set.Enter(t.Context(), "Staging")
	if value, _ := configuration.Current(ctx).Value("PartnerApi:BaseUrl"); value != "https://sandbox.partner.com" {
		t.Fatal(value)
	}
}

func assertRehearsalConfigurationSection(t *testing.T, section rehearsals.Section) {
	t.Helper()
	if !slices.Equal(section.Keys(), []string{"apikey", "baseurl"}) {
		t.Fatal(section.Keys())
	}
	if value, _ := section.Value("BaseUrl"); value != "https://sandbox.partner.com" {
		t.Fatal(value)
	}
}

func TestConfigurationFromEnvironmentReadsDoubleUnderscores(t *testing.T) {
	configuration := rehearsals.ConfigurationFromEnvironment([]string{
		"APP_PartnerApi__BaseUrl=https://api.partner.com",
		"APP_rehearsals__Staging__PartnerApi__BaseUrl=https://sandbox.partner.com",
		"OTHER=ignored",
	}, "APP_")
	if value, _ := configuration.For("Staging").Value("PartnerApi:BaseUrl"); value != "https://sandbox.partner.com" {
		t.Fatal(value)
	}
	if _, ok := configuration.For("").Value("OTHER"); ok {
		t.Fatal("entries without the prefix are left out")
	}
}

type client struct {
	baseURL string
	closed  *atomic.Int32
}

func (c client) Close() error {
	c.closed.Add(1)
	return nil
}

func TestInstancesKeepOnePerRehearsalAndCloseThem(t *testing.T) {
	configuration := rehearsals.NewConfiguration(map[string]string{
		"PartnerApi:BaseUrl":                    "https://api.partner.com",
		"rehearsals:Staging:PartnerApi:BaseUrl": "https://sandbox.partner.com",
	})
	var created, closed atomic.Int32
	failing := true
	instances := rehearsals.NewInstances(configuration, "PartnerApi", func(_ context.Context, rehearsal rehearsals.Name, section rehearsals.Section) (client, error) {
		if rehearsal == "Trial" && failing {
			failing = false
			return client{}, errors.New("the sandbox is down")
		}
		created.Add(1)
		url, _ := section.Value("BaseUrl")
		return client{baseURL: url, closed: &closed}, nil
	})
	production, _ := instances.For(t.Context(), "")
	staging, _ := instances.For(t.Context(), "Staging")
	again, _ := instances.For(t.Context(), "STAGING")
	switch {
	case production.baseURL != "https://api.partner.com", staging.baseURL != "https://sandbox.partner.com", again != staging, created.Load() != 2:
		t.Fatal(production, staging, created.Load())
	}
	if _, err := instances.For(t.Context(), "Trial"); err == nil {
		t.Fatal("a failed creation is returned")
	}
	if trial, err := instances.For(t.Context(), "Trial"); err != nil || trial.baseURL != "https://api.partner.com" {
		t.Fatal("a failed creation is tried again", trial, err)
	}
	if err := instances.Stop(t.Context()); err != nil || closed.Load() != 3 {
		t.Fatal(err, closed.Load())
	}
	if _, err := instances.For(t.Context(), ""); !errors.Is(err, rehearsals.ErrClosed) {
		t.Fatal(err)
	}
}

func TestAQueuedLookupCreatesNothingAfterStop(t *testing.T) {
	ctx := t.Context()
	failure := errors.New("the sandbox is down")
	// A slot's mutex has no way to signal when the second lookup starts waiting.
	for range 200 {
		entered, release, queued := make(chan struct{}), make(chan struct{}), make(chan struct{})
		var calls, closed atomic.Int32
		instances := rehearsals.NewInstances(nil, "PartnerApi", func(context.Context, rehearsals.Name, rehearsals.Section) (client, error) {
			if calls.Add(1) == 1 {
				close(entered)
				<-release
				return client{}, failure
			}
			return client{closed: &closed}, nil
		})
		first, second := make(chan error, 1), make(chan error, 1)
		go func() {
			_, err := instances.For(ctx, "Staging")
			first <- err
		}()
		<-entered
		go func() {
			close(queued)
			_, err := instances.For(ctx, "Staging")
			second <- err
		}()
		<-queued
		runtime.Gosched()
		stopErr := instances.Stop(ctx)
		close(release)
		firstErr, secondErr := <-first, <-second
		if stopErr != nil {
			t.Fatal(stopErr)
		}
		if !errors.Is(firstErr, failure) {
			t.Fatalf("in-flight lookup: got %v, want %v", firstErr, failure)
		}
		if !errors.Is(secondErr, rehearsals.ErrClosed) || calls.Load() != 1 {
			t.Fatalf("queued lookup: got %v and %d factory calls, want ErrClosed and one call", secondErr, calls.Load())
		}
	}
}
