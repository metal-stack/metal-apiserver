package metal

import (
	"reflect"
	"strings"
	"testing"
)

func TestJSONTagsMatchRethinkDBTags(t *testing.T) {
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
			rethinkTag, hasRethinkTag := field.Tag.Lookup("rethinkdb")
			jsonTag, hasJSONTag := field.Tag.Lookup("json")

			switch {
			case hasRethinkTag != hasJSONTag:
				t.Errorf("%s: rethinkdb tag %q and json tag %q must either both be set or both be omitted", fieldPath, rethinkTag, jsonTag)
			case tagName(rethinkTag) != tagName(jsonTag):
				t.Errorf("%s: json tag name %q differs from rethinkdb tag name %q", fieldPath, tagName(jsonTag), tagName(rethinkTag))
			}

			check(field.Type, fieldPath)
		}
	}

	for _, e := range entities {
		typ := reflect.TypeOf(e)
		check(typ, typ.Name())
	}
}

func tagName(tag string) string {
	name, _, _ := strings.Cut(tag, ",")
	return name
}
