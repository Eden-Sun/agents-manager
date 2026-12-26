package herdr

import "reflect"

func envParam(env any) any {
	v := reflect.ValueOf(env)
	switch v.Kind() {
	case reflect.Invalid:
		return map[string]string{}
	case reflect.Map, reflect.Pointer:
		if v.IsNil() {
			return map[string]string{}
		}
	}
	return env
}
