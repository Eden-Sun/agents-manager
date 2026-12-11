package shadow_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/shadow"
)

func TestComparisonOptionsCarriesEveryComparisonField(t *testing.T) {
	var run shadow.RunOptions
	rv := reflect.ValueOf(&run).Elem()
	dt := reflect.TypeOf(shadow.DiffOptions{})
	var shared []string
	for i := 0; i < rv.NumField(); i++ {
		f := rv.Type().Field(i)
		df, ok := dt.FieldByName(f.Name)
		if !ok || df.Type != f.Type {
			continue
		}
		shared = append(shared, f.Name)
		switch k := f.Type.Kind(); {
		case k == reflect.Bool:
			rv.Field(i).SetBool(true)
		case k == reflect.Int64:
			rv.Field(i).SetInt(7)
		case k == reflect.Slice:
			elem := reflect.New(f.Type.Elem()).Elem()
			switch ek := elem.Kind(); {
			case ek == reflect.String:
				elem.SetString("probe." + f.Name)
			case ek == reflect.Struct:
				elem.Field(0).SetString("probe." + f.Name)
			default:
				t.Fatalf("no probe value for %s", f.Name)
			}
			rv.Field(i).Set(reflect.Append(reflect.MakeSlice(f.Type, 0, 1), elem))
		default:
			t.Fatalf("no probe value for %s (%s)", f.Name, f.Type)
		}
	}
	for _, name := range []string{"IgnoreWSFields", "RemapULIDRefs", "DisableTimestampWindows", "WriteTimestampWhitelist", "DerivedTimestamps", "TimestampSlackMS"} {
		if !slices.Contains(shared, name) {
			t.Fatalf("RunOptions and DiffOptions no longer share %s", name)
		}
	}

	run.DisableTimestampWindows = false
	got := reflect.ValueOf(run.ComparisonOptions())
	for _, name := range shared {
		want := rv.FieldByName(name).Interface()
		have := got.FieldByName(name).Interface()
		if name == "WriteTimestampWhitelist" {
			if !slices.Equal(have.([]string), []string{"probe.WriteTimestampWhitelist"}) {
				t.Errorf("WriteTimestampWhitelist = %v, want the normalized explicit list", have)
			}
			continue
		}
		if name == "DisableTimestampWindows" {
			continue
		}
		if !reflect.DeepEqual(want, have) {
			t.Errorf("ComparisonOptions dropped %s: got %v, want %v", name, have, want)
		}
	}

	run.WriteTimestampWhitelist = nil
	if wl := run.ComparisonOptions().WriteTimestampWhitelist; len(wl) == 0 || !slices.Equal(wl, slices.Sorted(slices.Values(shadow.DefaultWriteTimestampFields))) {
		t.Errorf("an empty whitelist must fall back to the default write-timestamp fields, got %v", wl)
	}

	run.WriteTimestampWhitelist = []string{"turns.created_at"}
	run.DisableTimestampWindows = true
	off := run.ComparisonOptions()
	if !off.DisableTimestampWindows || off.WriteTimestampWhitelist != nil {
		t.Errorf("DisableTimestampWindows must be carried and clear the whitelist, got %v %v", off.DisableTimestampWindows, off.WriteTimestampWhitelist)
	}
}
