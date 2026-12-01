package metal

import (
	"reflect"
	"testing"
)

func TestEntitiesHaveJSONTags(t *testing.T) {
	entities := []any{
		IP{},
		Machine{},
		Size{},
		SizeImageConstraint{},
		SizeReservation{},
		Partition{},
		Network{},
		FilesystemLayout{},
		Image{},
		Switch{},
		SwitchStatus{},
		ProvisioningEventContainer{},
	}

	pkgPath := reflect.TypeFor[Machine]().PkgPath()
	visited := map[reflect.Type]bool{}

	var check func(typ reflect.Type, path string)
	check = func(typ reflect.Type, path string) {
		for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array || typ.Kind() == reflect.Map {
			typ = typ.Elem()
		}
		if typ.Kind() != reflect.Struct || typ.PkgPath() != pkgPath || visited[typ] {
			return
		}
		visited[typ] = true

		for field := range typ.Fields() {
			if !field.IsExported() {
				continue
			}

			fieldPath := path + "." + field.Name

			if _, ok := field.Tag.Lookup("json"); !ok && !field.Anonymous {
				t.Errorf("%s: json tag is missing", fieldPath)
			}

			for _, key := range []string{"rethinkdb", "gorethink"} {
				if tag, ok := field.Tag.Lookup(key); ok {
					t.Errorf("%s: %s tag %q is not allowed, use the json tag instead", fieldPath, key, tag)
				}
			}

			check(field.Type, fieldPath)
		}
	}

	for _, e := range entities {
		typ := reflect.TypeOf(e)
		check(typ, typ.Name())
	}
}
