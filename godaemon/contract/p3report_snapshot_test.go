//go:build p3report

package contract

import (
	"encoding/json"
	"fmt"
	"testing"
)

type p3ScenarioRow struct {
	Name     string   `json:"name"`
	Covers   string   `json:"covers"`
	Needs    []string `json:"needs"`
	WaitsOn  []string `json:"waits_on"`
	Runnable bool     `json:"runnable"`
}

func TestP3ReportScenarioTable(t *testing.T) {
	var rows []p3ScenarioRow
	for _, s := range shadowScenarios {
		rows = append(rows, p3ScenarioRow{Name: s.name, Covers: s.covers, Needs: s.needs, WaitsOn: s.waitsOn, Runnable: s.driver != nil})
	}
	b, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println("P3SCENARIOS " + string(b))
}
