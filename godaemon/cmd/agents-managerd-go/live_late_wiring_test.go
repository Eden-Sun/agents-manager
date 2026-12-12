package main

import (
	"reflect"
	"testing"
)

func TestLiveAgyStatuslineStoreIsLiveAgy(t *testing.T) {
	opts := liveFixture(t)
	c, err := buildCoreForTest(t, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown(nil)
	d := reflect.ValueOf(c.lcObs.statusline).Elem().FieldByName("d")
	agy := d.FieldByName("Agy")
	if agy.IsNil() {
		t.Fatal("statusline Agy dependency is nil in live")
	}
	if got := agy.Elem().Type().Name(); got != "liveAgy" {
		t.Fatalf("statusline Agy dependency is %s; agy reads (Read/LockBot) would reach unset Store.PaneFor/Herdr/Locks", got)
	}
}

func TestLiveSetupModelsListIsAssigned(t *testing.T) {
	opts := liveFixture(t)
	c, err := buildCoreForTest(t, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown(nil)
	if c.lcRun.peers.ModelsList == nil {
		t.Fatal("lifecycle Peers.ModelsList is unset in live: setup effort/model validation would be skipped")
	}
}
