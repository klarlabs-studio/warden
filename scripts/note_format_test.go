package scripts_test

import (
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// noteFieldRow is a field's row in docs/note-format.md: its path comes first.
var noteFieldRow = regexp.MustCompile("(?m)^\\| `([a-z0-9_.\\[\\]<>]+)` \\|")

// #560: docs/note-format.md names every field a note can carry, and none it
// cannot. A field added to the record without its row fails here.
func TestNoteFormatNamesEveryField(t *testing.T) {
	doc, err := os.ReadFile("../docs/note-format.md")
	if err != nil {
		t.Fatal(err)
	}
	var documented []string
	for _, m := range noteFieldRow.FindAllStringSubmatch(string(doc), -1) {
		if slices.Contains(documented, m[1]) {
			t.Errorf("%s has two rows", m[1])
		}
		documented = append(documented, m[1])
	}
	fields := noteFields(reflect.TypeFor[domain.RunRecord](), "")
	for _, f := range fields {
		if !slices.Contains(documented, f) {
			t.Errorf("%s is in the note and not in docs/note-format.md", f)
		}
	}
	for _, f := range documented {
		if !slices.Contains(fields, f) {
			t.Errorf("%s is in docs/note-format.md and not in the note", f)
		}
	}
}

// noteFields lists the JSON path of every field of t: a list element is [],
// a map entry .<key>. The carried original is itself a record, so it is named
// and not entered.
func noteFields(t reflect.Type, prefix string) []string {
	switch t.Kind() {
	case reflect.Pointer:
		return noteFields(t.Elem(), prefix)
	case reflect.Slice:
		return noteFields(t.Elem(), prefix+"[]")
	case reflect.Map:
		return noteFields(t.Elem(), prefix+".<key>")
	case reflect.Struct:
	default:
		return nil
	}
	var out []string
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if !f.IsExported() || name == "-" {
			continue
		}
		if name == "" {
			name = f.Name
		}
		path := strings.TrimPrefix(prefix+"."+name, ".")
		out = append(out, path)
		if name != "carried_original" {
			out = append(out, noteFields(f.Type, path)...)
		}
	}
	return out
}
