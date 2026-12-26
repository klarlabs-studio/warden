package domain

import (
	"bytes"
	_ "embed" // the schema is the format's only definition
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"slices"
	"unicode/utf8"
)

//go:embed schema/provenance-v2.schema.json
var provenanceV2Schema []byte

// strictJSON decodes exactly one JSON value and refuses what readers treat
// differently: a key given twice, text that is not UTF-8, data after the value.
func strictJSON(data []byte) (any, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("not UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := strictValue(dec, 0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("data after the JSON value")
	}
	return v, nil
}

// MaxStatementDepth and MaxStatementSize bound what a reader takes: a note is
// read before its signature is known. The depth counts nested objects and
// lists, the outermost one included; the size is that of the whole note.
const (
	MaxStatementDepth = 64
	MaxStatementSize  = 1 << 20
)

func strictValue(dec *json.Decoder, depth int) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if _, nests := tok.(json.Delim); nests && depth >= MaxStatementDepth {
		return nil, fmt.Errorf("nested more than %d levels deep", MaxStatementDepth)
	}
	switch tok {
	case json.Delim('{'):
		out := map[string]any{}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return nil, err
			}
			name, ok := key.(string)
			if !ok {
				return nil, errors.New("an object key is not a string")
			}
			if _, twice := out[name]; twice {
				return nil, fmt.Errorf("key %q appears twice", name)
			}
			if out[name], err = strictValue(dec, depth+1); err != nil {
				return nil, err
			}
		}
		_, err = dec.Token()
		return out, err
	case json.Delim('['):
		out := []any{}
		for dec.More() {
			v, err := strictValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		_, err = dec.Token()
		return out, err
	}
	return tok, nil
}

// schemaKeywords are the JSON Schema keywords checkSchema applies, and those
// that only describe. A schema with any other is refused, never half applied.
var schemaKeywords = []string{
	"$schema", "$id", "$defs", "title", "description",
	"$ref", "type", "const", "enum", "pattern", "minLength", "minimum",
	"properties", "required", "additionalProperties", "items", "minItems", "maxItems",
	"allOf", "if", "then", "else",
}

// checkSchema reports why v does not match schema, or nil. root resolves $ref.
func checkSchema(root map[string]any, schema, v any, at string) error {
	if schema == false {
		return fmt.Errorf("%s is not allowed here", at)
	}
	s, ok := schema.(map[string]any)
	if !ok {
		return fmt.Errorf("schema of %s is not an object", at)
	}
	for k := range s {
		if !slices.Contains(schemaKeywords, k) {
			return fmt.Errorf("schema keyword %q is not supported", k)
		}
	}
	if ref, ok := s["$ref"].(string); ok {
		defs, _ := root["$defs"].(map[string]any)
		if err := checkSchema(root, defs[ref[len("#/$defs/"):]], v, at); err != nil {
			return err
		}
	}
	if want, ok := s["const"]; ok && !reflect.DeepEqual(want, v) {
		return fmt.Errorf("%s is not %v", at, want)
	}
	if enum, ok := s["enum"].([]any); ok && !slices.Contains(enum, v) {
		return fmt.Errorf("%s has an unknown value", at)
	}
	if want, ok := s["type"].(string); ok && !isJSONType(want, v) {
		return fmt.Errorf("%s is not of type %s", at, want)
	}
	if err := checkScalar(s, v, at); err != nil {
		return err
	}
	if err := checkMembers(root, s, v, at); err != nil {
		return err
	}
	all, _ := s["allOf"].([]any)
	for _, sub := range all {
		if err := checkSchema(root, sub, v, at); err != nil {
			return err
		}
	}
	if cond, ok := s["if"]; ok {
		branch := "then"
		if checkSchema(root, cond, v, at) != nil {
			branch = "else"
		}
		if sub, ok := s[branch]; ok {
			return checkSchema(root, sub, v, at)
		}
	}
	return nil
}

func isJSONType(want string, v any) bool {
	switch v := v.(type) {
	case map[string]any:
		return want == "object"
	case []any:
		return want == "array"
	case string:
		return want == "string"
	case bool:
		return want == "boolean"
	case json.Number:
		_, err := v.Int64()
		return want == "integer" && err == nil
	}
	return false
}

func checkScalar(s map[string]any, v any, at string) error {
	switch v := v.(type) {
	case string:
		if p, ok := s["pattern"].(string); ok && !regexp.MustCompile(p).MatchString(v) {
			return fmt.Errorf("%s does not have the required form", at)
		}
		if n, ok := s["minLength"].(json.Number); ok && n.String() == "1" && v == "" {
			return fmt.Errorf("%s is empty", at)
		}
	case json.Number:
		if n, ok := s["minimum"].(json.Number); ok {
			low, _ := n.Int64()
			if got, err := v.Int64(); err != nil || got < low {
				return fmt.Errorf("%s is below %d", at, low)
			}
		}
	}
	return nil
}

func checkMembers(root, s map[string]any, v any, at string) error {
	switch v := v.(type) {
	case map[string]any:
		props, _ := s["properties"].(map[string]any)
		for name, member := range v {
			sub, known := props[name]
			if !known {
				if s["additionalProperties"] == false {
					return fmt.Errorf("%s has the unknown field %q", at, name)
				}
				continue
			}
			if err := checkSchema(root, sub, member, at+"."+name); err != nil {
				return err
			}
		}
		required, _ := s["required"].([]any)
		for _, name := range required {
			if _, ok := v[name.(string)]; !ok {
				return fmt.Errorf("%s has no %s", at, name)
			}
		}
	case []any:
		if n, ok := s["minItems"].(json.Number); ok {
			if low, _ := n.Int64(); int64(len(v)) < low {
				return fmt.Errorf("%s has too few entries", at)
			}
		}
		if n, ok := s["maxItems"].(json.Number); ok {
			if high, _ := n.Int64(); int64(len(v)) > high {
				return fmt.Errorf("%s has too many entries", at)
			}
		}
		if sub, ok := s["items"]; ok {
			for i, item := range v {
				if err := checkSchema(root, sub, item, fmt.Sprintf("%s[%d]", at, i)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
