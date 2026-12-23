package telemetry

import (
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
)

// This file decides how much of a request's path may be recorded. The rule: a
// value that could be a secret path parameter of any registered route is never
// written, whatever the method, whatever pattern matched, however it is encoded
// (WithSecretPathParameters). What is not known is taken for secret.

// patternSegment is one part of a route pattern between slashes.
type patternSegment struct {
	// text is the literal, unescaped as the mux does it, or the parameter's name.
	text string
	// parameter is a {name}; rest is a {name...} or the end of a pattern in "/",
	// which take everything that follows.
	parameter, rest bool
	secret          bool
}

// routeTable is what is known about the app's routes.
type routeTable struct {
	secrets []string
	// known holds the registered patterns, as the mux reports them.
	known map[string]bool
	// secretRoutes are the known ones with a secret parameter.
	secretRoutes [][]patternSegment
	// literals are the starts of the known patterns up to their first parameter,
	// each as "/v1/content": the only text of an unmatched path that is recorded.
	literals map[string]bool
	// methods are those a wrong method is told apart from an unknown path with.
	methods []string
}

func newRouteTable(patterns, secrets []string) routeTable {
	table := routeTable{
		secrets:  secrets,
		known:    make(map[string]bool, len(patterns)),
		literals: map[string]bool{},
		methods: []string{
			http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions,
		},
	}

	for _, pattern := range patterns {
		table.known[pattern] = true

		if method, _, found := strings.Cut(pattern, " "); found && !slices.Contains(table.methods, method) {
			table.methods = append(table.methods, method)
		}

		segments := table.parse(pattern)
		if hasSecret(segments) {
			table.secretRoutes = append(table.secretRoutes, segments)
		}

		var start strings.Builder

		for _, segment := range segments {
			if segment.parameter || segment.text == "" {
				break
			}

			start.WriteString("/" + segment.text)
			table.literals[start.String()] = true
		}
	}

	return table
}

func (t routeTable) parse(pattern string) []patternSegment {
	parts := strings.Split(strings.TrimPrefix(patternURLPath(pattern), "/"), "/")
	segments := make([]patternSegment, 0, len(parts))

	for i, part := range parts {
		name, isWildcard := strings.CutPrefix(part, "{")
		if !isWildcard {
			text, err := url.PathUnescape(part)
			if err != nil {
				text = part
			}

			segments = append(segments, patternSegment{text: text, rest: part == "" && i == len(parts)-1})

			continue
		}

		name = strings.TrimSuffix(name, "}")
		if name == "$" { // The path ends here, in a slash.
			segments = append(segments, patternSegment{})

			continue
		}

		name, rest := strings.CutSuffix(name, "...")
		segments = append(segments, patternSegment{text: name, parameter: true, rest: rest, secret: slices.Contains(t.secrets, name)})
	}

	return segments
}

func hasSecret(segments []patternSegment) bool {
	return slices.ContainsFunc(segments, func(s patternSegment) bool { return s.secret })
}

// trusted returns the pattern the mux reported for a request, or "" if it may
// not be one: for a CONNECT request that only lacks the last slash, ServeMux
// reports the raw path in its place.
func (t routeTable) trusted(method, pattern string) string {
	if method == http.MethodConnect && !t.known[pattern] {
		return ""
	}

	return pattern
}

// prefix returns the start of a path that no route of the app's own matched: its
// leading segments for as long as they are the literal start of a registered
// pattern, and nothing of what the caller made up. It ends in a slash when the
// path goes on after it. A segment is left out, and all after it, where a
// registered route has a secret parameter, even if it is a literal of another.
func (t routeTable) prefix(escapedPath string) string {
	segments := strings.Split(strings.TrimPrefix(escapedPath, "/"), "/")
	shown := ""

	for i, segment := range segments {
		next := shown + "/" + segment
		if !t.literals[next] || t.secretAt(segments[:i]) {
			break
		}

		shown = next
	}

	if shown != "" && shown != escapedPath {
		shown += "/"
	}

	return shown
}

// secretAt reports whether a registered route has a secret parameter right after
// these segments.
func (t routeTable) secretAt(before []string) bool {
	return slices.ContainsFunc(t.secretRoutes, func(route []patternSegment) bool {
		for i, value := range before {
			if i >= len(route) || !route[i].parameter && route[i].text != value {
				return false
			}
		}

		return len(route) > len(before) && route[len(before)].secret
	})
}

// shownPath returns what url.path may say about a request: the path itself, the
// pattern, or a start that is safe and "REDACTED".
func (t routeTable) shownPath(pattern, escapedPath string) string {
	route := patternURLPath(pattern)
	segments := t.parse(pattern)

	switch {
	case hasSecret(segments):
		return route
	case isCatchAll(route):
		start := t.prefix(escapedPath)
		if !isRootCatchAll(route) {
			start, _, _ = strings.Cut(route, "{")
		}

		if escapedPath == "/" || escapedPath == start {
			return escapedPath
		}

		return start + redactedValue
	case !t.known[pattern] || !isPlainPath(escapedPath) || t.couldHoldSecret(segments, escapedPath):
		return route
	default:
		return escapedPath
	}
}

// couldHoldSecret reports whether a value in the path, one that is not a literal
// of the matched route, sits where a registered route has a secret parameter.
func (t routeTable) couldHoldSecret(matched []patternSegment, plainPath string) bool {
	values := strings.Split(strings.TrimPrefix(plainPath, "/"), "/")

	for _, route := range t.secretRoutes {
		for i, value := range values {
			if i >= len(route) || !route[i].parameter && route[i].text != value {
				break // Not a path of that route, from here on.
			}

			if route[i].secret && (route[i].rest || i >= len(matched) || matched[i].parameter) {
				return true
			}
		}
	}

	return false
}

// isPlainPath reports whether a path has one reading only: no percent-encoding,
// no empty segment and no dot segment. The mux, a proxy and a caller can split
// any other path differently.
func isPlainPath(escapedPath string) bool {
	if !strings.HasPrefix(escapedPath, "/") || strings.Contains(escapedPath, "%") {
		return false
	}

	cleaned := path.Clean(escapedPath)

	return escapedPath == cleaned || escapedPath == cleaned+"/"
}

// patternPath returns a ServeMux pattern without its method.
func patternPath(pattern string) string {
	if method, route, found := strings.Cut(pattern, " "); found && !strings.Contains(method, "/") {
		return strings.TrimLeft(route, " \t")
	}

	return pattern
}

// patternURLPath returns the path of a ServeMux pattern, without method and host.
func patternURLPath(pattern string) string {
	if start := strings.IndexByte(pattern, '/'); start >= 0 {
		return pattern[start:]
	}

	return ""
}

// isCatchAll reports a route that does not say how its paths end: none at all,
// or one that ends in "/" or "...}".
func isCatchAll(route string) bool {
	return route == "" || strings.HasSuffix(route, "/") || strings.HasSuffix(route, "...}")
}

// isRootCatchAll reports a route that says nothing about the path: none at all,
// "/" or "/{path...}".
func isRootCatchAll(route string) bool {
	return isCatchAll(route) && strings.Count(route, "/") <= 1
}
