package config_test

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/kybernata/ky/config"
)

// The editor schema's overlay and composed forms share all field definitions.
// Keep those fields aligned with the public types used by runtime validation.
func TestIntegrationEditorSchemaFields(t *testing.T) {
	data, err := os.ReadFile("schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema map[string]any
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	definitions := schema["$defs"].(map[string]any)
	var check func(reflect.Type, map[string]any)
	check = func(typ reflect.Type, node map[string]any) {
		if ref, ok := node["$ref"].(string); ok {
			node = definitions[strings.TrimPrefix(ref, "#/$defs/")].(map[string]any)
		}
		if typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		switch typ.Kind() {
		case reflect.Struct:
			properties := node["properties"].(map[string]any)
			if len(properties) != typ.NumField() {
				t.Fatalf("schema %s has %d fields, want %d", typ.Name(), len(properties), typ.NumField())
			}
			for i := 0; i < typ.NumField(); i++ {
				field := typ.Field(i)
				key, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
				child, ok := properties[key].(map[string]any)
				if !ok {
					t.Fatalf("schema %s missing %s", typ.Name(), key)
				}
				check(field.Type, child)
			}
		case reflect.Map:
			if node["type"] != "object" {
				t.Fatalf("map %s schema is not object", typ)
			}
			if typ.Elem().Kind() == reflect.Interface {
				if node["propertyNames"] != nil || node["additionalProperties"] != nil {
					t.Fatal("owner options must not impose property-name or value semantics")
				}
				return
			}
			if child, ok := node["additionalProperties"].(map[string]any); ok {
				check(typ.Elem(), child)
			} else {
				for _, child := range node["properties"].(map[string]any) {
					check(typ.Elem(), child.(map[string]any))
				}
			}
		case reflect.Slice:
			if node["type"] != "array" {
				t.Fatalf("slice %s schema is not array", typ)
			}
			check(typ.Elem(), node["items"].(map[string]any))
		default:
			want := map[reflect.Kind]string{reflect.String: "string", reflect.Bool: "boolean", reflect.Int: "integer"}[typ.Kind()]
			if node["type"] != want {
				t.Fatalf("%s has schema type %v, want %s", typ, node["type"], want)
			}
		}
	}
	check(reflect.TypeFor[config.Integrations](), definitions["Overlay"].(map[string]any))
}
