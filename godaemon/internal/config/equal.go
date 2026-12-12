package config

import "reflect"

func Equal(a, b Config) bool { return sameValue(a, b) }

func (c Config) clone() Config {
	out := emptyAsNil(reflect.ValueOf(&c).Elem()).Interface().(Config)
	canonicalProjects(&out)
	return out
}

func sameValue[T any](a, b T) bool {
	return reflect.DeepEqual(emptyAsNil(reflect.ValueOf(&a).Elem()).Interface(), emptyAsNil(reflect.ValueOf(&b).Elem()).Interface())
}

func emptyAsNil(v reflect.Value) reflect.Value {
	out := reflect.New(v.Type()).Elem()
	k := v.Kind()
	if k == reflect.Struct {
		for i := 0; i < v.NumField(); i++ {
			if out.Field(i).CanSet() {
				out.Field(i).Set(emptyAsNil(v.Field(i)))
			}
		}
	} else if k == reflect.Pointer {
		if !v.IsNil() {
			p := reflect.New(v.Type().Elem())
			p.Elem().Set(emptyAsNil(v.Elem()))
			out.Set(p)
		}
	} else if k == reflect.Slice {
		if v.Len() > 0 {
			s := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
			for i := 0; i < v.Len(); i++ {
				s.Index(i).Set(emptyAsNil(v.Index(i)))
			}
			out.Set(s)
		}
	} else if k == reflect.Map {
		if v.Len() > 0 {
			m := reflect.MakeMapWithSize(v.Type(), v.Len())
			for it := v.MapRange(); it.Next(); {
				m.SetMapIndex(it.Key(), emptyAsNil(it.Value()))
			}
			out.Set(m)
		}
	} else {
		out.Set(v)
	}
	return out
}
