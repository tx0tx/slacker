package gen

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Schema is the subset of JSON Schema draft-07 the manifest schema uses.
type Schema struct {
	Ref                  string             `json:"$ref"`
	Type                 json.RawMessage    `json:"type"`
	Description          string             `json:"description"`
	Properties           map[string]*Schema `json:"properties"`
	Required             []string           `json:"required"`
	Items                *Schema            `json:"items"`
	AdditionalProperties json.RawMessage    `json:"additionalProperties"`
	PatternProperties    map[string]*Schema `json:"patternProperties"`
	Enum                 []json.RawMessage  `json:"enum"`
	MinLength            *int               `json:"minLength"`
	MaxLength            *int               `json:"maxLength"`
	MinItems             *int               `json:"minItems"`
	MaxItems             *int               `json:"maxItems"`
	MinProperties        *int               `json:"minProperties"`
	MaxProperties        *int               `json:"maxProperties"`
	Pattern              string             `json:"pattern"`
	// Regex is a non-standard keyword Slack uses where it means pattern.
	Regex       string             `json:"regex"`
	UniqueItems bool               `json:"uniqueItems"`
	OneOf       []*Schema          `json:"oneOf"`
	AnyOf       []*Schema          `json:"anyOf"`
	AllOf       []*Schema          `json:"allOf"`
	Definitions map[string]*Schema `json:"definitions"`
}

// LoadSchema reads a JSON Schema file.
func LoadSchema(path string) (*Schema, error) {
	var s Schema
	if err := readJSON(path, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

func (s *Schema) typ() string {
	var t string
	if json.Unmarshal(s.Type, &t) == nil {
		return t
	}
	if len(s.Properties) > 0 {
		return "object"
	}
	return ""
}

func (s *Schema) pattern() string {
	if s.Pattern != "" {
		return s.Pattern
	}
	return s.Regex
}

func (s *Schema) mapValue() *Schema {
	if len(s.PatternProperties) == 1 {
		for _, v := range s.PatternProperties {
			return v
		}
	}
	if len(s.AdditionalProperties) > 0 && s.AdditionalProperties[0] == '{' {
		var v Schema
		if json.Unmarshal(s.AdditionalProperties, &v) == nil {
			return &v
		}
	}
	return nil
}

func (s *Schema) mapKeyPattern() string {
	for k := range s.PatternProperties {
		return k
	}
	return ""
}

func (s *Schema) enumStrings() []string {
	var out []string
	for _, raw := range s.Enum {
		var v string
		if json.Unmarshal(raw, &v) != nil {
			return nil
		}
		out = append(out, v)
	}
	return out
}

type namedType struct {
	name   string
	schema *Schema
	def    string
}

type schemaGen struct {
	root     *Schema
	types    []*namedType
	byName   map[string]*namedType
	bySchema map[*Schema]string
	patterns []string
	skipped  []string
}

// ManifestTypes renders manifest/manifest_gen.go from the manifest JSON Schema.
func ManifestTypes(root *Schema) ([]byte, error) {
	g := &schemaGen{root: root, byName: map[string]*namedType{}, bySchema: map[*Schema]string{}}
	if _, err := g.name(root, "Manifest", "#"); err != nil {
		return nil, err
	}
	var b strings.Builder
	b.WriteString(header("api/manifest/manifest.schema.1.0.0.json"))
	b.WriteString("package manifest\n\nimport (\n\"encoding/json\"\n\"regexp\"\n)\n\n")
	b.WriteString("var _ = json.RawMessage(nil)\n\n")
	// g.types grows while rendering (inline objects are named on first use), so this is a queue.
	for done := 0; done < len(g.types); {
		t := g.types[done]
		done++
		if err := g.render(&b, t); err != nil {
			return nil, err
		}
	}
	b.WriteString("var (\n")
	for i, p := range g.patterns {
		fmt.Fprintf(&b, "pattern%d = regexp.MustCompile(%s)\n", i, strconv.Quote(p))
	}
	b.WriteString(")\n\n")
	b.WriteString("// SkippedPatterns lists schema patterns Go's regexp package cannot compile (RE2 has no\n// lookahead); values are not checked against them.\nvar SkippedPatterns = []string{\n")
	for _, p := range g.skipped {
		fmt.Fprintf(&b, "%s,\n", strconv.Quote(p))
	}
	b.WriteString("}\n")
	return formatGo("pkg/manifest/manifest_gen.go", b.String())
}

func (g *schemaGen) resolve(s *Schema) (*Schema, string, error) {
	if s.Ref == "" {
		return s, "", nil
	}
	def, ok := strings.CutPrefix(s.Ref, "#/definitions/")
	if !ok {
		return nil, "", fmt.Errorf("%w: unsupported $ref %q", errSpec, s.Ref)
	}
	d, ok := g.root.Definitions[def]
	if !ok {
		return nil, "", fmt.Errorf("%w: missing definition %q", errSpec, def)
	}
	return d, def, nil
}

// name registers s as a named Go type (struct or map) and returns the name.
func (g *schemaGen) name(s *Schema, name, def string) (string, error) {
	if n, ok := g.bySchema[s]; ok {
		return n, nil
	}
	if prev, ok := g.byName[name]; ok && prev.schema != s {
		return "", fmt.Errorf("%w: type name %s used by %s and %s", errSpec, name, prev.def, def)
	}
	if def == "" {
		def = "an inline schema"
	}
	t := &namedType{name: name, schema: s, def: def}
	g.byName[name] = t
	g.bySchema[s] = name
	g.types = append(g.types, t)
	return name, nil
}

var defPrefixes = []string{"app-manifests.v1.features.", "app-manifests.v1.settings.", "app-manifests.v1.", "app-manifests.", "slack-functions."}

func defTypeName(def string) string {
	trimmed := strings.TrimSuffix(def, ".schema")
	rest := trimmed
	for _, p := range defPrefixes {
		if r, ok := strings.CutPrefix(trimmed, p); ok {
			rest = r
			if p == "slack-functions." {
				rest = "function." + r
			}
			break
		}
	}
	switch rest {
	case "oauth_config":
		return "OAuthConfig"
	case "scopes":
		return "OAuthScopes"
	}
	return camel(rest)
}

func singular(name string) string {
	if s, ok := strings.CutSuffix(name, "s"); ok && !strings.HasSuffix(name, "ss") {
		return s
	}
	return name + "Item"
}

// goType returns the Go type for s; ctx names an inline object if one is needed.
func (g *schemaGen) goType(s *Schema, ctx string) (string, error) {
	r, def, err := g.resolve(s)
	if err != nil {
		return "", err
	}
	if def != "" {
		ctx = defTypeName(def)
	}
	if len(r.OneOf) > 0 || len(r.AnyOf) > 0 || len(r.AllOf) > 0 {
		return goRaw, nil
	}
	if p, ok := primitives[r.typ()]; ok {
		return p, nil
	}
	switch r.typ() {
	case "array":
		if r.Items == nil {
			return "[]" + goRaw, nil
		}
		it, gerr := g.goType(r.Items, singular(ctx))
		if gerr != nil {
			return "", gerr
		}
		return "[]" + it, nil
	case "object":
		if len(r.Properties) > 0 || len(r.Required) > 0 || r.mapValue() != nil {
			return g.name(r, ctx, def)
		}
	}
	return goRaw, nil
}

const (
	goRaw    = "json.RawMessage"
	goString = "string"
	goNil    = "nil"
)

var primitives = map[string]string{"string": goString, "integer": "int", "number": "float64", "boolean": "bool"}

func (g *schemaGen) isStruct(t string) bool {
	n, ok := g.byName[t]
	return ok && len(n.schema.Properties)+len(n.schema.Required) > 0
}

func (g *schemaGen) render(b *strings.Builder, t *namedType) error {
	s := t.schema
	src := t.def
	if src == "" {
		src = "the schema root"
	}
	fmt.Fprintf(b, "// %s is generated from %s.\n", t.name, src)
	if d := firstLine(s.Description); d != "" {
		fmt.Fprintf(b, "//\n// %s\n", d)
	}
	if len(s.Properties)+len(s.Required) == 0 {
		vt, err := g.goType(s.mapValue(), t.name+"Value")
		if err != nil {
			return err
		}
		fmt.Fprintf(b, "type %s map[string]%s\n\n", t.name, fieldType(g, vt, true))
		return g.renderMapValidate(b, t, vt)
	}
	fields, err := g.fields(t)
	if err != nil {
		return err
	}
	fmt.Fprintf(b, "type %s struct {\n", t.name)
	for _, f := range fields {
		if d := firstLine(f.schema.Description); d != "" {
			fmt.Fprintf(b, "// %s %s\n", f.goName, d)
		}
		omit := ",omitempty"
		if f.required {
			omit = ""
		}
		fmt.Fprintf(b, "%s %s `json:\"%s%s\"`\n", f.goName, f.goType, f.jsonName, omit)
	}
	b.WriteString("}\n\n")
	return g.renderStructValidate(b, t, fields)
}

type field struct {
	goName, jsonName, goType, elem string
	required                       bool
	schema                         *Schema
}

func (g *schemaGen) fields(t *namedType) ([]field, error) {
	s := t.schema
	names := sortedKeys(s.Properties)
	for _, r := range s.Required {
		if _, ok := s.Properties[r]; !ok {
			names = append(names, r) // required by the schema but not described: a string
		}
	}
	slices.Sort(names)
	out := make([]field, 0, len(names))
	for _, n := range names {
		ps, ok := s.Properties[n]
		if !ok {
			ps = &Schema{Type: json.RawMessage(`"string"`)}
		}
		gt, err := g.goType(ps, t.name+camel(n))
		if err != nil {
			return nil, err
		}
		resolved, _, err := g.resolve(ps)
		if err != nil {
			return nil, err
		}
		out = append(out, field{
			goName: camel(n), jsonName: n, elem: gt,
			goType: fieldType(g, gt, false), required: slices.Contains(s.Required, n), schema: resolved,
		})
	}
	return out, nil
}

// fieldType makes booleans and structs pointers so an explicit false or an empty object
// survives omitempty.
func fieldType(g *schemaGen, gt string, inMap bool) string {
	switch {
	case gt == "bool" && !inMap:
		return "*bool"
	case g.isStruct(gt):
		return "*" + gt
	}
	return gt
}

func (g *schemaGen) patternVar(p string) string {
	if _, err := regexp.Compile(p); err != nil {
		if !slices.Contains(g.skipped, p) {
			g.skipped = append(g.skipped, p)
		}
		return goNil
	}
	i := slices.Index(g.patterns, p)
	if i < 0 {
		g.patterns = append(g.patterns, p)
		i = len(g.patterns) - 1
	}
	return "pattern" + strconv.Itoa(i)
}

func intOr(p *int) int {
	if p == nil {
		return -1
	}
	return *p
}

func (g *schemaGen) stringCheck(s *Schema, path, val string) string {
	enum := goNil
	if e := s.enumStrings(); len(e) > 0 {
		enum = stringSlice(e)
	}
	pat := goNil
	if p := s.pattern(); p != "" {
		pat = g.patternVar(p)
	}
	return fmt.Sprintf("checkString(e, %s, %s, %d, %d, %s, %s)\n", path, val, intOr(s.MinLength), intOr(s.MaxLength), pat, enum)
}

func (g *schemaGen) renderStructValidate(b *strings.Builder, t *namedType, fields []field) error {
	fmt.Fprintf(b, "func (v *%s) validate(p string, e *errs) {\n", t.name)
	for _, f := range fields {
		path := fmt.Sprintf("join(p, %q)", f.jsonName)
		acc := "v." + f.goName
		switch {
		case f.goType == goString:
			if f.required {
				fmt.Fprintf(b, "if %s == \"\" { e.add(%s, \"is required\") } else {\n", acc, path)
			} else {
				fmt.Fprintf(b, "if %s != \"\" {\n", acc)
			}
			b.WriteString(g.stringCheck(f.schema, path, acc))
			b.WriteString("}\n")
		case strings.HasPrefix(f.goType, "*"):
			if f.required {
				fmt.Fprintf(b, "if %s == nil { e.add(%s, \"is required\") }\n", acc, path)
			}
			if g.isStruct(f.elem) {
				fmt.Fprintf(b, "if %s != nil { %s.validate(%s, e) }\n", acc, acc, path)
			}
		case strings.HasPrefix(f.goType, "[]"):
			g.renderSliceCheck(b, &f, acc, path)
		case g.byName[f.goType] != nil:
			if f.required {
				fmt.Fprintf(b, "if %s == nil { e.add(%s, \"is required\") }\n", acc, path)
			}
			fmt.Fprintf(b, "%s.validate(%s, e)\n", acc, path)
		case f.required && f.goType == goRaw:
			fmt.Fprintf(b, "if len(%s) == 0 { e.add(%s, \"is required\") }\n", acc, path)
		}
	}
	b.WriteString("}\n\n")
	return nil
}

func (g *schemaGen) renderSliceCheck(b *strings.Builder, f *field, acc, path string) {
	s := f.schema
	if f.required {
		fmt.Fprintf(b, "if len(%s) == 0 { e.add(%s, \"is required\") }\n", acc, path)
	}
	fmt.Fprintf(b, "if len(%s) > 0 { checkCount(e, %s, \"items\", len(%s), %d, %d) }\n", acc, path, acc, intOr(s.MinItems), intOr(s.MaxItems))
	elem := strings.TrimPrefix(f.elem, "[]")
	if s.UniqueItems && elem == goString {
		fmt.Fprintf(b, "checkUnique(e, %s, %s)\n", path, acc)
	}
	switch {
	case elem == goString && s.Items != nil:
		item, _, err := g.resolve(s.Items)
		if err == nil {
			fmt.Fprintf(b, "for i, it := range %s {\n%s}\n", acc, g.stringCheck(item, "index("+path+", i)", "it"))
		}
	case g.isStruct(elem):
		fmt.Fprintf(b, "for i := range %s {\n%s[i].validate(index(%s, i), e)\n}\n", acc, acc, path)
	}
}

func (g *schemaGen) renderMapValidate(b *strings.Builder, t *namedType, vt string) error {
	s := t.schema
	fmt.Fprintf(b, "func (v %s) validate(p string, e *errs) {\n", t.name)
	fmt.Fprintf(b, "if len(v) > 0 { checkCount(e, p, \"properties\", len(v), %d, %d) }\n", intOr(s.MinProperties), intOr(s.MaxProperties))
	if kp := s.mapKeyPattern(); kp != "" {
		if pv := g.patternVar(kp); pv != goNil {
			fmt.Fprintf(b, "for k := range v { checkString(e, join(p, k), k, -1, -1, %s, nil) }\n", pv)
		}
	}
	if g.isStruct(vt) {
		b.WriteString("for _, k := range sortedKeys(v) {\nif it := v[k]; it != nil { it.validate(join(p, k), e) }\n}\n")
	}
	b.WriteString("}\n\n")
	return nil
}

var initialisms = map[string]string{
	"id": "ID", "url": "URL", "urls": "URLs", "uri": "URI", "ip": "IP", "mcp": "MCP", "api": "API",
	"oauth": "OAuth", "oauth2": "OAuth2", "siws": "SIWS", "pkce": "PKCE", "ts": "TS",
}

func camel(s string) string {
	parts := strings.FieldsFunc(s, func(r rune) bool { return r == '_' || r == '.' || r == '-' || r == '$' })
	var b strings.Builder
	for _, p := range parts {
		if v, ok := initialisms[strings.ToLower(p)]; ok {
			b.WriteString(v)
			continue
		}
		b.WriteString(strings.ToUpper(p[:1]) + p[1:])
	}
	return b.String()
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	if len(s) > 160 {
		s = s[:157] + "..."
	}
	return strings.ReplaceAll(s, "*/", "* /")
}
