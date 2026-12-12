package config

import (
	"fmt"
	"reflect"
	"strings"
)

var rustUnsignedNames = map[reflect.Kind]string{
	reflect.Uint8:  "u8",
	reflect.Uint16: "u16",
	reflect.Uint32: "u32",
	reflect.Uint64: "u64",
	reflect.Uint:   "usize",
}

var rustUsizeFields = map[string]bool{"APIBotCfg.MaxCheckpointBytes": true, "APIBotCfg.MaxToolOutputBytes": true,
	"OpenAIAPIBotCfg.MaxCheckpointBytes": true, "OpenAIAPIBotCfg.MaxToolOutputBytes": true,
	"BuildCfg.MaxConcurrent": true, "BuildCfg.CargoJobs": true, "BuildCfg.TestThreads": true,
	"BuildRemoteCfg.CargoJobs": true, "BuildRemoteCfg.TestThreads": true, "BuildRemoteCfg.MaxSharedDirs": true, "BuildRemoteCfg.MaxConcurrent": true,
	"BuildRemoteHostCfg.CargoJobs": true, "BuildRemoteHostCfg.TestThreads": true, "BuildRemoteHostCfg.MaxSharedDirs": true, "BuildRemoteHostCfg.MaxConcurrent": true}

func checkUnsigned(tree map[string]any) error {
	return walkUnsigned(tree, reflect.TypeOf(Config{}))
}

func walkUnsigned(v any, t reflect.Type) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if name, ok := rustUnsignedNames[t.Kind()]; ok {
		if n, ok := v.(int64); ok && n < 0 {
			return fmt.Errorf("invalid value: integer `%d`, expected %s", n, name)
		}
		return nil
	}
	var subs []any
	switch x := v.(type) {
	case map[string]any:
		if t.Kind() == reflect.Struct {
			for i := 0; i < t.NumField(); i++ {
				f := t.Field(i)
				name, _, _ := strings.Cut(f.Tag.Get("toml"), ",")
				if s, ok := x[name]; ok && name != "" && name != "-" {
					if n, neg := s.(int64); neg && n < 0 && rustUsizeFields[t.Name()+"."+f.Name] {
						return fmt.Errorf("invalid value: integer `%d`, expected usize", n)
					}
					if err := walkUnsigned(s, f.Type); err != nil {
						return err
					}
				}
			}
			return nil
		}
		if t.Kind() != reflect.Map {
			return nil
		}
		for _, s := range x {
			subs = append(subs, s)
		}
	case []map[string]any:
		for _, s := range x {
			subs = append(subs, s)
		}
	case []any:
		subs = x
	}
	if len(subs) == 0 || (t.Kind() != reflect.Map && t.Kind() != reflect.Slice) {
		return nil
	}
	for _, s := range subs {
		if err := walkUnsigned(s, t.Elem()); err != nil {
			return err
		}
	}
	return nil
}
