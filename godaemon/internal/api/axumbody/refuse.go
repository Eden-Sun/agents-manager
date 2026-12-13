package axumbody

import (
	"errors"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

var ErrLeft = errors.New("axumbody: left to Rust")

func Decode(r *http.Request, dst any) error {
	raw, ok := axumjson.Buffer(r)
	if err := axumjson.Refusal(r.Header, raw, ok, dst); err != nil {
		return err
	}
	if !ok {
		return axumjson.ErrBodyUnread
	}
	return nil
}

func QueryRefusal(r *http.Request, params ...axumjson.Param) error {
	if err := axumjson.Query(r, params...); err != nil {
		return err
	}
	return ErrLeft
}

func Refuse(w http.ResponseWriter, r *http.Request, err error) bool {
	var rej *axumjson.Refused
	switch {
	case errors.As(err, &rej):
		if d := deps.Current(); d != nil && d.Live {
			axumjson.WriteRefused(w, err)
			return true
		}
		deps.Proxy(w, r)
		return true
	case errors.Is(err, axumjson.ErrBodyUnread):
		Unreadable(w, r)
		return true
	case errors.Is(err, ErrLeft):
		deps.Proxy(w, r)
		return true
	}
	return false
}
