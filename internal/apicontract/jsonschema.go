package apicontract

// A JSON Schema validator, written against this package's own Document because the project
// forbids a new dependency for the running service (FR-009) and the contract tooling must not
// smuggle one in either.
//
// WHY it exists: routes.go proves the contract describes every route, which still says nothing
// about whether a response body has the shape the contract promises. Without that second check
// the contract can be authoritative and wrong at the same time — a renamed field or a missing
// member compiles, passes every other test, and breaks clients silently.
//
// The design rule is fail-closed. A schema keyword this validator does not implement is an
// *error*, never a silent pass: a validator that ignored `oneOf` would report "valid" for a
// body that violates it, which is worse than not checking at all. The same rule applies to
// `$ref` chains that do not resolve and to schemas that are missing entirely.
//
// Deliberately implemented (the set api/openapi.yaml needs, plus what was cheap to do
// correctly): type (including the 3.1 type-union spelling `[array, "null"]`), required,
// properties, additionalProperties (false or a schema), items, enum, const, anyOf, allOf,
// minLength, maxLength, minimum, maximum, minItems, maxItems and $ref.
//
// Deliberately treated as annotations, not assertions: description, title, default, format,
// example, examples, deprecated, readOnly, writeOnly. `format` is an annotation here on
// purpose — asserting `format: int64` or `date-time` would add failure modes the service does
// not control (a stored timestamp string) without increasing confidence that a client can
// parse the body.

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
)

// Violation is one place where an instance does not satisfy a schema.
//
// Every field exists so that a failure names the field: a check that reported only "the body
// does not match" would send its reader to the whole document instead of to one property.
type Violation struct {
	// InstancePath is where in the instance the mismatch is: "" for the root, otherwise a
	// dotted path such as "movies[0].count".
	InstancePath string
	// Keyword is the JSON Schema keyword that was violated, e.g. "required" or "type".
	Keyword string
	// Message explains the mismatch in one sentence.
	Message string
}

// String renders the violation the way a failing check should read.
func (v Violation) String() string {
	where := v.InstancePath
	if where == "" {
		where = "(root)"
	}
	return fmt.Sprintf("%s: %s: %s", where, v.Keyword, v.Message)
}

// SchemaValidator validates decoded JSON against schemas declared in a contract document.
//
// It is not safe for concurrent use only because it carries no state at all beyond the
// document; keeping the document in the receiver is what lets `$ref` resolve.
type SchemaValidator struct {
	document *Document
}

// NewSchemaValidator returns a validator that resolves $ref against document.
func NewSchemaValidator(document *Document) *SchemaValidator {
	return &SchemaValidator{document: document}
}

// Validate reports every way instance fails schema.
//
// An error means the *schema* cannot be checked (an unsupported keyword, a $ref that does not
// resolve, a missing schema). That is not the same as a violation, and callers must treat it
// as a failure of the check: reporting "no violations" for a schema that was never understood
// is the silent pass this package exists to prevent.
func (v *SchemaValidator) Validate(instance any, schema map[string]any) ([]Violation, error) {
	var violations []Violation
	if err := v.validate(instance, schema, "", &violations); err != nil {
		return nil, err
	}
	return violations, nil
}

// supportedKeywords are the assertion keywords this validator implements.
var supportedKeywords = map[string]bool{
	"$ref": true, "type": true, "enum": true, "const": true,
	"required": true, "properties": true, "additionalProperties": true,
	"items": true, "anyOf": true, "allOf": true,
	"minLength": true, "maxLength": true, "minimum": true, "maximum": true,
	"minItems": true, "maxItems": true,
}

// annotationKeywords carry no assertion and are ignored on purpose. Each is listed so that
// "ignored" is a decision recorded here rather than a keyword nobody noticed.
var annotationKeywords = map[string]bool{
	"description": true, "title": true, "summary": true, "default": true, "format": true,
	"example": true, "examples": true, "deprecated": true, "readOnly": true, "writeOnly": true,
	"$comment": true, "$id": true, "$schema": true, "$defs": true, "externalDocs": true,
}

// unsupportedKeywords are keywords that do assert something and are not implemented. Meeting
// one is an error, with the reason spelled out, because ignoring it would report a body as
// valid on the strength of a rule that was never applied.
var unsupportedKeywords = map[string]string{
	"oneOf":                 "exactly-one-branch semantics are not implemented",
	"not":                   "negation is not implemented",
	"pattern":               "regular-expression matching is not implemented",
	"patternProperties":     "regular-expression property matching is not implemented",
	"if":                    "conditional schemas (if/then/else) are not implemented",
	"then":                  "conditional schemas (if/then/else) are not implemented",
	"else":                  "conditional schemas (if/then/else) are not implemented",
	"multipleOf":            "numeric divisibility is not implemented",
	"minProperties":         "property-count bounds are not implemented",
	"maxProperties":         "property-count bounds are not implemented",
	"propertyNames":         "property-name schemas are not implemented",
	"dependentRequired":     "dependent requirements are not implemented",
	"dependentSchemas":      "dependent schemas are not implemented",
	"unevaluatedProperties": "unevaluated-property accounting is not implemented",
	"unevaluatedItems":      "unevaluated-item accounting is not implemented",
	"contains":              "array-contains semantics are not implemented",
	"minContains":           "array-contains semantics are not implemented",
	"maxContains":           "array-contains semantics are not implemented",
	"prefixItems":           "positional tuples are not implemented",
	"contentEncoding":       "content encodings are not implemented",
	"contentMediaType":      "content media types are not implemented",
	"nullable":              "`nullable` is the OpenAPI 3.0 spelling of a null union; this document is 3.1 and must spell it as a type union",
	"discriminator":         "polymorphic dispatch is not implemented",
	"xml":                   "XML serialisation hints are irrelevant to a JSON contract and are not implemented",
}

// validate is the recursive walk. It returns an error only for a schema it cannot check.
func (v *SchemaValidator) validate(instance any, schema map[string]any, path string, out *[]Violation) error {
	if schema == nil {
		return fmt.Errorf("%s: the contract declares no schema for this value, so nothing can "+
			"be validated", pathLabel(path))
	}
	resolved, err := v.followRef(schema, path)
	if err != nil {
		return err
	}
	schema = resolved
	if err := v.rejectUnsupported(schema, path); err != nil {
		return err
	}

	ok, err := checkType(instance, schema, path, out)
	if err != nil {
		return err
	}
	if !ok {
		// The instance is the wrong kind of value. Checking properties or items now would
		// bury the real finding under noise, so this node is reported once and left alone.
		return nil
	}

	if err := checkConst(instance, schema, path, out); err != nil {
		return err
	}

	if err := checkEnum(instance, schema, path, out); err != nil {
		return err
	}

	switch typed := instance.(type) {
	case map[string]any:
		if err := v.validateObject(typed, schema, path, out); err != nil {
			return err
		}
	case []any:
		if err := v.validateArray(typed, schema, path, out); err != nil {
			return err
		}
	case string:
		if err := checkString(typed, schema, path, out); err != nil {
			return err
		}
	case json.Number:
		if err := checkNumber(typed, schema, path, out); err != nil {
			return err
		}
	}

	if err := v.validateCombinators(instance, schema, path, out); err != nil {
		return err
	}
	return nil
}

// followRef resolves a `$ref` at this node, and refuses sibling keywords.
//
// Sibling keywords beside `$ref` mean different things in OpenAPI 3.0 (ignore them) and in
// JSON Schema 2020-12 (apply them). Guessing would silently drop a constraint, so meeting one
// is an error that names the ambiguity instead.
func (v *SchemaValidator) followRef(schema map[string]any, path string) (map[string]any, error) {
	const maxHops = 32
	current := schema
	for hop := 0; ; hop++ {
		raw, has := current["$ref"]
		if !has {
			return current, nil
		}
		if hop >= maxHops {
			return nil, fmt.Errorf("%s: $ref chain does not terminate after %d hops", pathLabel(path), maxHops)
		}
		ref, ok := raw.(string)
		if !ok {
			return nil, fmt.Errorf("%s: $ref is a %T, expected a string", pathLabel(path), raw)
		}
		for key := range current {
			if key == "$ref" || annotationKeywords[key] {
				continue
			}
			return nil, fmt.Errorf("%s: the schema puts %q beside $ref, which means \"ignore it\" "+
				"in OpenAPI 3.0 and \"apply it\" in 2020-12; this validator refuses to guess",
				pathLabel(path), key)
		}
		resolved, err := v.document.ResolveObject(ref)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", pathLabel(path), err)
		}
		current = resolved
	}
}

// rejectUnsupported fails on any keyword whose semantics this validator would otherwise drop.
func (v *SchemaValidator) rejectUnsupported(schema map[string]any, path string) error {
	for _, key := range sortedKeys(schema) {
		if supportedKeywords[key] || annotationKeywords[key] {
			continue
		}
		if reason, known := unsupportedKeywords[key]; known {
			return fmt.Errorf("%s: the contract uses %q, which this validator does not "+
				"implement (%s); the value cannot be reported as valid", pathLabel(path), key, reason)
		}
		return fmt.Errorf("%s: the contract uses the unrecognised schema keyword %q; this "+
			"validator does not know what it asserts, so it cannot report the value as valid",
			pathLabel(path), key)
	}
	return nil
}

// checkType applies `type`, including the 3.1 union spelling. ok reports whether the instance
// matched, so the caller can stop before asserting member-level rules on a value of the wrong
// kind.
func checkType(instance any, schema map[string]any, path string, out *[]Violation) (bool, error) {
	raw, has := schema["type"]
	if !has {
		// No `type` means no constraint on the kind of value: enum/const/anyOf still apply.
		return true, nil
	}
	types, err := typeNames(raw, path)
	if err != nil {
		return false, err
	}
	for _, name := range types {
		if typeMatches(name, instance) {
			return true, nil
		}
	}
	*out = append(*out, Violation{
		InstancePath: path,
		Keyword:      "type",
		Message:      fmt.Sprintf("the contract declares %s, the service sent %s", strings.Join(types, " or "), describeValue(instance)),
	})
	return false, nil
}

// typeNames reads `type` as written: a single name, or a list of them (3.1 unions).
func typeNames(raw any, path string) ([]string, error) {
	switch value := raw.(type) {
	case string:
		return []string{value}, nil
	case []any:
		names := make([]string, 0, len(value))
		for _, entry := range value {
			name, ok := entry.(string)
			if !ok {
				return nil, fmt.Errorf("%s: type list contains a %T, expected strings", pathLabel(path), entry)
			}
			names = append(names, name)
		}
		if len(names) == 0 {
			return nil, fmt.Errorf("%s: type list is empty", pathLabel(path))
		}
		return names, nil
	}
	return nil, fmt.Errorf("%s: type is a %T, expected a string or a list of strings", pathLabel(path), raw)
}

// typeMatches reports whether instance is a value of the named JSON type.
func typeMatches(name string, instance any) bool {
	switch name {
	case "null":
		return instance == nil
	case "boolean":
		_, ok := instance.(bool)
		return ok
	case "string":
		_, ok := instance.(string)
		return ok
	case "object":
		_, ok := instance.(map[string]any)
		return ok
	case "array":
		_, ok := instance.([]any)
		return ok
	case "number":
		_, ok := asFloat(instance)
		return ok
	case "integer":
		return isIntegral(instance)
	}
	return false
}

// checkConst applies `const`. It cannot fail: a const of any type is comparable with jsonEqual.
func checkConst(instance any, schema map[string]any, path string, out *[]Violation) error {
	declared, has := schema["const"]
	if !has || jsonEqual(declared, instance) {
		return nil
	}
	*out = append(*out, Violation{
		InstancePath: path,
		Keyword:      "const",
		Message:      fmt.Sprintf("the contract declares the constant %s, the service sent %s", describeValue(declared), describeValue(instance)),
	})
	return nil
}

func checkEnum(instance any, schema map[string]any, path string, out *[]Violation) error {
	raw, has := schema["enum"]
	if !has {
		return nil
	}
	values, ok := raw.([]any)
	if !ok {
		return fmt.Errorf("%s: enum is a %T, expected a list", pathLabel(path), raw)
	}
	for _, allowed := range values {
		if jsonEqual(allowed, instance) {
			return nil
		}
	}
	allowed := make([]string, 0, len(values))
	for _, value := range values {
		allowed = append(allowed, describeValue(value))
	}
	*out = append(*out, Violation{
		InstancePath: path,
		Keyword:      "enum",
		Message:      fmt.Sprintf("the contract allows only [%s], the service sent %s", strings.Join(allowed, ", "), describeValue(instance)),
	})
	return nil
}

func (v *SchemaValidator) validateObject(instance map[string]any, schema map[string]any, path string, out *[]Violation) error {
	if raw, has := schema["required"]; has {
		names, ok := raw.([]any)
		if !ok {
			return fmt.Errorf("%s: required is a %T, expected a list", pathLabel(path), raw)
		}
		for _, entry := range names {
			name, ok := entry.(string)
			if !ok {
				return fmt.Errorf("%s: required contains a %T, expected strings", pathLabel(path), entry)
			}
			if _, present := instance[name]; !present {
				*out = append(*out, Violation{
					InstancePath: path,
					Keyword:      "required",
					Message:      fmt.Sprintf("%q is required by the contract but the service did not send it", name),
				})
			}
		}
	}

	declared := map[string]any{}
	if raw, has := schema["properties"]; has {
		properties, err := asObject(raw, "properties at "+pathLabel(path))
		if err != nil {
			return err
		}
		declared = properties
		for _, name := range sortedKeys(properties) {
			child, present := instance[name]
			if !present {
				continue
			}
			childSchema, err := asObject(properties[name], fmt.Sprintf("property %q at %s", name, pathLabel(path)))
			if err != nil {
				return err
			}
			if err := v.validate(child, childSchema, childPath(path, name), out); err != nil {
				return err
			}
		}
	}

	raw, has := schema["additionalProperties"]
	if !has {
		return nil
	}
	switch allowed := raw.(type) {
	case bool:
		if allowed {
			return nil
		}
		for _, name := range sortedKeys(instance) {
			if _, known := declared[name]; known {
				continue
			}
			*out = append(*out, Violation{
				InstancePath: childPath(path, name),
				Keyword:      "additionalProperties",
				Message:      fmt.Sprintf("%q is not a property the contract declares, and the contract sets additionalProperties: false", name),
			})
		}
		return nil
	case map[string]any:
		for _, name := range sortedKeys(instance) {
			if _, known := declared[name]; known {
				continue
			}
			if err := v.validate(instance[name], allowed, childPath(path, name), out); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("%s: additionalProperties is a %T, expected a boolean or a schema", pathLabel(path), raw)
	}
}

func (v *SchemaValidator) validateArray(instance []any, schema map[string]any, path string, out *[]Violation) error {
	if raw, has := schema["items"]; has {
		items, err := asObject(raw, "items at "+pathLabel(path))
		if err != nil {
			return err
		}
		for index, entry := range instance {
			if err := v.validate(entry, items, indexPath(path, index), out); err != nil {
				return err
			}
		}
	}
	if err := checkBounds(len(instance), schema, path, out, "minItems", "maxItems", "items"); err != nil {
		return err
	}
	return nil
}

func (v *SchemaValidator) validateCombinators(instance any, schema map[string]any, path string, out *[]Violation) error {
	if raw, has := schema["allOf"]; has {
		branches, ok := raw.([]any)
		if !ok {
			return fmt.Errorf("%s: allOf is a %T, expected a list", pathLabel(path), raw)
		}
		for index, branch := range branches {
			branchSchema, err := asObject(branch, fmt.Sprintf("allOf branch %d at %s", index, pathLabel(path)))
			if err != nil {
				return err
			}
			if err := v.validate(instance, branchSchema, path, out); err != nil {
				return err
			}
		}
	}

	raw, has := schema["anyOf"]
	if !has {
		return nil
	}
	branches, ok := raw.([]any)
	if !ok {
		return fmt.Errorf("%s: anyOf is a %T, expected a list", pathLabel(path), raw)
	}
	if len(branches) == 0 {
		return fmt.Errorf("%s: anyOf is empty, so no instance could satisfy it", pathLabel(path))
	}

	// Each branch is checked into its own buffer: a branch that fails is not a violation on
	// its own, it is evidence for the single "no branch matched" violation reported below.
	var summaries []string
	for index, branch := range branches {
		branchSchema, err := asObject(branch, fmt.Sprintf("anyOf branch %d at %s", index, pathLabel(path)))
		if err != nil {
			return err
		}
		var branchViolations []Violation
		if err := v.validate(instance, branchSchema, path, &branchViolations); err != nil {
			return err
		}
		if len(branchViolations) == 0 {
			return nil
		}
		summaries = append(summaries, fmt.Sprintf("branch %d: %s", index+1, branchViolations[0].String()))
	}
	*out = append(*out, Violation{
		InstancePath: path,
		Keyword:      "anyOf",
		Message:      "the instance satisfies none of the declared alternatives: " + strings.Join(summaries, "; "),
	})
	return nil
}

func checkString(instance string, schema map[string]any, path string, out *[]Violation) error {
	return checkBounds(len([]rune(instance)), schema, path, out, "minLength", "maxLength", "characters")
}

func checkNumber(instance json.Number, schema map[string]any, path string, out *[]Violation) error {
	value, ok := asFloat(instance)
	if !ok {
		return fmt.Errorf("%s: %q is not a number", pathLabel(path), instance.String())
	}
	if raw, has := schema["minimum"]; has {
		limit, ok := asFloat(raw)
		if !ok {
			return fmt.Errorf("%s: minimum is a %T, expected a number", pathLabel(path), raw)
		}
		if value < limit {
			*out = append(*out, Violation{
				InstancePath: path,
				Keyword:      "minimum",
				Message:      fmt.Sprintf("the contract allows at least %v, the service sent %v", limit, value),
			})
		}
	}
	if raw, has := schema["maximum"]; has {
		limit, ok := asFloat(raw)
		if !ok {
			return fmt.Errorf("%s: maximum is a %T, expected a number", pathLabel(path), raw)
		}
		if value > limit {
			*out = append(*out, Violation{
				InstancePath: path,
				Keyword:      "maximum",
				Message:      fmt.Sprintf("the contract allows at most %v, the service sent %v", limit, value),
			})
		}
	}
	return nil
}

// checkBounds applies a pair of size bounds (minLength/maxLength, minItems/maxItems).
func checkBounds(size int, schema map[string]any, path string, out *[]Violation, minKey, maxKey, unit string) error {
	if raw, has := schema[minKey]; has {
		limit, ok := asFloat(raw)
		if !ok {
			return fmt.Errorf("%s: %s is a %T, expected a number", pathLabel(path), minKey, raw)
		}
		if float64(size) < limit {
			*out = append(*out, Violation{
				InstancePath: path,
				Keyword:      minKey,
				Message:      fmt.Sprintf("the contract requires at least %v %s, the service sent %d", limit, unit, size),
			})
		}
	}
	if raw, has := schema[maxKey]; has {
		limit, ok := asFloat(raw)
		if !ok {
			return fmt.Errorf("%s: %s is a %T, expected a number", pathLabel(path), maxKey, raw)
		}
		if float64(size) > limit {
			*out = append(*out, Violation{
				InstancePath: path,
				Keyword:      maxKey,
				Message:      fmt.Sprintf("the contract allows at most %v %s, the service sent %d", limit, unit, size),
			})
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Value helpers
// ---------------------------------------------------------------------------

// asFloat reads any numeric representation into a float64.
//
// Both sides of every comparison are numbers decoded from different places — YAML for the
// schema, JSON for the instance — so a single numeric notion is needed or `enum: [20]` would
// never match `20` in a body.
func asFloat(value any) (float64, bool) {
	switch number := value.(type) {
	case json.Number:
		parsed, err := number.Float64()
		if err != nil {
			return 0, false
		}
		return parsed, true
	case float64:
		return number, true
	case float32:
		return float64(number), true
	case int:
		return float64(number), true
	case int8:
		return float64(number), true
	case int16:
		return float64(number), true
	case int32:
		return float64(number), true
	case int64:
		return float64(number), true
	case uint:
		return float64(number), true
	case uint8:
		return float64(number), true
	case uint16:
		return float64(number), true
	case uint32:
		return float64(number), true
	case uint64:
		return float64(number), true
	}
	return 0, false
}

// isIntegral reports whether value is a number with no fractional part. JSON Schema defines
// "integer" mathematically, so 1.0 is an integer; Go's JSON decoder produces json.Number, and
// decoding it as one keeps ids above 2^53 exact instead of rounding them through float64.
func isIntegral(value any) bool {
	switch number := value.(type) {
	case json.Number:
		if _, err := number.Int64(); err == nil {
			return true
		}
		parsed, err := number.Float64()
		if err != nil {
			return false
		}
		return !math.IsInf(parsed, 0) && math.Trunc(parsed) == parsed
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return true
	case float64:
		return !math.IsInf(number, 0) && math.Trunc(number) == number
	case float32:
		return !math.IsInf(float64(number), 0) && math.Trunc(float64(number)) == float64(number)
	}
	return false
}

// jsonEqual compares two decoded values the way JSON Schema means equality: numbers compare
// numerically, everything else structurally. YAML decodes `500` as int and JSON decodes `500`
// as json.Number, so a naive comparison would report every numeric enum as a mismatch.
func jsonEqual(left, right any) bool {
	if leftFloat, leftOK := asFloat(left); leftOK {
		rightFloat, rightOK := asFloat(right)
		return rightOK && leftFloat == rightFloat
	}
	switch leftValue := left.(type) {
	case nil:
		return right == nil
	case string:
		rightValue, ok := right.(string)
		return ok && leftValue == rightValue
	case bool:
		rightValue, ok := right.(bool)
		return ok && leftValue == rightValue
	case []any:
		rightValue, ok := right.([]any)
		if !ok || len(leftValue) != len(rightValue) {
			return false
		}
		for index := range leftValue {
			if !jsonEqual(leftValue[index], rightValue[index]) {
				return false
			}
		}
		return true
	case map[string]any:
		rightValue, ok := right.(map[string]any)
		if !ok || len(leftValue) != len(rightValue) {
			return false
		}
		for key, value := range leftValue {
			other, present := rightValue[key]
			if !present || !jsonEqual(value, other) {
				return false
			}
		}
		return true
	}
	return false
}

// describeValue names a value's JSON type and, where useful, its content. A type mismatch is
// only actionable when it says what arrived as well as what was expected.
func describeValue(value any) string {
	switch typed := value.(type) {
	case nil:
		return "null"
	case string:
		return fmt.Sprintf("string %s", quoteShort(typed))
	case bool:
		return fmt.Sprintf("boolean %t", typed)
	case json.Number:
		return "number " + typed.String()
	case int, int64, float64:
		return fmt.Sprintf("number %v", typed)
	case []any:
		return fmt.Sprintf("array of %d", len(typed))
	case map[string]any:
		keys := sortedKeys(typed)
		if len(keys) > 6 {
			keys = append(keys[:6], "...")
		}
		return fmt.Sprintf("object with keys [%s]", strings.Join(keys, ", "))
	}
	return fmt.Sprintf("%T", value)
}

// quoteShort truncates a long string so a failure message stays readable.
func quoteShort(text string) string {
	const limit = 60
	runes := []rune(text)
	if len(runes) <= limit {
		return fmt.Sprintf("%q", text)
	}
	return fmt.Sprintf("%q...", string(runes[:limit]))
}

func sortedKeys(object map[string]any) []string {
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// pathLabel renders an instance path for a schema-side error message, where the empty path
// means the schema itself is the subject rather than a value.
func pathLabel(path string) string {
	if path == "" {
		return "the root schema"
	}
	return path
}

func childPath(path, name string) string {
	if path == "" {
		return name
	}
	return path + "." + name
}

func indexPath(path string, index int) string {
	return fmt.Sprintf("%s[%d]", path, index)
}
