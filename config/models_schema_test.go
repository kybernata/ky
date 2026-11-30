package config

import (
	"reflect"
	"strings"
	"testing"
)

// The walker accepts exactly the names in modelFields and modelAnyKey, so a field
// added to one of these structs without its schema entry would make a definition
// that decodes perfectly unloadable. This test keeps the two in step: every YAML
// field has one entry, every entry names one field, and each entry expects the tag
// or shape the Go type actually has. A schema table is only safe to hand-write
// when drift fails here instead of in someone's catalog.
func TestModelSchemaMatchesStructFields(t *testing.T) {
	shapes := map[reflect.Type]modelShape{
		reflect.TypeOf(Models{}):          shapeDocument,
		reflect.TypeOf(ModelProvider{}):   shapeProvider,
		reflect.TypeOf(ModelAuth{}):       shapeAuth,
		reflect.TypeOf(ModelDefinition{}): shapeDefinition,
		reflect.TypeOf(ModelLimits{}):     shapeLimits,
		reflect.TypeOf(ModelDefaults{}):   shapeDefaults,
	}
	mapShapes := map[reflect.Type]modelShape{
		reflect.TypeOf(map[string]ModelProvider{}):   shapeProviders,
		reflect.TypeOf(map[string]ModelDefinition{}): shapeDefinitions,
	}
	for typ, shape := range shapes {
		fields := modelFields[shape]
		seen := make(map[string]bool, len(fields))
		for i := 0; i < typ.NumField(); i++ {
			field := typ.Field(i)
			name, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
			if name == "-" {
				continue
			}
			seen[name] = true
			rule, ok := fields[name]
			if !ok {
				t.Errorf("%s.%s has no models schema entry", typ.Name(), field.Name)
				continue
			}
			want := modelField{}
			switch field.Type.Kind() {
			case reflect.String:
				want = modelField{tag: "!!str"}
			case reflect.Int:
				want = modelField{tag: "!!int"}
			case reflect.Pointer:
				if field.Type.Elem().Kind() == reflect.Int {
					want = modelField{tag: "!!int"}
				}
			case reflect.Struct:
				want = modelField{shape: shapes[field.Type]}
			case reflect.Map:
				want = modelField{shape: mapShapes[field.Type]}
			}
			if want.tag == "" && want.shape == shapeDocument {
				t.Errorf("%s.%s has a Go type the models schema cannot describe: %s", typ.Name(), field.Name, field.Type)
				continue
			}
			if rule != want {
				t.Errorf("%s.%s has schema %+v, want %+v", typ.Name(), field.Name, rule, want)
			}
		}
		for name := range fields {
			if !seen[name] {
				t.Errorf("models schema shape %d carries %q, which no field declares", shape, name)
			}
		}
	}
	// The catalog and model-list shapes are reached through their map elements, so
	// their any-name entries point at the element struct's shape.
	for shape, elem := range map[modelShape]reflect.Type{
		shapeProviders:   reflect.TypeOf(ModelProvider{}),
		shapeDefinitions: reflect.TypeOf(ModelDefinition{}),
	} {
		if got, want := modelAnyKey[shape], (modelField{shape: shapes[elem]}); got != want {
			t.Errorf("models schema shape %d accepts %+v, want %+v", shape, got, want)
		}
	}
	if want, got := len(shapes)+len(mapShapes), len(modelFields)+len(modelAnyKey); want != got {
		t.Errorf("models schema declares %d shapes, want %d for these structs", got, want)
	}
}
