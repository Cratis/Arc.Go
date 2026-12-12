// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package rehearsals_test

import (
	"context"
	"errors"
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
	section := staging.Section("PartnerApi")
	if !slices.Equal(section.Keys(), []string{"apikey", "baseurl"}) {
		t.Fatal(section.Keys())
	}
	if value, _ := section.Value("BaseUrl"); value != "https://sandbox.partner.com" {
		t.Fatal(value)
	}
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
	if production.baseURL != "https://api.partner.com" || staging.baseURL != "https://sandbox.partner.com" || again != staging || created.Load() != 2 {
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
