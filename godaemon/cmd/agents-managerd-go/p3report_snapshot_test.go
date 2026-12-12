//go:build p3report

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type p3Missing interface{ Missing() []string }

type p3Loop struct {
	Name        string `json:"name"`
	Owner       string `json:"owner"`
	Restartable bool   `json:"restartable"`
}

type p3Step struct {
	Order int    `json:"order"`
	Name  string `json:"name"`
}

type p3Snapshot struct {
	BuildOK          bool                `json:"build_ok"`
	BuildError       string              `json:"build_error,omitempty"`
	ValidateProblems []string            `json:"validate_problems"`
	OpenPorts        []string            `json:"open_ports"`
	WiringMissing    map[string][]string `json:"wiring_missing"`
	AllowedNil       []string            `json:"allowed_nil"`
	Loops            []p3Loop            `json:"loops"`
	KnownLoops       map[string]string   `json:"known_loops"`
	Steps            []p3Step            `json:"recover_steps"`
	StartOK          bool                `json:"start_ok"`
	StartSeconds     float64             `json:"start_seconds"`
	ShutdownLeft     []string            `json:"shutdown_left"`
	DenyCalls        int64               `json:"deny_calls"`
	CoreTables       []p3CoreTables      `json:"core_tables"`
}

func p3Readable(v reflect.Value) reflect.Value {
	c := reflect.New(v.Type()).Elem()
	c.Set(v)
	return c
}

func p3CollectMissing(name string, v reflect.Value, out map[string][]string) {
	if !v.IsValid() {
		return
	}
	if v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return
		}
	}
	if v.CanInterface() {
		if m, ok := v.Interface().(p3Missing); ok {
			if got := m.Missing(); len(got) > 0 {
				out[name] = append([]string(nil), got...)
			}
			return
		}
	}
	if v.Kind() != reflect.Struct {
		return
	}
	r := p3Readable(v)
	for i := 0; i < r.NumField(); i++ {
		f := r.Field(i)
		ff := reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Elem()
		p3CollectMissing(name+"."+r.Type().Field(i).Name, ff, out)
	}
}

func TestP3ReportSnapshot(t *testing.T) {
	snap := p3Snapshot{WiringMissing: map[string][]string{}, KnownLoops: knownLoops}
	for k := range allowedNil {
		snap.AllowedNil = append(snap.AllowedNil, k)
	}
	sort.Strings(snap.AllowedNil)
	defer func() {
		b, err := json.Marshal(snap)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Println("P3REPORT " + string(b))
	}()
	opts := shadowOptions(t)
	opts.shadowRun = true
	watched := []struct{ label, path string }{{"shadow_source", opts.shadowDB}, {"live", db.Path(opts.dataDir)}}
	befores := make([]map[string]p3TableSum, len(watched))
	beforeErrs := make([]error, len(watched))
	for i, w := range watched {
		befores[i], beforeErrs[i] = p3TableSums(w.path)
	}
	defer func() {
		for i, w := range watched {
			snap.CoreTables = append(snap.CoreTables, p3CompareTables(w.label, befores[i], beforeErrs[i], w.path))
		}
	}()
	c, err := buildCoreForTest(t, opts)
	if err != nil {
		snap.BuildError = err.Error()
		return
	}
	snap.BuildOK = true
	if err := c.validate(); err != nil {
		snap.ValidateProblems = strings.Split(err.Error(), "\n")
	}
	rt := reflect.ValueOf(c.rt)
	for name := range pendingPorts {
		if f := rt.FieldByName(name); f.IsValid() && f.IsNil() {
			snap.OpenPorts = append(snap.OpenPorts, name)
		}
	}
	sort.Strings(snap.OpenPorts)
	for _, w := range c.wirings() {
		p3CollectMissing(w.name, reflect.ValueOf(w.value), snap.WiringMissing)
	}
	for _, l := range c.loops {
		snap.Loops = append(snap.Loops, p3Loop{Name: l.name, Owner: knownLoops[l.name], Restartable: l.restartable})
	}
	for _, s := range c.recover {
		snap.Steps = append(snap.Steps, p3Step{Order: s.order, Name: s.name})
	}
	sort.Slice(snap.Steps, func(i, j int) bool { return snap.Steps[i].Order < snap.Steps[j].Order })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	began := time.Now()
	done := make(chan struct{})
	go func() {
		c.start(ctx)
		close(done)
	}()
	select {
	case <-done:
		snap.StartOK = true
	case <-time.After(90 * time.Second):
		cancel()
	}
	snap.StartSeconds = time.Since(began).Seconds()
	snap.ShutdownLeft = c.shutdown(nil)
	snap.DenyCalls = c.deny.Calls()
}
