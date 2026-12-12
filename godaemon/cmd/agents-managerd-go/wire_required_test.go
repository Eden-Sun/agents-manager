package main

import (
	"reflect"
	"slices"
	"sort"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/events"
)

type sessionsStub struct{ events.Sessions }

type globalHooksStub struct{ events.GlobalHooks }

func TestValidateRejectsEventServicesMissingTheirRequiredInputs(t *testing.T) {
	type holder struct {
		Deps struct{ Loop events.GlobalLoop }
	}
	type eventsSample struct {
		global  events.GlobalLoop
		ok      events.GlobalLoop
		worker  *events.Worker
		panes   []events.PaneWatch
		nested  holder
		missing *events.GlobalLoop
	}
	sample := eventsSample{
		global:  events.GlobalLoop{Host: "local"},
		ok:      events.GlobalLoop{Sessions: sessionsStub{}, Hooks: globalHooksStub{}},
		worker:  events.NewWorker(nil, nil),
		panes:   []events.PaneWatch{{Sessions: sessionsStub{}}},
		nested:  holder{},
		missing: nil,
	}
	got := nilFields(reflect.ValueOf(sample), "events", true)
	sort.Strings(got)
	want := []string{
		"events.global.Hooks 是 nil（必要事件輸入）",
		"events.global.Sessions 是 nil（必要事件輸入）",
		"events.missing 是 nil（必要事件輸入）",
		"events.nested.Deps.Loop.Hooks 是 nil（必要事件輸入）",
		"events.nested.Deps.Loop.Sessions 是 nil（必要事件輸入）",
		"events.panes[0].Hooks 是 nil（必要事件輸入）",
		"events.worker.proc 是 nil（必要事件輸入）",
		"events.worker.store 是 nil（必要事件輸入）",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}

	allowedNil["events.global.Hooks"] = "W8"
	allowedNil["events.missing"] = "W8"
	defer delete(allowedNil, "events.global.Hooks")
	defer delete(allowedNil, "events.missing")
	got = nilFields(reflect.ValueOf(sample), "events", true)
	if slices.Contains(got, "events.global.Hooks 是 nil（必要事件輸入）") || slices.Contains(got, "events.missing 是 nil（必要事件輸入）") {
		t.Fatalf("an allowedNil entry with an owning ticket must stay an exception: %q", got)
	}
	if !slices.Contains(got, "events.global.Sessions 是 nil（必要事件輸入）") {
		t.Fatalf("only the listed field is excused: %q", got)
	}
}

func TestRequiredInputsCoverEveryInterfaceInputOfTheEventLoops(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeFor[events.GlobalLoop](), reflect.TypeFor[events.PaneWatch]()} {
		listed := requiredInputs[typ]
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			if f.Type.Kind() == reflect.Interface && !slices.Contains(listed, f.Name) {
				t.Errorf("%s.%s is an input the loop calls but requiredInputs does not check it", typ.Name(), f.Name)
			}
		}
	}
	for typ, names := range requiredInputs {
		for _, n := range names {
			if _, ok := typ.FieldByName(n); !ok {
				t.Errorf("requiredInputs lists %s.%s, which does not exist", typ.Name(), n)
			}
		}
	}
}

func TestValidateReadsEmbeddedStructsAsTheFieldsOfTheirHolder(t *testing.T) {
	type subDeps struct{ Run func() }
	type Half struct {
		Relay *subDeps
		Other func()
	}
	type runtime struct{ Half }
	type partDeps struct{ Half }
	type sample struct {
		runtime runtime
		deps    partDeps
		Half
	}
	got := nilFields(reflect.ValueOf(sample{runtime: runtime{}, deps: partDeps{}}), "s", true)
	sort.Strings(got)
	want := []string{"s.Other 是 nil", "s.Relay 是 nil", "s.deps.Other 是 nil", "s.deps.Relay 是 nil", "s.runtime.Relay 是 nil"}
	if !slices.Equal(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}
