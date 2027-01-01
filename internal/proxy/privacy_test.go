package proxy

import (
	"fmt"
	"reflect"
	"testing"
	"time"
)

func checkPersistedSchema(t reflect.Type, allowed map[string]bool, path string, visiting map[reflect.Type]bool) error {
	if t == reflect.TypeOf(time.Time{}) {
		return nil
	}
	switch t.Kind() {
	case reflect.Struct:
		if visiting[t] {
			return nil
		}
		visiting[t] = true
		defer delete(visiting, t)
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if f.PkgPath != "" {
				continue
			}
			fp := path + "." + f.Name
			if f.Type.Kind() == reflect.String {
				if !allowed[f.Name] {
					return fmt.Errorf("%s: string field %q is not in the persistence allowlist", fp, f.Name)
				}
				continue
			}
			if err := checkPersistedSchema(f.Type, allowed, fp, visiting); err != nil {
				return err
			}
		}
		return nil
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 {
			return fmt.Errorf("%s: byte slice is not allowed in a persisted schema", path)
		}
		return checkPersistedSchema(t.Elem(), allowed, path+"[]", visiting)
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			if err := checkPersistedSchema(t.Key(), allowed, path+"{key}", visiting); err != nil {
				return err
			}
		}
		return checkPersistedSchema(t.Elem(), allowed, path+"[]", visiting)
	case reflect.Pointer:
		return checkPersistedSchema(t.Elem(), allowed, path+"*", visiting)
	case reflect.Bool,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return nil
	default:
		return fmt.Errorf("%s: unsupported persisted type %s", path, t)
	}
}

func TestPersistedStateAndRecentRequestsCannotHoldBodies(t *testing.T) {
	allowed := map[string]bool{
		"SavedAt": true, "LoadDay": true,
		"Provider": true, "Model": true, "Reason": true,
		"TS": true, "RequestID": true, "Alias": true, "ErrorCode": true,
		"Route": true, "StreamBreakCause": true,
	}
	for _, typ := range []reflect.Type{
		reflect.TypeOf(persistedState{}),
		reflect.TypeOf(persistedQuotaState{}),
		reflect.TypeOf(persistedCooldown{}),
		reflect.TypeOf(persistedProviderCooldown{}),
		reflect.TypeOf(persistedKeyCooldown{}),
		reflect.TypeOf(recentRequest{}),
	} {
		if err := checkPersistedSchema(typ, allowed, typ.Name(), map[reflect.Type]bool{}); err != nil {
			t.Fatalf("proxy schema privacy violated: %v", err)
		}
	}
}
