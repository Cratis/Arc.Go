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
	if len(f.entries) != 1 || len(f.schedules) != 1 {
		t.Fatalf("entries=%d schedules=%d", len(f.entries), len(f.schedules))
	}
	got := f.schedules[0]
	if got.Key != "trial:a" || !got.Due.Equal(scheduleDue) || got.Entry.Source != "a" {
		t.Fatalf("schedule=%+v", got)
	}
	if changed, ok := got.Entry.Event.(Changed); !ok || changed.Name != "expired" {
		t.Fatalf("event=%#v", got.Entry.Event)
	}
	if f.commits != 1 {
		t.Fatalf("a schedule must commit with the events in one commit: %d", f.commits)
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
