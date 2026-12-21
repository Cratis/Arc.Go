// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package chronicle_test

import (
	"context"
	"testing"
	"time"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/commands"
	c "github.com/cratis/arc.go/integrations/chronicle"
)

var scheduleDue = time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

func scheduling(t *testing.T, f *fakeFactory, handle func(Change, context.Context) (c.EventBatch, error)) *arc.Application {
	t.Helper()
	builder, integration := setup(t, f)
	must(t, integration.Install(builder))
	must(t, commands.Register[Change](builder, commands.Handle(handle), commands.WithNoResponse[Change]()))
	return start(t, builder)
}

func TestReturnedSchedulesAreStagedWithTheEventsAtTheCommandSource(t *testing.T) {
	f := &fakeFactory{result: c.CommitResult{Report: commands.CompletionReport{Disposition: commands.Committed}}}
	app := scheduling(t, f, func(Change, context.Context) (c.EventBatch, error) {
		return c.EventsWithSchedules(
			[]c.EventValue{c.EventForSource("a", Changed{Name: "granted"})},
			c.ScheduleForSource("trial:a", scheduleDue, "a", Changed{Name: "expired"})), nil
	})

	result, err := app.Commands().Execute(t.Context(), Change{ID: "a"})
	if err != nil || !result.IsSuccess() {
		t.Fatal(result, err)
	}
	assertSchedulesTestStagedTogether(t, f)
	got := f.schedules[0]
	switch {
	case got.Key != "trial:a", !got.Due.Equal(scheduleDue), got.Entry.Source != "a":
		t.Fatalf("schedule=%+v", got)
	}
	if changed, ok := got.Entry.Event.(Changed); !ok || changed.Name != "expired" {
		t.Fatalf("event=%#v", got.Entry.Event)
	}
	if f.commits != 1 {
		t.Fatalf("a schedule must commit with the events in one commit: %d", f.commits)
	}
}

func TestReturnedSchedulesInheritTheCommandSubjectUnlessExplicit(t *testing.T) {
	for _, tc := range []struct {
		name          string
		configured    string
		response      any
		options       []c.EventOption
		wantImmediate string
		wantScheduled string
	}{
		{name: "configured", configured: "configured-subject", wantImmediate: "configured-subject", wantScheduled: "configured-subject"},
		{name: "response", response: c.Subject("response-subject"), wantImmediate: "response-subject", wantScheduled: "response-subject"},
		{name: "response overrides configured", configured: "configured-subject", response: c.Subject("response-subject"), wantImmediate: "response-subject", wantScheduled: "response-subject"},
		{name: "explicit overrides inherited", configured: "configured-subject", response: c.Subject("response-subject"), options: []c.EventOption{c.WithSubject("schedule-subject")}, wantImmediate: "response-subject", wantScheduled: "schedule-subject"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeFactory{result: c.CommitResult{Report: commands.CompletionReport{Disposition: commands.Committed}}}
			builder, integration := setup(t, f)
			if tc.configured != "" {
				must(t, c.ConfigureCommand[Change](integration, c.CommandOptions{Subject: func(any) *string { return &tc.configured }}))
			}
			must(t, integration.Install(builder))
			must(t, commands.Register[Change](builder, commands.Handle(func(Change, context.Context) (commands.Outcome[commands.NoResponse], error) {
				batch := c.EventsWithSchedules(
					[]c.EventValue{c.EventForSource("a", Changed{Name: "granted"})},
					c.Schedule("trial:a", scheduleDue, Changed{Name: "expired"}, tc.options...))
				return commands.Effects[commands.NoResponse](batch, tc.response), nil
			})))

			result, err := start(t, builder).Commands().Execute(t.Context(), Change{ID: "a"})
			if err != nil || !result.IsSuccess() {
				t.Fatal(result, err)
			}
			assertSchedulesTestStagedTogether(t, f)
			assertStagedSubject(t, "immediate", f.entries[0].Subject, tc.wantImmediate)
			assertStagedSubject(t, "scheduled", f.schedules[0].Entry.Subject, tc.wantScheduled)
		})
	}
}

func assertSchedulesTestStagedTogether(t *testing.T, f *fakeFactory) {
	t.Helper()
	if len(f.entries) != 1 || len(f.schedules) != 1 {
		t.Fatalf("entries=%d schedules=%d", len(f.entries), len(f.schedules))
	}
}

func assertStagedSubject(t *testing.T, kind string, got *string, want string) {
	t.Helper()
	if got == nil {
		t.Errorf("%s subject is unset, want %q", kind, want)
	} else if *got != want {
		t.Errorf("%s subject = %q, want %q", kind, *got, want)
	}
}

func TestAScheduleWithoutAnEventIsRefusedBeforeAnythingIsStaged(t *testing.T) {
	f := &fakeFactory{result: c.CommitResult{Report: commands.CompletionReport{Disposition: commands.Committed}}}
	app := scheduling(t, f, func(Change, context.Context) (c.EventBatch, error) {
		return c.EventsWithSchedules(nil, c.Schedule("trial", scheduleDue, Changed{Name: "expired"})), nil
	})

	result, err := app.Commands().Execute(t.Context(), Change{ID: "a"})
	if err == nil && result.IsSuccess() {
		t.Fatal("a schedule with nothing to commit it with must not succeed")
	}
	if len(f.schedules) != 0 || len(f.entries) != 0 {
		t.Fatalf("entries=%d schedules=%d", len(f.entries), len(f.schedules))
	}
}

func TestASchedulesKeyTwiceOrBlankIsRefused(t *testing.T) {
	for name, schedules := range map[string][]c.ScheduleValue{
		"a key twice": {c.Schedule("k", scheduleDue, Changed{}), c.Schedule("k", scheduleDue, Changed{})},
		"a blank key": {c.Schedule("  ", scheduleDue, Changed{})},
		"no due time": {c.Schedule("k", time.Time{}, Changed{})},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeFactory{result: c.CommitResult{Report: commands.CompletionReport{Disposition: commands.Committed}}}
			app := scheduling(t, f, func(Change, context.Context) (c.EventBatch, error) {
				return c.EventsWithSchedules([]c.EventValue{c.EventForSource("a", Changed{Name: "granted"})}, schedules...), nil
			})

			result, err := app.Commands().Execute(t.Context(), Change{ID: "a"})
			if err == nil && result.IsSuccess() {
				t.Fatal("an invalid schedule must not succeed")
			}
			if len(f.schedules) != 0 || len(f.entries) != 0 {
				t.Fatalf("entries=%d schedules=%d", len(f.entries), len(f.schedules))
			}
		})
	}
}
