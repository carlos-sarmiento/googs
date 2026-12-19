package registry

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"sync"

	validator "github.com/google/jsonschema-go/jsonschema"
	"github.com/invopop/jsonschema"
)

var errInferSchema = errors.New("infer JSON schema")

var schemaNameCharacters = regexp.MustCompile(`[^A-Za-z0-9_]`)

// Cached contracts remain private and immutable after resolution. Descriptors get
// their own schema bytes so discovery decorators cannot poison other registries.
var schemaContracts sync.Map // reflect.Type -> *schemaContract

type schemaContract struct {
	once        sync.Once
	raw         json.RawMessage
	schema      *validator.Schema
	err         error
	resolveOnce sync.Once
	resolved    *validator.Resolved
	resolveErr  error
}

func contractFor[T any]() (*schemaContract, error) {
	value, _ := schemaContracts.LoadOrStore(reflect.TypeFor[T](), &schemaContract{})
	c := value.(*schemaContract)
	c.once.Do(func() {
		c.schema, c.err = inferSchema[T]()
		if c.err == nil {
			c.raw, c.err = json.Marshal(c.schema)
		}
	})

	return c, c.err
}

func (c *schemaContract) validator() (*validator.Resolved, error) {
	c.resolveOnce.Do(func() { c.resolved, c.resolveErr = c.schema.Resolve(nil) })
	return c.resolved, c.resolveErr
}

// inferSchema preserves recursive SDK models and json:"-" embedded transport
// fields. Keep the root definition even when expanding it for MCP discovery:
// nested recursive references may still point back to that definition.
func inferSchema[T any]() (schema *validator.Schema, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			schema = nil
			err = fmt.Errorf("%w: %v", errInferSchema, recovered)
		}
	}()
	r := jsonschema.Reflector{Anonymous: true, Namer: func(t reflect.Type) string {
		sum := sha256.Sum256([]byte(t.PkgPath() + "." + t.String()))
		return schemaNameCharacters.ReplaceAllString(t.Name(), "_") + fmt.Sprintf("_%x", sum[:4])
	}, LookupComment: func(t reflect.Type, field string) string {
		if t.Kind() == reflect.Struct && field != "" {
			if f, ok := t.FieldByName(field); ok {
				return f.Tag.Get("jsonschema")
			}
		}

		return ""
	}}
	s := r.ReflectFromType(reflect.TypeFor[T]())
	applyQuotedFields(reflect.TypeFor[T](), s, &r, map[reflect.Type]bool{})
	applySDKNullability(reflect.TypeFor[T](), s, &r, map[reflect.Type]bool{})

	if strings.HasPrefix(s.Ref, "#/$defs/") {
		key := strings.TrimPrefix(s.Ref, "#/$defs/")
		if root := s.Definitions[key]; root != nil {
			expanded := *root
			expanded.Definitions = s.Definitions
			expanded.Version = s.Version
			s = &expanded
		}
	}

	b, err := json.Marshal(s)
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}

	var out validator.Schema
	if err = json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("%w", err)
	}

	return &out, nil
}

// Google SDKs serialize many int64 fields using json:",string". Reflectors
// otherwise advertise JSON numbers even though the SDK requires strings.
func applyQuotedFields(t reflect.Type, schema *jsonschema.Schema, r *jsonschema.Reflector, seen map[reflect.Type]bool) {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
		t = t.Elem()
	}

	if t.Kind() != reflect.Struct || seen[t] {
		return
	}
	seen[t] = true

	def := schema.Definitions[r.Namer(t)]
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)

		tags := strings.Split(f.Tag.Get("json"), ",")
		if tags[0] == "-" {
			continue
		}

		applyQuotedFields(f.Type, schema, r, seen)

		if def == nil || def.Properties == nil {
			continue
		}

		if f.Anonymous && tags[0] == "" {
			copyQuotedEmbedded(f.Type, def, schema, r)
			continue
		}

		name := tags[0]
		if name == "" {
			name = f.Name
		}

		for _, tag := range tags[1:] {
			if tag == "string" {
				if p, ok := def.Properties.Get(name); ok {
					p.Type = "string"
					p.Ref = ""
				}
			}
		}
	}
}

func copyQuotedEmbedded(t reflect.Type, parent, schema *jsonschema.Schema, r *jsonschema.Reflector) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	child := schema.Definitions[r.Namer(t)]
	if child == nil || child.Properties == nil {
		return
	}

	for pair := child.Properties.Oldest(); pair != nil; pair = pair.Next() {
		if p, ok := parent.Properties.Get(pair.Key); ok && pair.Value.Type == "string" {
			p.Type = "string"
			p.Ref = pair.Value.Ref
		}
	}
}

// The SDK supports explicit field deletion through NullFields. Admit null only
// for its provider-model fields, not for required application control fields.
func applySDKNullability(t reflect.Type, schema *jsonschema.Schema, r *jsonschema.Reflector, seen map[reflect.Type]bool) {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
		t = t.Elem()
	}

	if t.Kind() != reflect.Struct || seen[t] {
		return
	}
	seen[t] = true
	def := schema.Definitions[r.Namer(t)]
	_, hasNull := t.FieldByName("NullFields")

	sdk := hasNull && strings.HasPrefix(t.PkgPath(), "google.golang.org/api/")
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)

		name := strings.Split(f.Tag.Get("json"), ",")[0]
		if name == "-" || f.PkgPath != "" {
			continue
		}

		applySDKNullability(f.Type, schema, r, seen)

		if !sdk || name == "" || def == nil || def.Properties == nil {
			continue
		}

		if p, ok := def.Properties.Get(name); ok {
			def.Properties.Set(name, &jsonschema.Schema{AnyOf: []*jsonschema.Schema{p, {Type: "null"}}})
		}
	}
}
