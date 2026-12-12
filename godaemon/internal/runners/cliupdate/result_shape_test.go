package cliupdate

import (
	"encoding/json"
	"reflect"
	"testing"
)

func sameAsStored(t *testing.T, returned, stored map[string]any) bool {
	t.Helper()
	raw, err := json.Marshal(returned)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(decoded, stored)
}
