package configref

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/cnf/arbiter/internal/config"
)

// Build generates the reference from the config package: reflection on
// config.Config for the keys and types, and the Go source in configDir for
// the comments.
func Build(configDir string) (*Reference, error) {
	docs, err := readDocs(configDir)
	if err != nil {
		return nil, err
	}
	b := &builder{docs: docs, ref: &Reference{Types: map[string]*Type{}}}
	b.ref.Root = b.object(reflect.TypeOf(config.Config{}))

	// The `config:` block of each component kind is a different object per
	// `type:` value.
	variants := map[string]*Variants{}
	for kind, types := range config.ComponentOptions() {
		v := &Variants{Discriminator: "type", Options: map[string]string{}}
		for name, rt := range types {
			v.Options[name] = b.object(rt)
		}
		variants[kind] = v
	}
	for typeName, kind := range map[string]string{
		"ClassifierConfig": "classifier",
		"RouterConfig":     "router",
		"GuardrailConfig":  "guardrail",
	} {
		t, ok := b.ref.Types[typeName]
		if !ok {
			return nil, fmt.Errorf("configref: %s not reached from config.Config", typeName)
		}
		f := t.Field("config")
		if f == nil {
			return nil, fmt.Errorf("configref: %s has no config key", typeName)
		}
		f.Variants = variants[kind]
	}
	return b.ref, nil
}

// Field returns the field with the given YAML key, or nil.
func (t *Type) Field(key string) *Field {
	for _, f := range t.Fields {
		if f.Key == key {
			return f
		}
	}
	return nil
}

type builder struct {
	docs typeDocs
	ref  *Reference
}

// object adds struct rt (and everything it reaches) and returns its name.
func (b *builder) object(rt reflect.Type) string {
	name := rt.Name()
	if _, done := b.ref.Types[name]; done {
		return name
	}
	t := &Type{Name: name, Doc: b.docs.types[name]}
	b.ref.Types[name] = t
	for i := 0; i < rt.NumField(); i++ {
		sf := rt.Field(i)
		key := strings.Split(sf.Tag.Get("yaml"), ",")[0]
		if key == "" || key == "-" || !sf.IsExported() {
			continue
		}
		t.Fields = append(t.Fields, &Field{
			Key:   key,
			Doc:   b.docs.fields[name+"."+sf.Name],
			Value: b.value(sf.Type),
		})
	}
	return name
}

func (b *builder) value(rt reflect.Type) *Value {
	switch rt.Kind() {
	case reflect.Pointer:
		return b.value(rt.Elem())
	case reflect.String:
		return &Value{Kind: "string"}
	case reflect.Bool:
		return &Value{Kind: "bool"}
	case reflect.Int, reflect.Int64, reflect.Int32:
		return &Value{Kind: "int"}
	case reflect.Float64, reflect.Float32:
		return &Value{Kind: "float"}
	case reflect.Slice:
		return &Value{Kind: "list", Elem: b.value(rt.Elem())}
	case reflect.Map:
		return &Value{Kind: "map", Elem: b.value(rt.Elem())}
	case reflect.Struct:
		return &Value{Kind: "object", Ref: b.object(rt)}
	default:
		return &Value{Kind: "any"}
	}
}

// typeDocs holds the first doc paragraph of every struct type and field in
// a package, keyed "Type" and "Type.Field".
type typeDocs struct {
	types  map[string]string
	fields map[string]string
}

func readDocs(dir string) (typeDocs, error) {
	d := typeDocs{types: map[string]string{}, fields: map[string]string{}}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return d, err
	}
	fset := token.NewFileSet()
	var names []string
	for _, e := range entries {
		n := e.Name()
		if strings.HasSuffix(n, ".go") && !strings.HasSuffix(n, "_test.go") {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	for _, n := range names {
		file, err := parser.ParseFile(fset, filepath.Join(dir, n), nil, parser.ParseComments)
		if err != nil {
			return d, err
		}
		for _, decl := range file.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts := spec.(*ast.TypeSpec)
				st, ok := ts.Type.(*ast.StructType)
				if !ok {
					continue
				}
				doc := ts.Doc
				if doc == nil && len(gd.Specs) == 1 {
					doc = gd.Doc
				}
				d.types[ts.Name.Name] = stripSubject(firstParagraph(doc), ts.Name.Name)
				for _, f := range st.Fields.List {
					text := firstParagraph(f.Doc)
					if text == "" {
						text = firstParagraph(f.Comment)
					}
					for _, id := range f.Names {
						d.fields[ts.Name.Name+"."+id.Name] = stripSubject(text, id.Name)
					}
				}
			}
		}
	}
	return d, nil
}

// stripSubject turns Go doc style ("ProviderConfig defines an upstream
// provider.") into reference style ("Defines an upstream provider."): the
// reader sees the key, not the Go identifier. A bare "is" goes too ("X is
// one rule" -> "One rule").
func stripSubject(text, ident string) string {
	rest, ok := strings.CutPrefix(text, ident+" ")
	if !ok || rest == "" {
		return text
	}
	if r, ok := strings.CutPrefix(rest, "is "); ok && r != "" {
		rest = r
	}
	return strings.ToUpper(rest[:1]) + rest[1:]
}

// firstParagraph returns a comment's text up to its first blank line, with
// line breaks joined into one line.
func firstParagraph(cg *ast.CommentGroup) string {
	if cg == nil {
		return ""
	}
	text := cg.Text()
	if i := strings.Index(text, "\n\n"); i >= 0 {
		text = text[:i]
	}
	return strings.Join(strings.Fields(text), " ")
}
