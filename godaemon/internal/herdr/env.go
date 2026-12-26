package herdr

import "reflect"

func envParam(env any) any {
	v := reflect.ValueOf(env)
	if !v.IsValid() || (v.Kind() == reflect.Map || v.Kind() == reflect.Pointer) && v.IsNil() {
		return map[string]string{}
	}
	return env
}
