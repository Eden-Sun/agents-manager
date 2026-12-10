package controller

import (
	"errors"
	"strings"
	"testing"
)

func TestNewRefusesMissingDependenciesAndNamesThem(t *testing.T) {
	_, err := New(Deps{})
	if !errors.Is(err, ErrMissingDeps) {
		t.Fatalf("fail closed: %v", err)
	}
	for _, name := range []string{"Store", "Turns", "Quota", "Judge", "Maint", "Faults", "Switch", "Config", "Emit", "Lock"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("missing %s in %v", name, err)
		}
	}
}
