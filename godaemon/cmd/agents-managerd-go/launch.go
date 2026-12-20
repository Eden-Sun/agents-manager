package main

import (
	"encoding/json"
	"strconv"
	"strings"
)

func noArguments(args []string) bool {
	return len(args) < 2
}

type occupantKind int

const (
	occupantNobody occupantKind = iota
	occupantReady
	occupantStarting
	occupantOther
)

func occupant(status int, body string) occupantKind {
	dec := json.NewDecoder(strings.NewReader(body))
	dec.UseNumber()
	var v map[string]any
	if err := dec.Decode(&v); err != nil {
		return occupantOther
	}
	_, hasErr := v["error"].(string)
	if status == 200 && !hasErr && v["ok"] == true {
		if n, ok := v["db_ms"].(json.Number); ok {
			if _, err := strconv.ParseUint(n.String(), 10, 64); err == nil {
				return occupantReady
			}
		}
	}
	if status == 503 && hasErr {
		if e := v["error"].(string); e == "starting" || e == "db_unavailable" {
			return occupantStarting
		}
	}
	return occupantOther
}
