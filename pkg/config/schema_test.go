package config

import (
	"encoding/json"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type schemaNode struct {
	Ref                  string                `json:"$ref"`
	AllOf                []schemaNode          `json:"allOf"`
	Type                 string                `json:"type"`
	Pattern              string                `json:"pattern"`
	Properties           map[string]schemaNode `json:"properties"`
	Required             []string              `json:"required"`
	AdditionalProperties json.RawMessage       `json:"additionalProperties"`
	Items                *schemaNode           `json:"items"`
	Definitions          map[string]schemaNode `json:"definitions"`
}

// The published schema must have the same keys and types as Config.
func TestSchemaMatchesConfig(t *testing.T) {
	data, err := os.ReadFile("../../docs/assets/config.schema.json")
	require.NoError(t, err)
	var root schemaNode
	require.NoError(t, json.Unmarshal(data, &root))

	var check func(path string, typ reflect.Type, node schemaNode)
	check = func(path string, typ reflect.Type, node schemaNode) {
		if len(node.AllOf) == 1 {
			node = node.AllOf[0]
		}
		if node.Ref != "" {
			def, ok := root.Definitions[strings.TrimPrefix(node.Ref, "#/definitions/")]
			require.True(t, ok, "%s: unknown $ref %s", path, node.Ref)
			node = def
		}
		if typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		if typ == reflect.TypeFor[time.Duration]() {
			require.Equal(t, "string", node.Type, path)
			require.NotEmpty(t, node.Pattern, path)
			return
		}

		switch typ.Kind() {
		case reflect.Struct:
			require.Equal(t, "object", node.Type, path)
			require.Equal(t, "false", string(node.AdditionalProperties), "%s must reject unknown keys", path)
			var keys []string
			for field := range typ.Fields() {
				key, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
				keys = append(keys, key)
				if prop, ok := node.Properties[key]; ok {
					check(path+"."+key, field.Type, prop)
				}
			}
			require.ElementsMatch(t, keys, slices.Collect(maps.Keys(node.Properties)), "keys of %s", path)
		case reflect.Slice:
			require.Equal(t, "array", node.Type, path)
			require.NotNil(t, node.Items, path)
			check(path+"[]", typ.Elem(), *node.Items)
		case reflect.Map:
			require.Equal(t, "object", node.Type, path)
		case reflect.String:
			require.Equal(t, "string", node.Type, path)
		case reflect.Int:
			require.Equal(t, "integer", node.Type, path)
		case reflect.Bool:
			require.Equal(t, "boolean", node.Type, path)
		default:
			t.Fatalf("%s: no schema type known for %s", path, typ)
		}
	}
	check("config", reflect.TypeFor[Config](), root)
}

// A server group key is required in the schema exactly when Lokxy rejects a
// configuration without it.
func TestSchemaRequiredMatchesValidate(t *testing.T) {
	data, err := os.ReadFile("../../docs/assets/config.schema.json")
	require.NoError(t, err)
	var root schemaNode
	require.NoError(t, json.Unmarshal(data, &root))
	require.Equal(t, []string{"server_groups"}, root.Required)

	group := root.Definitions["server_group"]
	lines := map[string]string{"name": "name: a", "url": "url: http://a"}
	for key := range group.Properties {
		var fields []string
		for k, line := range lines {
			if k != key {
				fields = append(fields, line)
			}
		}
		_, err := loadString(t, "server_groups:\n  - {"+strings.Join(fields, ", ")+"}\n")
		require.Equal(t, err != nil, slices.Contains(group.Required, key), "server_groups[].%s: %v", key, err)
	}
}
