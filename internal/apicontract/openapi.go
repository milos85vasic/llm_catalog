package apicontract

// This file reads the contract as a *document* rather than as a route inventory.
//
// WHY a second reader exists: routes.go proves the contract and the router describe the same
// endpoints, which is the defect that breaks a client worst, but it says nothing about
// payloads. Validating a real response needs the schema the contract declares for that
// operation; driving requests from the contract needs the path and query parameters and the
// request body it declares. Getting to those means resolving $ref pointers, merging
// path-item-level and operation-level parameters, and handing the raw schema nodes to the
// validator in jsonschema.go.
//
// Everything here is decoded into generic YAML trees (map[string]any), not typed structs,
// deliberately. A struct silently drops keywords it does not know, so a validator built on
// typed structs would report agreement about a schema it only partly read — the exact failure
// this package exists to prevent. With raw trees an unsupported keyword is visible, and
// jsonschema.go fails closed on it instead of ignoring it.
//
// Nothing here executes the service and nothing here is imported by it: this remains
// developer-time tooling.

import (
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// httpMethods are the path-item members that describe an operation, in the spelling the
// OpenAPI document uses for them.
var httpMethods = []string{"get", "put", "post", "delete", "patch", "head", "options", "trace"}

// pathItemNonOperationKeys are the path-item members that are not operations. They are listed
// so that a misspelt operation ("movi:" instead of "get:") is reported rather than silently
// dropping a path.
var pathItemNonOperationKeys = map[string]bool{
	"summary": true, "description": true, "servers": true, "parameters": true, "$ref": true,
}

// Document is an OpenAPI document held as the generic tree it was decoded from.
type Document struct {
	raw  []byte
	root map[string]any
}

// ParseDocument decodes an OpenAPI document.
//
// A document with no `paths` is rejected rather than treated as an empty API: every check
// built on this type would otherwise pass while proving nothing.
func ParseDocument(src []byte) (*Document, error) {
	var root map[string]any
	if err := yaml.Unmarshal(src, &root); err != nil {
		return nil, fmt.Errorf("not valid YAML: %w", err)
	}
	if len(root) == 0 {
		return nil, fmt.Errorf("document is empty")
	}
	if _, ok := root["paths"]; !ok {
		return nil, fmt.Errorf("document declares no paths")
	}
	return &Document{raw: src, root: root}, nil
}

// LoadDocumentFile reads and decodes an OpenAPI document from disk.
func LoadDocumentFile(name string) (*Document, error) {
	src, err := os.ReadFile(name)
	if err != nil {
		return nil, fmt.Errorf("read contract: %w", err)
	}
	document, err := ParseDocument(src)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return document, nil
}

// Raw returns the bytes the document was decoded from.
func (d *Document) Raw() []byte { return d.raw }

// Root returns the decoded document.
//
// It is exposed so a caller can inspect the document itself — a test that derives a mutated
// copy needs to see the tree it edited, and hiding it would push those callers back to
// re-decoding the bytes and comparing a second, independent reading.
func (d *Document) Root() map[string]any { return d.root }

// SpecVersion returns the declared specification version, e.g. "3.1.0".
func (d *Document) SpecVersion() string {
	version, _ := d.root["openapi"].(string)
	return version
}

// Paths returns the declared path templates in sorted order, so two runs report the same
// order (NFR-004) and a failure message does not move between runs.
func (d *Document) Paths() []string {
	paths, _ := d.root["paths"].(map[string]any)
	names := make([]string, 0, len(paths))
	for name := range paths {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Resolve follows a local $ref pointer and returns the node it names.
//
// Only same-document pointers ("#/components/schemas/Error") are supported. A remote
// reference would require a fetch, which would make this check depend on the network and on
// someone else's availability; reporting that plainly is better than a check that passes or
// fails depending on connectivity.
func (d *Document) Resolve(ref string) (any, error) {
	node, err := d.pointer(ref)
	if err != nil {
		return nil, err
	}
	return d.ResolveNode(node)
}

// ResolveNode follows $ref chains starting from an already-decoded node.
//
// Callers that hold a node rather than a pointer — a parameter list entry, a response, a
// request body — need this: the node may itself be `{"$ref": "#/components/responses/..."}`,
// and comparing that placeholder against a schema would silently validate nothing.
func (d *Document) ResolveNode(node any) (any, error) {
	const maxDepth = 32
	for depth := 0; ; depth++ {
		object, ok := node.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("a $ref target resolved to a %T, which is not an object", node)
		}
		raw, has := object["$ref"]
		if !has {
			return object, nil
		}
		if depth >= maxDepth {
			return nil, fmt.Errorf("a $ref chain does not terminate within %d hops", maxDepth)
		}
		pointer, ok := raw.(string)
		if !ok {
			return nil, fmt.Errorf("$ref is a %T, expected a string", raw)
		}
		resolved, err := d.pointer(pointer)
		if err != nil {
			return nil, err
		}
		node = resolved
	}
}

// ResolveObject is Resolve for callers that need the resolved node as an object.
func (d *Document) ResolveObject(ref string) (map[string]any, error) {
	node, err := d.Resolve(ref)
	if err != nil {
		return nil, err
	}
	object, ok := node.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("$ref %q resolves to %T, which is not an object", ref, node)
	}
	return object, nil
}

// pointer walks a JSON pointer of the form "#/components/schemas/Error".
func (d *Document) pointer(pointer string) (any, error) {
	if pointer == "" || pointer == "#" {
		return d.root, nil
	}
	if !strings.HasPrefix(pointer, "#/") {
		return nil, fmt.Errorf("$ref %q is not a same-document pointer: this check resolves "+
			"only pointers beginning with %q, because a remote reference would make the "+
			"check depend on the network", pointer, "#/")
	}
	var node any = d.root
	for token := range strings.SplitSeq(strings.TrimPrefix(pointer, "#/"), "/") {
		// JSON pointer escaping: "~1" is "/" and "~0" is "~", and they must be unescaped in
		// that order or a literal "~1" in a name would be read as a slash.
		token = strings.ReplaceAll(strings.ReplaceAll(token, "~1", "/"), "~0", "~")
		object, ok := node.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("$ref %q: %q cannot be followed through a %T", pointer, token, node)
		}
		child, ok := object[token]
		if !ok {
			return nil, fmt.Errorf("$ref %q does not exist: there is no %q", pointer, token)
		}
		node = child
	}
	return node, nil
}

// ---------------------------------------------------------------------------
// Operations
// ---------------------------------------------------------------------------

// Operation is one declared method on one declared path.
type Operation struct {
	// Document is the contract this operation was read from, kept so parameters and
	// responses can resolve their own $ref pointers without the caller passing it back in.
	Document *Document
	// Method is the upper-case HTTP method, e.g. "PATCH".
	Method string
	// Path is the path template as declared, e.g. "/api/v1/movies/{id}".
	Path string
	// OperationID is the declared operationId. A client generator derives its function
	// names from it, so a test that derives requests from the contract uses it to key the
	// values a caller must supply.
	OperationID string

	pathItem map[string]any
	raw      map[string]any
}

// String renders the operation the way a failing check should name it.
func (o *Operation) String() string {
	if o.OperationID == "" {
		return o.Method + " " + o.Path
	}
	return fmt.Sprintf("%s %s (%s)", o.Method, o.Path, o.OperationID)
}

// Operations returns every declared operation, sorted by path then method.
//
// A path that declares no operation is an error rather than a silent omission: a client
// generator cannot see it, and every check driven from this list would skip it while
// appearing complete.
func (d *Document) Operations() ([]*Operation, error) {
	paths, _ := d.root["paths"].(map[string]any)
	var operations []*Operation

	for _, path := range d.Paths() {
		pathItem, err := asObject(paths[path], "path "+path)
		if err != nil {
			return nil, err
		}

		declared := 0
		for _, method := range httpMethods {
			raw, ok := pathItem[method]
			if !ok {
				continue
			}
			operationNode, err := asObject(raw, "operation "+strings.ToUpper(method)+" "+path)
			if err != nil {
				return nil, err
			}
			declared++
			id, _ := operationNode["operationId"].(string)
			operations = append(operations, &Operation{
				Document:    d,
				Method:      strings.ToUpper(method),
				Path:        path,
				OperationID: id,
				pathItem:    pathItem,
				raw:         operationNode,
			})
		}

		if declared == 0 {
			return nil, fmt.Errorf("path %q declares no operation", path)
		}
		// A member that is neither an operation nor a documented path-item field is a
		// misspelling. Reporting it here keeps this reader as strict as routes.go, which
		// reports the same defect on the inventory path.
		for key := range pathItem {
			if !pathItemNonOperationKeys[key] && !isOperationMethod(key) {
				return nil, fmt.Errorf("path %q declares %q, which is neither an operation nor "+
					"a path-item field", path, key)
			}
		}
	}

	if len(operations) == 0 {
		return nil, fmt.Errorf("document declares no operations")
	}
	sort.Slice(operations, func(i, j int) bool {
		if operations[i].Path != operations[j].Path {
			return operations[i].Path < operations[j].Path
		}
		return operations[i].Method < operations[j].Method
	})
	return operations, nil
}

func isOperationMethod(key string) bool {
	return slices.Contains(httpMethods, key)
}

// ---------------------------------------------------------------------------
// Parameters
// ---------------------------------------------------------------------------

// Parameter is one declared path, query, header or cookie parameter.
type Parameter struct {
	// Name is the parameter's name as a client must spell it.
	Name string
	// In is where it lives: "path", "query", "header" or "cookie".
	In string
	// Required reports whether the contract says a caller must send it.
	Required bool
	// Schema is the parameter's schema, still raw so the validator can read it.
	Schema map[string]any
}

// Parameters returns the operation's parameters, with path-item-level parameters merged in
// and every $ref resolved.
//
// Merging matters: an OpenAPI operation inherits the path item's parameters and may override
// one by name. Reading only the operation's own list would silently drop a parameter that a
// generated client must send, and the request derived from the contract would then be missing
// a value the server needs.
func (o *Operation) Parameters() ([]Parameter, error) {
	type key struct{ name, in string }

	merged := map[key]Parameter{}
	var order []key

	add := func(rawParameters any, source string) error {
		if rawParameters == nil {
			return nil
		}
		list, ok := rawParameters.([]any)
		if !ok {
			return fmt.Errorf("%s parameters of %s is a %T, expected a list", source, o, rawParameters)
		}
		for index, entry := range list {
			paramNode, err := o.Document.ResolveNode(entry)
			if err != nil {
				return fmt.Errorf("%s parameter %d of %s: %w", source, index, o, err)
			}
			object, err := asObject(paramNode, fmt.Sprintf("%s parameter %d of %s", source, index, o))
			if err != nil {
				return err
			}
			name, _ := object["name"].(string)
			where, _ := object["in"].(string)
			if name == "" || where == "" {
				return fmt.Errorf("%s parameter %d of %s declares no name or no location", source, index, o)
			}
			schema, _ := object["schema"].(map[string]any)
			parameter := Parameter{
				Name:     name,
				In:       where,
				Required: object["required"] == true || where == "path",
				Schema:   schema,
			}
			// A path parameter is required by the specification whatever the document says,
			// and treating it as optional would let a derived request omit it and 404.
			id := key{name: name, in: where}
			if _, seen := merged[id]; !seen {
				order = append(order, id)
			}
			merged[id] = parameter
		}
		return nil
	}

	// Path-item parameters first, then operation parameters, so an operation-level
	// definition overrides the inherited one.
	if err := add(o.pathItem["parameters"], "path-item"); err != nil {
		return nil, err
	}
	if err := add(o.raw["parameters"], "operation"); err != nil {
		return nil, err
	}

	parameters := make([]Parameter, 0, len(order))
	for _, id := range order {
		parameters = append(parameters, merged[id])
	}
	return parameters, nil
}

// ---------------------------------------------------------------------------
// Responses
// ---------------------------------------------------------------------------

// Response is one declared response for one status code.
type Response struct {
	// Status is the declared status code as written, e.g. "404".
	Status string
	// Description is the declared prose, kept because a failing check benefits from saying
	// what the response was supposed to mean.
	Description string
	// Content maps each declared media type to its schema. The schema is nil when the
	// document declares a media type without a schema, which the response check reports
	// rather than treating as "anything goes".
	Content map[string]map[string]any
}

// MediaTypes returns the declared media types, sorted.
func (r *Response) MediaTypes() []string {
	types := make([]string, 0, len(r.Content))
	for mediaType := range r.Content {
		types = append(types, mediaType)
	}
	sort.Strings(types)
	return types
}

// DeclaresJSON reports whether the response declares a JSON body.
func (r *Response) DeclaresJSON() bool {
	for mediaType := range r.Content {
		if isJSONMediaType(mediaType) {
			return true
		}
	}
	return false
}

// JSONSchema returns the schema declared for the JSON body. ok is false when no JSON media
// type is declared; a nil schema with ok true means JSON is declared without a schema.
func (r *Response) JSONSchema() (schema map[string]any, ok bool) {
	for mediaType, node := range r.Content {
		if isJSONMediaType(mediaType) {
			return node, true
		}
	}
	return nil, false
}

// Response returns the declared response for a status code.
//
// A status the document does not declare is reported as missing rather than treated as
// unconstrained: an undeclared status is precisely what a client cannot branch on, so the
// live check fails on it rather than skipping the body.
func (o *Operation) Response(status string) (*Response, bool, error) {
	responses, ok := o.raw["responses"].(map[string]any)
	if !ok {
		return nil, false, fmt.Errorf("%s declares no responses, so no client can know what it "+
			"returns", o)
	}
	raw, declared := responses[status]
	if !declared {
		return nil, false, nil
	}
	node, err := o.Document.ResolveNode(raw)
	if err != nil {
		return nil, false, fmt.Errorf("response %s of %s: %w", status, o, err)
	}
	object, err := asObject(node, "response "+status+" of "+o.String())
	if err != nil {
		return nil, false, err
	}

	description, _ := object["description"].(string)
	response := &Response{Status: status, Description: description, Content: map[string]map[string]any{}}
	if content, has := object["content"]; has && content != nil {
		contentObject, err := asObject(content, "content of response "+status+" of "+o.String())
		if err != nil {
			return nil, false, err
		}
		for mediaType, mediaNode := range contentObject {
			mediaObject, err := asObject(mediaNode, "content "+mediaType+" of response "+status+" of "+o.String())
			if err != nil {
				return nil, false, err
			}
			var schema map[string]any
			if declared, has := mediaObject["schema"]; has && declared != nil {
				schemaObject, err := asObject(declared, "schema of content "+mediaType+" of response "+status+" of "+o.String())
				if err != nil {
					return nil, false, err
				}
				// The node is resolved here so that a caller gets the schema rather than a
				// placeholder {"$ref": ...}: a caller that inspected Properties on the placeholder
				// would see an empty schema and would have to know to resolve it again.
				resolved, err := o.Document.ResolveNode(schemaObject)
				if err != nil {
					return nil, false, fmt.Errorf("schema of content %s of response %s of %s: %w", mediaType, status, o, err)
				}
				resolvedObject, err := asObject(resolved, "schema of content "+mediaType+" of response "+status+" of "+o.String())
				if err != nil {
					return nil, false, err
				}
				schema = resolvedObject
			}
			response.Content[mediaType] = schema
		}
	}
	return response, true, nil
}

// Statuses returns the declared status codes, sorted.
func (o *Operation) Statuses() ([]string, error) {
	responses, ok := o.raw["responses"].(map[string]any)
	if !ok || len(responses) == 0 {
		return nil, fmt.Errorf("%s declares no responses", o)
	}
	statuses := make([]string, 0, len(responses))
	for status := range responses {
		statuses = append(statuses, status)
	}
	sort.Strings(statuses)
	return statuses, nil
}

// ---------------------------------------------------------------------------
// Request bodies
// ---------------------------------------------------------------------------

// RequestBody is the request body declared for an operation.
type RequestBody struct {
	// Required reports whether the document says a body must be sent.
	Required bool
	// JSONSchema is the schema of the application/json body, or nil when the operation
	// declares no JSON body.
	JSONSchema map[string]any
}

// RequestBody returns the operation's declared request body.
func (o *Operation) RequestBody() (*RequestBody, bool, error) {
	raw, declared := o.raw["requestBody"]
	if !declared {
		return nil, false, nil
	}
	node, err := o.Document.ResolveNode(raw)
	if err != nil {
		return nil, false, fmt.Errorf("request body of %s: %w", o, err)
	}
	object, err := asObject(node, "request body of "+o.String())
	if err != nil {
		return nil, false, err
	}

	body := &RequestBody{Required: object["required"] == true}
	if content, has := object["content"]; has && content != nil {
		contentObject, err := asObject(content, "request body content of "+o.String())
		if err != nil {
			return nil, false, err
		}
		for mediaType, mediaNode := range contentObject {
			if !isJSONMediaType(mediaType) {
				continue
			}
			mediaObject, err := asObject(mediaNode, "request body content "+mediaType+" of "+o.String())
			if err != nil {
				return nil, false, err
			}
			if declared, has := mediaObject["schema"]; has && declared != nil {
				schemaObject, err := asObject(declared, "request body schema of "+o.String())
				if err != nil {
					return nil, false, err
				}
				// Resolved for the same reason as a response schema: a caller generating a body
				// needs the declared properties, not a placeholder pointer.
				resolved, err := o.Document.ResolveNode(schemaObject)
				if err != nil {
					return nil, false, fmt.Errorf("request body schema of %s: %w", o, err)
				}
				resolvedObject, err := asObject(resolved, "request body schema of "+o.String())
				if err != nil {
					return nil, false, err
				}
				body.JSONSchema = resolvedObject
			}
		}
	}
	return body, true, nil
}

// ---------------------------------------------------------------------------
// Small helpers
// ---------------------------------------------------------------------------

// asObject converts a decoded YAML node into an object, naming what was being read when it is
// not one. The name matters: a failure here has to point at a document location, because the
// reader has to edit that location.
func asObject(node any, what string) (map[string]any, error) {
	object, ok := node.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s is a %T, expected an object", what, node)
	}
	return object, nil
}

// isJSONMediaType reports whether a media type carries JSON. The suffix form is included
// because application/problem+json and friends are JSON to every parser that matters.
func isJSONMediaType(mediaType string) bool {
	base := strings.ToLower(strings.TrimSpace(strings.Split(mediaType, ";")[0]))
	return base == "application/json" || strings.HasSuffix(base, "+json")
}
