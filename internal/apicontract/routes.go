// Package apicontract keeps the published OpenAPI document and the running service
// honest about each other.
//
// WHY this package exists: a contract that nobody verifies decays faster than prose,
// because it looks authoritative while being wrong. The OpenAPI file in api/ is only
// worth generating clients from if something fails when it stops describing the service.
// That something is this package plus the tests beside it.
//
// The check is deliberately static: it reads the router's registration lines and the
// contract's path templates and compares the two inventories. It runs without a server,
// a database or a network, so it is cheap enough for every change (NFR-002) and cannot be
// flaky. It proves route coverage, which is the defect that silently breaks a client
// worst — an endpoint that no longer exists. It does not prove a response body matches;
// that needs a live server and is a separate, slower check.
//
// Everything here reads source text. Nothing executes the service, and nothing here is
// imported by the service: this is developer-time tooling, not a runtime dependency.
package apicontract

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Methods is the set of HTTP methods an inventory may contain, in a stable order so
// sorted output is deterministic (NFR-004).
var Methods = []string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS", "TRACE"}

// Route is one endpoint: a method and a path template.
//
// Path is always in the contract's spelling, with parameters written as {name}. The
// router's ":name" spelling is rewritten by NormalizePath on the way in, so a Route from
// either inventory can be compared with == after construction. That is the whole reason
// the type exists rather than a pair of strings.
type Route struct {
	Method string
	Path   string
}

// String renders the route the way a human reports it: "GET /api/v1/movies/{id}".
func (r Route) String() string { return r.Method + " " + r.Path }

// ---------------------------------------------------------------------------
// Path spelling
// ---------------------------------------------------------------------------

// NormalizePath rewrites a router path into an OpenAPI path template.
//
// The router writes parameters as ":id" and the contract writes them as "{id}". The two
// spellings mean the same thing, and comparing them as plain strings happens to work for
// this repository today — which is exactly the kind of accidental agreement that breaks
// the day someone writes a route by hand. Normalising in one place means every comparison
// is a comparison of the same thing, and a path that cannot be normalised is an error
// rather than a silent mismatch.
//
// A Gin wildcard ("*path") is rejected instead of guessed at: it matches across segment
// boundaries, which an OpenAPI path template cannot express. Failing here tells the author
// to model the route as a path parameter or to say why it is out of scope, which is better
// than a check that quietly compares something else.
func NormalizePath(path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("path is empty")
	}
	if !strings.HasPrefix(path, "/") {
		return "", fmt.Errorf("path %q must start with %q", path, "/")
	}

	segments := strings.Split(path, "/")
	for i, segment := range segments {
		switch {
		case segment == "":
			// The leading empty segment, or a trailing slash. Nothing to rewrite.
		case strings.HasPrefix(segment, ":"):
			name := segment[1:]
			if name == "" {
				return "", fmt.Errorf("path %q has an unnamed parameter segment", path)
			}
			segments[i] = "{" + name + "}"
		case strings.HasPrefix(segment, "*"):
			return "", fmt.Errorf("path %q uses the Gin wildcard %q, which has no OpenAPI "+
				"path-template equivalent: describe it as a path parameter", path, segment)
		case strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}"):
			if len(segment) < 3 {
				return "", fmt.Errorf("path %q has a parameter segment with no name", path)
			}
		case strings.ContainsAny(segment, "{}"):
			return "", fmt.Errorf("path %q has a malformed parameter segment %q", path, segment)
		}
	}
	return strings.Join(segments, "/"), nil
}

// Shape erases parameter names so two paths can be compared structurally:
// "/api/v1/movies/{id}" and "/api/v1/movies/{movieID}" share the shape
// "/api/v1/movies/{}".
//
// This is what makes a renamed path parameter reportable as a rename instead of as one
// missing route plus one extra route. Those are different defects with different fixes, and
// a check that reports the wrong one sends its reader to the wrong file.
//
// A path that cannot be normalised is returned unchanged so that it shows up as a mismatch
// naming the original text rather than disappearing.
func Shape(path string) string {
	normalized, err := NormalizePath(path)
	if err != nil {
		return path
	}
	segments := strings.Split(normalized, "/")
	for i, segment := range segments {
		if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") {
			segments[i] = "{}"
		}
	}
	return strings.Join(segments, "/")
}

// PathVariables returns the parameter names of path, in order of appearance.
//
// Order matters: two paths with the same names in different positions are different routes
// that a client would call with its arguments swapped, so the comparison is positional.
func PathVariables(path string) []string {
	normalized, err := NormalizePath(path)
	if err != nil {
		return nil
	}
	var names []string
	for _, segment := range strings.Split(normalized, "/") {
		if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") {
			names = append(names, segment[1:len(segment)-1])
		}
	}
	return names
}

// joinPath concatenates a router group prefix and a registration path.
func joinPath(prefix, path string) string {
	switch {
	case prefix == "" || prefix == "/":
		return "/" + strings.TrimLeft(path, "/")
	case path == "" || path == "/":
		return prefix
	}
	return strings.TrimRight(prefix, "/") + "/" + strings.TrimLeft(path, "/")
}

// ---------------------------------------------------------------------------
// Router source
// ---------------------------------------------------------------------------

var (
	// ginRouterPattern matches the creation of a root router: "router := gin.New()".
	ginRouterPattern = regexp.MustCompile(`(?m)^[ \t]*(\w+)[ \t]*:?=[ \t]*gin\.(?:New|Default)\([ \t]*\)`)

	// groupPattern matches a group registration: `v1group := router.Group("/api/v1")`.
	groupPattern = regexp.MustCompile(`(?m)^[ \t]*(\w+)[ \t]*:?=[ \t]*(\w+)\.Group\([ \t]*"([^"]*)"[ \t]*\)`)

	// registrationPattern matches a route registration: `v1group.GET("/movies", ...)`.
	//
	// The opening quote may sit on the following line, which is how a long registration is
	// usually wrapped; whitespace is therefore allowed to span newlines between "(" and the
	// literal. Line starts are matched with spaces and tabs only, so the reported line number
	// stays the line the registration begins on.
	registrationPattern = regexp.MustCompile(`(?m)^[ \t]*(\w+)\.(\w+)\([ \t\r\n]*"([^"]*)"`)
)

// routerMethods maps a Gin registration method to the HTTP method it serves.
var routerMethods = map[string]string{
	"GET":     "GET",
	"POST":    "POST",
	"PUT":     "PUT",
	"PATCH":   "PATCH",
	"DELETE":  "DELETE",
	"HEAD":    "HEAD",
	"OPTIONS": "OPTIONS",
}

// ParseRouterSource extracts the routes a Gin router source file registers.
//
// It reads registrations, not a running router, because a running router answers for one
// build with one configuration while the defect this guards against is in the source. The
// receiver of each registration is resolved through its Group() chain, so a route grouped
// under "/api/v1" is reported with the prefix a client actually calls.
//
// It fails closed on anything it does not understand — a wildcard path, an unsupported
// registration method such as Handle() or Static(). A parser that silently skipped what it
// could not read would report agreement between two inventories while missing routes from
// one of them, which is the failure this whole package exists to prevent.
//
// Non-router receivers are ignored so that unrelated calls with a string argument (a logger,
// for instance) are not mistaken for routes.
func ParseRouterSource(src []byte) ([]Route, error) {
	text := string(src)

	// Root routers, then groups layered on top of them. A group's parent may itself be a
	// group, so prefixes are resolved transitively below.
	prefixes := map[string]string{}
	for _, match := range ginRouterPattern.FindAllStringSubmatch(text, -1) {
		prefixes[match[1]] = ""
	}

	rawGroupPrefix := map[string]string{}
	groupParent := map[string]string{}
	for _, match := range groupPattern.FindAllStringSubmatch(text, -1) {
		variable, parent, prefix := match[1], match[2], match[3]
		rawGroupPrefix[variable] = prefix
		groupParent[variable] = parent
	}

	var resolved = map[string]string{}
	var resolve func(name string, depth int) (string, error)
	resolve = func(name string, depth int) (string, error) {
		if prefix, ok := resolved[name]; ok {
			return prefix, nil
		}
		raw, isGroup := rawGroupPrefix[name]
		if !isGroup {
			// Not a group: either a root router (empty prefix) or an unrelated value.
			return "", nil
		}
		if depth > 16 {
			return "", fmt.Errorf("router group %q is nested too deeply or refers to itself", name)
		}
		parentPrefix, err := resolve(groupParent[name], depth+1)
		if err != nil {
			return "", err
		}
		joined := strings.TrimRight(joinPath(parentPrefix, raw), "/")
		if joined == "" {
			joined = "/"
		}
		resolved[name] = joined
		return joined, nil
	}

	// Known receivers: root routers and group variables. Anything else is not a router.
	receivers := map[string]bool{}
	for variable := range prefixes {
		receivers[variable] = true
	}
	for variable := range rawGroupPrefix {
		receivers[variable] = true
	}

	var routes []Route
	seen := map[string]bool{}

	for _, indices := range registrationPattern.FindAllStringSubmatchIndex(text, -1) {
		receiver := text[indices[2]:indices[3]]
		verb := text[indices[4]:indices[5]]
		rawPath := text[indices[6]:indices[7]]

		if !receivers[receiver] {
			// A call on something that is not a router: slog.Info("...") and friends.
			continue
		}
		if verb == "Group" {
			// Already accounted for by groupPattern.
			continue
		}

		var methods []string
		switch {
		case verb == "Any":
			methods = append(methods, Methods...)
		case routerMethods[verb] != "":
			methods = []string{routerMethods[verb]}
		default:
			return nil, fmt.Errorf("line %d: unsupported router registration %q on %q; "+
				"this check cannot describe it, so it must be taught how before the route can "+
				"be released", lineOf(text, indices[0]), verb, receiver)
		}

		prefix, err := resolve(receiver, 0)
		if err != nil {
			return nil, err
		}
		full, err := NormalizePath(joinPath(prefix, rawPath))
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", lineOf(text, indices[0]), err)
		}

		for _, method := range methods {
			route := Route{Method: method, Path: full}
			key := route.Method + " " + route.Path
			if seen[key] {
				// Gin refuses to register the same method and path twice, so this can only be
				// a source that would panic at startup; say so instead of silently deduplicating.
				return nil, fmt.Errorf("line %d: route %s is registered twice", lineOf(text, indices[0]), route)
			}
			seen[key] = true
			routes = append(routes, route)
		}
	}

	if len(routes) == 0 {
		return nil, fmt.Errorf("no route registrations found: the router source does not look " +
			"like a Gin router, so agreement with the contract would be vacuous")
	}
	sortRoutes(routes)
	return routes, nil
}

// ParseRouteList reads a route inventory from text, one "METHOD /path" per line.
//
// Blank lines and lines starting with '#' are skipped, so an inventory can carry the reason
// a route is listed. This is how a caller supplies an inventory without a router source —
// for instance a hand-maintained list of routes served by another binary.
func ParseRouteList(text []byte) ([]Route, error) {
	lines := strings.Split(string(text), "\n")
	var routes []Route
	known := map[string]bool{}
	for _, method := range Methods {
		known[method] = true
	}

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) != 2 {
			return nil, fmt.Errorf("line %d: expected \"METHOD /path\", got %q", i+1, trimmed)
		}
		method := strings.ToUpper(fields[0])
		if !known[method] {
			return nil, fmt.Errorf("line %d: %q is not an HTTP method this check knows", i+1, fields[0])
		}
		path, err := NormalizePath(fields[1])
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		routes = append(routes, Route{Method: method, Path: path})
	}
	if len(routes) == 0 {
		return nil, fmt.Errorf("route list is empty")
	}
	sortRoutes(routes)
	return routes, nil
}

// ---------------------------------------------------------------------------
// Contract document
// ---------------------------------------------------------------------------

// operationKeys are the path-item members that describe an operation.
var operationKeys = map[string]bool{
	"get": true, "put": true, "post": true, "delete": true,
	"patch": true, "head": true, "options": true, "trace": true,
}

// pathItemKeys are the path-item members that are not operations. They are listed so that a
// misspelt operation ("movi:" instead of "get:") is reported rather than silently reducing
// a path to zero methods.
var pathItemKeys = map[string]bool{
	"summary": true, "description": true, "servers": true, "parameters": true, "$ref": true,
}

// Contract is an OpenAPI document reduced to the facts a drift check needs.
type Contract struct {
	// OpenAPI is the declared specification version, e.g. "3.1.0".
	OpenAPI string
	// Paths lists the declared path templates, sorted.
	Paths []string
	// Routes lists every declared method and path template, sorted.
	Routes []Route
	// Problems lists structural defects found while reading the document: a path with no
	// operation, a member that is neither an operation nor a documented path-item field, or
	// a path template that cannot be normalised. They are collected rather than returned as
	// one error so the reader sees every defect in a single run.
	Problems []string
}

// LoadContractFile reads and parses an OpenAPI document.
func LoadContractFile(name string) (*Contract, error) {
	src, err := os.ReadFile(name)
	if err != nil {
		return nil, fmt.Errorf("read contract: %w", err)
	}
	contract, err := ParseContract(src)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return contract, nil
}

// contractDocument is the subset of the OpenAPI document this package reads. Path items are
// kept as raw YAML nodes so that unrecognised members are visible rather than silently
// dropped by a struct's field set.
type contractDocument struct {
	OpenAPI string               `yaml:"openapi"`
	Paths   map[string]yaml.Node `yaml:"paths"`
}

// ParseContract parses an OpenAPI document. See Contract.Problems for structural defects; a
// returned error means the document is not parseable YAML or has no paths at all.
func ParseContract(src []byte) (*Contract, error) {
	var document contractDocument
	if err := yaml.Unmarshal(src, &document); err != nil {
		return nil, fmt.Errorf("not valid YAML: %w", err)
	}
	if len(document.Paths) == 0 {
		return nil, fmt.Errorf("document declares no paths")
	}

	contract := &Contract{OpenAPI: document.OpenAPI}
	if !strings.HasPrefix(document.OpenAPI, "3.1") {
		contract.Problems = append(contract.Problems, fmt.Sprintf(
			"document declares openapi %q; this check validates the 3.1 dialect (nullable is "+
				"expressed as a type union there, so a 3.0 document would be read wrongly)",
			document.OpenAPI))
	}

	paths := make([]string, 0, len(document.Paths))
	for path := range document.Paths {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	for _, path := range paths {
		node := document.Paths[path]
		normalized, err := NormalizePath(path)
		if err != nil {
			contract.Problems = append(contract.Problems, fmt.Sprintf("path %q: %v", path, err))
			continue
		}

		operations := 0
		// A mapping node holds its children flat: key, value, key, value.
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := strings.ToLower(node.Content[i].Value)
			switch {
			case operationKeys[key]:
				operations++
				contract.Routes = append(contract.Routes, Route{Method: strings.ToUpper(key), Path: normalized})
			case pathItemKeys[key]:
				// A documented path-item member that is not an operation.
			default:
				contract.Problems = append(contract.Problems, fmt.Sprintf(
					"path %q declares %q, which is neither an operation nor a path-item field",
					path, node.Content[i].Value))
			}
		}
		if operations == 0 {
			contract.Problems = append(contract.Problems,
				fmt.Sprintf("path %q declares no operation", path))
			continue
		}
		contract.Paths = append(contract.Paths, path)
	}

	sortRoutes(contract.Routes)
	return contract, nil
}

// HasRoute reports whether the contract declares exactly this method and path.
func (c *Contract) HasRoute(route Route) bool {
	for _, declared := range c.Routes {
		if declared == route {
			return true
		}
	}
	return false
}

// HasShape reports whether the contract declares any path with this shape. See Shape for why
// shapes rather than paths are used where a parameter's name is unknown.
func (c *Contract) HasShape(shape string) bool {
	for _, declared := range c.Routes {
		if Shape(declared.Path) == shape {
			return true
		}
	}
	return false
}

// HasShapePrefix reports whether any declared path has a shape that starts with prefix.
//
// A client that builds a path by concatenation — base + "/providers/" + id — exposes only a
// prefix of the real path in its source. Accepting a prefix that some contract path continues
// keeps that check meaningful instead of forcing the client to be written in a style the
// check prefers.
func (c *Contract) HasShapePrefix(prefix string) bool {
	for _, declared := range c.Routes {
		if strings.HasPrefix(Shape(declared.Path), prefix) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Client source
// ---------------------------------------------------------------------------

var (
	goStringLiteral = regexp.MustCompile(`"((?:[^"\\\n]|\\.)*)"`)
	goRawLiteral    = regexp.MustCompile("`([^`\n]+)`")
	// printfVerb matches a format verb, which stands in for a path parameter whose name the
	// literal does not carry.
	printfVerb = regexp.MustCompile(`%[-+# 0-9.]*[a-zA-Z]`)
)

// ExtractPathShapes returns the URL path shapes written as string literals in Go source.
//
// It exists so that a client's paths can be held against the contract: a client that builds a
// URL the contract does not describe is a client that will 404 in production. Format verbs are
// erased into anonymous parameters ("/api/v1/movies/%d" becomes "/api/v1/movies/{}"), because a
// verb does not carry the parameter's name; the result is a shape, comparable with Shape.
//
// It reads literals, not call graphs: it cannot tell which client method uses a literal or with
// which HTTP method. The resulting check therefore proves presence, not agreement.
func ExtractPathShapes(src []byte) []string {
	text := string(src)
	var literals []string
	for _, match := range goStringLiteral.FindAllStringSubmatch(text, -1) {
		literals = append(literals, match[1])
	}
	for _, match := range goRawLiteral.FindAllStringSubmatch(text, -1) {
		literals = append(literals, match[1])
	}

	seen := map[string]bool{}
	var shapes []string
	for _, literal := range literals {
		shape, ok := pathShapeOfLiteral(literal)
		if !ok || seen[shape] {
			continue
		}
		seen[shape] = true
		shapes = append(shapes, shape)
	}
	sort.Strings(shapes)
	return shapes
}

// pathShapeOfLiteral turns one string literal into a path shape, or reports that the literal
// is not a path.
func pathShapeOfLiteral(literal string) (string, bool) {
	if strings.Contains(literal, `\`) {
		// An escape sequence in a URL literal would need unquoting to be read correctly, and
		// guessing would be worse than declining.
		return "", false
	}
	// A literal may carry a base URL in front of the path ("%s/api/v1/covers/%d"), so the path
	// is taken from its versioned root.
	if index := strings.Index(literal, "/"); index < 0 {
		return "", false
	} else if versioned := strings.Index(literal, "/api/"); versioned >= 0 {
		literal = literal[versioned:]
	} else if index > 0 {
		// Something before the first slash and no versioned root: not a path we can read.
		return "", false
	}

	if strings.ContainsAny(literal, ` ?#"`) {
		return "", false
	}
	literal = strings.ReplaceAll(literal, "%%", "%")
	literal = printfVerb.ReplaceAllString(literal, "{}")
	if strings.Contains(literal, "%") {
		// A stray verb the pattern did not cover: refusing to guess keeps the check honest.
		return "", false
	}
	if len(literal) < 2 {
		return "", false
	}
	literal = strings.TrimSuffix(literal, "/")
	if literal == "" {
		return "", false
	}
	return literal, true
}

// ---------------------------------------------------------------------------
// Comparison
// ---------------------------------------------------------------------------

// DriftKind classifies one difference between the two inventories.
type DriftKind string

const (
	// DriftNotInContract means the router registers a route the contract does not describe, so
	// no generated client can call it.
	DriftNotInContract DriftKind = "route is registered but missing from the contract"
	// DriftNotInRouter means the contract describes a route the router no longer serves, so a
	// generated client calls something that is not there.
	DriftNotInRouter DriftKind = "route is in the contract but not registered"
	// DriftParamRenamed means both sides serve the route but disagree on a path parameter's
	// name, which changes the parameter a generated client exposes.
	DriftParamRenamed DriftKind = "path parameter is named differently"
)

// Drift is one difference between two route inventories. Every field exists so that a failing
// check names the offending route rather than reporting a count.
type Drift struct {
	Kind DriftKind
	// Route is the route on whichever side has it, in normalized spelling.
	Route Route
	// Detail explains the difference when the kind alone is not enough, e.g. both parameter
	// name lists.
	Detail string
}

// String renders the drift the way a failing check should read: what kind of difference it is
// and which route it is about.
func (d Drift) String() string {
	if d.Detail == "" {
		return fmt.Sprintf("%s: %s", d.Kind, d.Route)
	}
	return fmt.Sprintf("%s: %s (%s)", d.Kind, d.Route, d.Detail)
}

// CompareRoutes reports every difference between a router inventory and a contract inventory.
//
// Routes are matched by shape first, so a renamed path parameter is reported as a rename rather
// than as one missing route plus one extra route. The result is sorted, so two runs over the
// same inputs produce the same list (NFR-004) and a failure message does not move between runs.
//
// An empty result means the two inventories describe the same routes with the same parameter
// names. It does not mean the responses agree.
func CompareRoutes(router, contract []Route) []Drift {
	routerByShape := map[string][]Route{}
	for _, route := range router {
		shape := Shape(route.Path)
		routerByShape[shape] = append(routerByShape[shape], route)
	}
	contractByShape := map[string][]Route{}
	for _, route := range contract {
		shape := Shape(route.Path)
		contractByShape[shape] = append(contractByShape[shape], route)
	}

	shapeSet := map[string]bool{}
	for shape := range routerByShape {
		shapeSet[shape] = true
	}
	for shape := range contractByShape {
		shapeSet[shape] = true
	}
	shapes := make([]string, 0, len(shapeSet))
	for shape := range shapeSet {
		shapes = append(shapes, shape)
	}
	sort.Strings(shapes)

	var drift []Drift
	for _, shape := range shapes {
		routerMethods := byMethod(routerByShape[shape])
		contractMethods := byMethod(contractByShape[shape])

		methodSet := map[string]bool{}
		for method := range routerMethods {
			methodSet[method] = true
		}
		for method := range contractMethods {
			methodSet[method] = true
		}
		methods := make([]string, 0, len(methodSet))
		for method := range methodSet {
			methods = append(methods, method)
		}
		sort.Strings(methods)

		for _, method := range methods {
			routerRoute, inRouter := routerMethods[method]
			contractRoute, inContract := contractMethods[method]
			switch {
			case inRouter && inContract:
				routerParams := PathVariables(routerRoute.Path)
				contractParams := PathVariables(contractRoute.Path)
				if strings.Join(routerParams, ",") != strings.Join(contractParams, ",") {
					drift = append(drift, Drift{
						Kind:  DriftParamRenamed,
						Route: routerRoute,
						Detail: fmt.Sprintf("router names %v, contract names %v",
							routerParams, contractParams),
					})
				}
			case inRouter:
				drift = append(drift, Drift{Kind: DriftNotInContract, Route: routerRoute})
			default:
				drift = append(drift, Drift{Kind: DriftNotInRouter, Route: contractRoute})
			}
		}
	}
	return drift
}

// byMethod indexes routes by method. Gin cannot register the same method and path twice, so
// the last entry wins without losing information in practice.
func byMethod(routes []Route) map[string]Route {
	index := make(map[string]Route, len(routes))
	for _, route := range routes {
		index[route.Method] = route
	}
	return index
}

// sortRoutes orders routes by path then method, giving every inventory the same canonical
// order so that a diff of two inventories is readable.
func sortRoutes(routes []Route) {
	sort.Slice(routes, func(i, j int) bool {
		if routes[i].Path != routes[j].Path {
			return routes[i].Path < routes[j].Path
		}
		return routes[i].Method < routes[j].Method
	})
}

// lineOf returns the 1-based line number of a byte offset, for error messages that point at the
// registration a human has to edit.
func lineOf(text string, offset int) int {
	if offset < 0 || offset > len(text) {
		return 0
	}
	return strings.Count(text[:offset], "\n") + 1
}
