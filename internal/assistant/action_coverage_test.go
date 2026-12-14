package assistant

// The action coverage gate (#694). It finds every form, form button and
// script request in the HTML the app serves, and every route the app
// registers, and fails when one is missing from docs/action-coverage.json
// or when the manifest claims something the code does not have. See
// docs/action-coverage.md for how to update the manifest.

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const repoRoot = "../.."

// coverageManifest is docs/action-coverage.json.
type coverageManifest struct {
	Version int               `json:"version"`
	Jobs    map[string]string `json:"jobs"`
	Actions []coverageAction  `json:"actions"`
}

type coverageAction struct {
	// Key is "METHOD /path" with every template value written {}, or for
	// forms that post to their own page or to a computed address
	// "METHOD <self> file#id" and "METHOD <dynamic> file#n".
	Key string `json:"key"`
	// Surface is form, script or route (no HTML posts to it).
	Surface string `json:"surface"`
	// Paths are the addresses a <self> or <dynamic> action really posts
	// to. The first one decides Route; the others must be served by routes
	// other entries classify.
	Paths      []string `json:"paths,omitempty"`
	Route      string   `json:"route"`
	Job        string   `json:"job"`
	Service    string   `json:"service"`
	Tool       string   `json:"tool"`
	Permission string   `json:"permission"`
	Autonomy   string   `json:"autonomy"`
	Status     string   `json:"status"`
	Note       string   `json:"note,omitempty"`
}

var (
	coveragePermissions = []string{"public", "guest-link", "signed-in", "store-device", "member", "owner-admin", "owner", "platform-admin", "system"}
	coverageAutonomy    = []string{"none", "read", "draft-approve"}
	coverageExceptions  = []string{"auth", "physical", "external-consent", "platform-admin", "read-only"}
	coverageSurfaces    = []string{"form", "script", "route"}
	blockedReason       = regexp.MustCompile(`^blocked:[a-z0-9][a-z0-9-]*$`)
)

// foundAction is one action discovered in a page or script.
type foundAction struct {
	Key, Surface, File string
}

func TestActionCoverageManifest(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repoRoot, "docs", "action-coverage.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m coverageManifest
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("docs/action-coverage.json: %v", err)
	}
	if m.Version < 1 {
		t.Fatal("manifest version must be set")
	}

	found := discoverPageActions(t)
	app, shop := discoverRoutes(t)
	appMux, shopMux := patternMux(t, app), patternMux(t, shop)
	services := serviceTypes(t)

	if os.Getenv("ACTION_COVERAGE_DUMP") != "" {
		dumpDiscovered(t, found, app, shop, m)
	}
	if out := os.Getenv("ACTION_COVERAGE_SKELETON"); out != "" {
		writeSkeleton(t, out, found, app, shop, appMux, shopMux, m)
	}

	byKey := map[string]coverageAction{}
	for _, a := range m.Actions {
		if _, dup := byKey[a.Key]; dup {
			t.Errorf("%s: listed twice", a.Key)
		}
		byKey[a.Key] = a
		for _, e := range actionFieldErrors(m, a, services) {
			t.Error(e)
		}
	}

	// Every action a page or script can send is classified.
	// A key can be both a form and the script that enhances it; the
	// manifest's surface must be one of the ways it was found.
	seen := map[string][]string{}
	for _, f := range found {
		if _, ok := byKey[f.Key]; !ok {
			t.Errorf("unmapped action %q in %s: add it to docs/action-coverage.json (see docs/action-coverage.md)", f.Key, f.File)
		}
		seen[f.Key] = append(seen[f.Key], f.Surface)
	}
	for key, surfaces := range seen {
		if a, ok := byKey[key]; ok && !slices.Contains(surfaces, a.Surface) {
			t.Errorf("%s: surface is %q, found as %v", key, a.Surface, surfaces)
		}
	}

	routed := map[string]bool{}
	for _, a := range m.Actions {
		if a.Surface != "route" && len(seen[a.Key]) == 0 {
			t.Errorf("%s: no page or script sends this any more; remove it or mark it surface \"route\"", a.Key)
		}
		method, path := splitKey(a.Key)
		paths := []string{path}
		if len(a.Paths) > 0 {
			paths = a.Paths
		} else if strings.HasPrefix(path, "<") {
			t.Errorf("%s: a <self> or <dynamic> action needs paths", a.Key)
			continue
		}
		if method == "ANY" {
			method = http.MethodPost
		}
		for i, p := range paths {
			got := resolveRoute(appMux, shopMux, method, p)
			if i == 0 && got != a.Route {
				t.Errorf("%s: %s is served by %q, manifest says %q", a.Key, p, got, a.Route)
			}
			if i > 0 {
				defer func(p, got string) {
					if !routed[got] {
						t.Errorf("%s: %s is served by %q, which no entry classifies", a.Key, p, got)
					}
				}(p, got)
			}
			if got == "/" && a.Surface != "route" {
				t.Errorf("%s: no route takes %s %s (only the home page catch-all)", a.Key, method, p)
			}
		}
		routed[a.Route] = true
	}

	// Every route that can change something has at least one entry.
	for _, p := range append(slices.Clone(app), shop...) {
		method, _ := splitPattern(p)
		if method == http.MethodGet || method == http.MethodHead {
			continue
		}
		if !routed[p] {
			t.Errorf("route %q may change data but no manifest action uses it", p)
		}
	}
}

// actionFieldErrors checks one entry on its own.
func actionFieldErrors(m coverageManifest, a coverageAction, services map[string]bool) []string {
	var errs []string
	bad := func(format string, args ...any) {
		errs = append(errs, fmt.Sprintf("%s: "+format, append([]any{a.Key}, args...)...))
	}
	if !slices.Contains(coverageSurfaces, a.Surface) {
		bad("surface %q is not one of %v", a.Surface, coverageSurfaces)
	}
	if _, ok := m.Jobs[a.Job]; !ok {
		bad("job %q is not in jobs", a.Job)
	}
	if !slices.Contains(coveragePermissions, a.Permission) {
		bad("permission %q is not one of %v", a.Permission, coveragePermissions)
	}
	if !slices.Contains(coverageAutonomy, a.Autonomy) {
		bad("autonomy %q is not one of %v", a.Autonomy, coverageAutonomy)
	}
	if a.Service == "" || !services[a.Service] {
		bad("service %q is not a type in internal/services, internal/repository or api/handlers", a.Service)
	}
	switch {
	case a.Status == "supported":
		tool, ok := LookupTool(a.Tool)
		if !ok {
			bad("supported needs a tool from assistant.Tools; %q is not one", a.Tool)
			break
		}
		if a.Autonomy != tool.Autonomy {
			bad("autonomy %q, but tool %s is %q", a.Autonomy, tool.Name, tool.Autonomy)
		}
	case blockedReason.MatchString(a.Status):
	case strings.HasPrefix(a.Status, "exception:") && slices.Contains(coverageExceptions, strings.TrimPrefix(a.Status, "exception:")):
	default:
		bad("status %q must be supported, blocked:<reason> or exception:<%s>", a.Status, strings.Join(coverageExceptions, "|"))
	}
	// No false advertising: a tool is named only when it exists and the
	// action is marked supported; unsupported actions get no autonomy.
	if a.Tool != "" {
		if _, ok := LookupTool(a.Tool); !ok {
			bad("tool %q does not exist in assistant.Tools", a.Tool)
		}
		if a.Status != "supported" {
			bad("names tool %q but is %q", a.Tool, a.Status)
		}
	} else if a.Autonomy != "none" {
		bad("autonomy %q without a tool", a.Autonomy)
	}
	// Tenant AI never gets platform-admin rights.
	_, path := splitKey(a.Key)
	admin := strings.HasPrefix(a.Route, "/admin") || strings.HasPrefix(path, "/admin")
	if admin || a.Permission == "platform-admin" || a.Job == "platform-admin" {
		if a.Permission != "platform-admin" || a.Job != "platform-admin" || a.Status != "exception:platform-admin" || a.Tool != "" || a.Autonomy != "none" {
			bad("platform admin actions must be job, permission and status platform-admin, with no tool")
		}
	}
	return errs
}

func TestToolsAreReal(t *testing.T) {
	names := map[string]bool{}
	for _, tool := range Tools {
		if names[tool.Name] {
			t.Errorf("tool %s listed twice", tool.Name)
		}
		names[tool.Name] = true
		if !slices.Contains(coverageAutonomy, tool.Autonomy) || tool.Autonomy == "none" {
			t.Errorf("tool %s: autonomy %q", tool.Name, tool.Autonomy)
		}
		if !slices.Contains(coveragePermissions, tool.Permission) || tool.Permission == "platform-admin" || tool.Permission == "public" {
			t.Errorf("tool %s: permission %q", tool.Name, tool.Permission)
		}
		if tool.Intent != "" && !slices.Contains(intents, tool.Intent) {
			t.Errorf("tool %s: intent %q is not one the router accepts", tool.Name, tool.Intent)
		}
	}
	// Every working intent has a tool, so the manifest can name it.
	for _, in := range intents {
		if in == IntentClarify || in == IntentUnsupported {
			continue
		}
		found := false
		for _, tool := range Tools {
			found = found || tool.Intent == in
		}
		if !found {
			t.Errorf("intent %q has no entry in assistant.Tools", in)
		}
	}
	// Each tool's endpoint is a real route.
	app, _ := discoverRoutes(t)
	for _, tool := range Tools {
		if !slices.Contains(app, tool.Endpoint) {
			t.Errorf("tool %s: endpoint %q is not registered", tool.Name, tool.Endpoint)
		}
	}
}

// --- pages and scripts ---

var (
	tmplAction = regexp.MustCompile(`\{\{.*?\}\}`)
	attrRe     = regexp.MustCompile(`(?is)\b(method|action|formaction|formmethod|id)\s*=\s*"([^"]*)"`)
	commentRe  = regexp.MustCompile(`(?s)<!--.*?-->`)
	tagStart   = regexp.MustCompile(`(?i)<(/?form|button|input)\b`)
	fetchRe    = regexp.MustCompile(`\bfetch\(\s*`)
	methodRe   = regexp.MustCompile(`method\s*:\s*["']([A-Za-z]+)["']`)
	fetchArg   = regexp.MustCompile(`^[A-Za-z0-9_.$]+`)
	// computedMethod is a method set from a variable: {method}, {method,
	// …} or method: m.
	computedMethod = regexp.MustCompile(`[{,]\s*method\s*[,}]|\bmethod\s*:\s*[A-Za-z_$]`)
)

func discoverPageActions(t *testing.T) []foundAction {
	t.Helper()
	var out []foundAction
	for _, dir := range []string{"api/templates", "api/handlers/commerce_pages"} {
		walk(t, dir, ".html", func(rel, src string) {
			out = append(out, formActions(t, rel, src)...)
			out = append(out, fetchActions(rel, src)...)
		})
	}
	walk(t, "api/static", ".js", func(rel, src string) {
		out = append(out, fetchActions(rel, src)...)
	})
	return out
}

func walk(t *testing.T, dir, ext string, fn func(rel, src string)) {
	t.Helper()
	err := filepath.WalkDir(filepath.Join(repoRoot, dir), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(p) != ext {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(repoRoot, p)
		fn(filepath.ToSlash(rel), string(b))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// formActions lists the forms and form buttons in one page. A form's
// method defaults to GET; method="dialog" forms never reach the server.
func formActions(t *testing.T, rel, src string) []foundAction {
	src = commentRe.ReplaceAllString(src, "")
	var out []foundAction
	// Forms without an id that post to themselves or to a computed
	// address are numbered among themselves only, so adding other forms
	// to the page does not renumber them.
	formMethod, anon := "", 0
	for _, loc := range tagStart.FindAllStringSubmatchIndex(src, -1) {
		name := strings.ToLower(src[loc[2]:loc[3]])
		end := tagEnd(src, loc[1])
		if end < 0 {
			t.Errorf("%s: unterminated <%s>", rel, name)
			continue
		}
		attrs := tagAttrs(src[loc[0]:end])
		switch name {
		case "/form":
			formMethod = ""
		case "form":
			formMethod = strings.ToUpper(attrs["method"])
			if formMethod == "" {
				formMethod = http.MethodGet
			}
			if formMethod == "DIALOG" {
				continue
			}
			out = append(out, pageKeys(rel, "form", formMethod, attrs["action"], attrs, &anon)...)
		default:
			action, ok := attrs["formaction"]
			if !ok {
				continue
			}
			method := strings.ToUpper(attrs["formmethod"])
			if method == "" {
				method = formMethod
			}
			if method == "" {
				method = http.MethodGet
			}
			out = append(out, pageKeys(rel, "form", method, action, attrs, &anon)...)
		}
	}
	return out
}

// tagEnd finds the '>' that closes a tag, skipping {{ }} and quotes.
func tagEnd(src string, i int) int {
	quote := byte(0)
	for i < len(src) {
		switch {
		case strings.HasPrefix(src[i:], "{{"):
			j := strings.Index(src[i:], "}}")
			if j < 0 {
				return -1
			}
			i += j + 2
			continue
		case quote != 0 && src[i] == quote:
			quote = 0
		case quote == 0 && (src[i] == '"' || src[i] == '\''):
			quote = src[i]
		case quote == 0 && src[i] == '>':
			return i + 1
		}
		i++
	}
	return -1
}

func tagAttrs(tag string) map[string]string {
	// Hide template actions so quotes inside them don't end a value.
	var saved []string
	tag = tmplAction.ReplaceAllStringFunc(tag, func(s string) string {
		saved = append(saved, s)
		return "\x00" + strconv.Itoa(len(saved)-1) + "\x00"
	})
	restore := regexp.MustCompile("\x00([0-9]+)\x00")
	attrs := map[string]string{}
	for _, m := range attrRe.FindAllStringSubmatch(tag, -1) {
		attrs[strings.ToLower(m[1])] = restore.ReplaceAllStringFunc(m[2], func(s string) string {
			n, _ := strconv.Atoi(strings.Trim(s, "\x00"))
			return saved[n]
		})
	}
	return attrs
}

func pageKeys(rel, surface, method, action string, attrs map[string]string, anon *int) []foundAction {
	ref := func() string {
		if attrs["id"] != "" {
			return rel + "#" + attrs["id"]
		}
		*anon++
		return rel + "#" + strconv.Itoa(*anon)
	}
	if strings.TrimSpace(action) == "" {
		return []foundAction{{Key: method + " <self> " + ref(), Surface: surface, File: rel}}
	}
	var out []foundAction
	seen := map[string]bool{}
	for _, v := range expandTemplate(action) {
		path := normalizePath(v)
		key := method + " " + path
		if path == "" || path == "{}" {
			key = method + " <dynamic> " + ref()
		}
		if !seen[key] {
			seen[key] = true
			out = append(out, foundAction{Key: key, Surface: surface, File: rel})
		}
	}
	return out
}

// expandTemplate returns every text an action attribute can render to:
// each branch of {{ if }}/{{ with }}/{{ range }} … {{ else }} … {{ end }},
// with other template values written {}.
func expandTemplate(s string) []string {
	type tok struct {
		text   string
		action string
	}
	var toks []tok
	for s != "" {
		i := strings.Index(s, "{{")
		if i < 0 {
			toks = append(toks, tok{text: s})
			break
		}
		j := strings.Index(s[i:], "}}")
		if j < 0 {
			toks = append(toks, tok{text: s})
			break
		}
		toks = append(toks, tok{text: s[:i]}, tok{action: strings.Trim(strings.TrimSpace(s[i+2:i+j]), "- ")})
		s = s[i+j+2:]
	}
	pos := 0
	var seq func() ([]string, string)
	seq = func() ([]string, string) {
		out := []string{""}
		cat := func(alts []string) {
			var next []string
			for _, a := range out {
				for _, b := range alts {
					next = append(next, a+b)
				}
			}
			out = next
		}
		for pos < len(toks) {
			tk := toks[pos]
			pos++
			word, _, _ := strings.Cut(tk.action, " ")
			switch {
			case tk.action == "":
				cat([]string{tk.text})
			case word == "end" || word == "else":
				return out, tk.action
			case word == "if" || word == "with" || word == "range":
				var alts []string
				hasElse := false
				for {
					branch, stop := seq()
					alts = append(alts, branch...)
					if !strings.HasPrefix(stop, "else") {
						break
					}
					hasElse = hasElse || stop == "else"
				}
				if !hasElse {
					alts = append(alts, "")
				}
				cat(alts)
			default:
				cat([]string{"{}"})
			}
		}
		return out, ""
	}
	out, _ := seq()
	return out
}

func normalizePath(p string) string {
	p = strings.TrimSpace(p)
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	return p
}

// fetchActions lists script requests that can change data. GET and HEAD
// requests only read and are left out.
func fetchActions(rel, src string) []foundAction {
	var out []foundAction
	locs := fetchRe.FindAllStringIndex(src, -1)
	for n, loc := range locs {
		rest := src[loc[1]:]
		limit := len(rest)
		if n+1 < len(locs) {
			limit = locs[n+1][0] - loc[1]
		}
		window := rest[:min(limit, 400)]
		method := http.MethodGet
		if m := methodRe.FindStringSubmatch(window); m != nil {
			method = strings.ToUpper(m[1])
		} else if computedMethod.MatchString(window) {
			// The method is a variable, so it may write: count it as POST.
			method = http.MethodPost
		}
		if method == http.MethodGet || method == http.MethodHead {
			continue
		}
		// A computed address is named by the expression it starts with,
		// which stays the same when other requests are added to the file.
		key := method + " <dynamic> " + rel + "#fetch(" + fetchArg.FindString(rest) + ")"
		if rest != "" && strings.ContainsRune("\"'`", rune(rest[0])) {
			q := rest[0]
			if end := strings.IndexByte(rest[1:], q); end >= 0 {
				path := normalizePath(tmplAction.ReplaceAllString(rest[1:1+end], "{}"))
				if after := strings.TrimSpace(rest[2+end:]); strings.HasPrefix(after, "+") {
					path = strings.TrimSuffix(path, "/") + "/{}"
				}
				key = method + " " + path
			}
		}
		out = append(out, foundAction{Key: key, Surface: "script", File: rel})
	}
	return out
}

// --- routes ---

// discoverRoutes reads the patterns the app registers on its two muxes:
// the app mux ("mux") and the storefront mux ("shopMux"). It reads
// cmd/myapp and the Register methods in api/handlers.
func discoverRoutes(t *testing.T) (app, shop []string) {
	t.Helper()
	fset := token.NewFileSet()
	consts := map[string]string{}
	var files []*ast.File
	for _, dir := range []struct{ path, pkg string }{{"cmd/myapp", ""}, {"api/handlers", "handlers."}} {
		matches, err := filepath.Glob(filepath.Join(repoRoot, dir.path, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range matches {
			if strings.HasSuffix(p, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(fset, p, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, f)
			for _, d := range f.Decls {
				g, ok := d.(*ast.GenDecl)
				if !ok || g.Tok != token.CONST {
					continue
				}
				for _, spec := range g.Specs {
					vs := spec.(*ast.ValueSpec)
					for i, name := range vs.Names {
						if i < len(vs.Values) {
							if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
								v, _ := strconv.Unquote(lit.Value)
								consts[dir.pkg+name.Name] = v
								consts[name.Name] = v
							}
						}
					}
				}
			}
		}
	}
	var eval func(ast.Expr, map[string]string) (string, bool)
	eval = func(e ast.Expr, vars map[string]string) (string, bool) {
		switch e := e.(type) {
		case *ast.BasicLit:
			v, err := strconv.Unquote(e.Value)
			return v, err == nil && e.Kind == token.STRING
		case *ast.Ident:
			if v, ok := vars[e.Name]; ok {
				return v, true
			}
			v, ok := consts[e.Name]
			return v, ok
		case *ast.SelectorExpr:
			if x, ok := e.X.(*ast.Ident); ok {
				v, ok := consts[x.Name+"."+e.Sel.Name]
				return v, ok
			}
		case *ast.BinaryExpr:
			if e.Op == token.ADD {
				a, ok1 := eval(e.X, vars)
				b, ok2 := eval(e.Y, vars)
				return a + b, ok1 && ok2
			}
		case *ast.ParenExpr:
			return eval(e.X, vars)
		}
		return "", false
	}
	add := func(list *[]string, p string) {
		if !slices.Contains(*list, p) {
			*list = append(*list, p)
		}
	}
	var visit func(n ast.Node, vars map[string]string)
	visit = func(n ast.Node, vars map[string]string) {
		ast.Inspect(n, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.RangeStmt:
				lit, ok := n.X.(*ast.CompositeLit)
				val, ok2 := n.Value.(*ast.Ident)
				if !ok || !ok2 {
					return true
				}
				for _, elt := range lit.Elts {
					v, ok := eval(elt, vars)
					if !ok {
						return true
					}
					inner := map[string]string{}
					for k, x := range vars {
						inner[k] = x
					}
					inner[val.Name] = v
					visit(n.Body, inner)
				}
				return false
			case *ast.CallExpr:
				sel, ok := n.Fun.(*ast.SelectorExpr)
				if !ok || (sel.Sel.Name != "Handle" && sel.Sel.Name != "HandleFunc") || len(n.Args) != 2 {
					return true
				}
				recv, ok := sel.X.(*ast.Ident)
				if !ok || (recv.Name != "mux" && recv.Name != "shopMux") {
					return true
				}
				p, ok := eval(n.Args[0], vars)
				if !ok {
					t.Errorf("%s: cannot read the route pattern; use a string constant", fset.Position(n.Pos()))
					return true
				}
				if recv.Name == "shopMux" {
					add(&shop, p)
				} else {
					add(&app, p)
				}
			}
			return true
		})
	}
	for _, f := range files {
		visit(f, map[string]string{})
	}
	sort.Strings(app)
	sort.Strings(shop)
	if len(app) < 50 || len(shop) < 5 {
		t.Fatalf("found only %d app and %d shop routes; the route reader is broken", len(app), len(shop))
	}
	return app, shop
}

// patternMux is a ServeMux with the same patterns as the app, so route
// precedence is the standard library's own.
func patternMux(t *testing.T, patterns []string) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	for _, p := range patterns {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("route %q: %v", p, r)
				}
			}()
			mux.Handle(p, http.NotFoundHandler())
		}()
	}
	return mux
}

func resolveRoute(app, shop *http.ServeMux, method, path string) string {
	mux := app
	if strings.HasPrefix(path, "/shop/") {
		mux = shop
	}
	path = strings.ReplaceAll(path, "{}", "1")
	r := httptest.NewRequest(method, "http://aumkeeper.test"+path, nil)
	_, pattern := mux.Handler(r)
	return pattern
}

func splitPattern(p string) (method, path string) {
	if m, rest, ok := strings.Cut(p, " "); ok {
		return m, rest
	}
	return "", p
}

func splitKey(k string) (method, rest string) {
	method, rest, _ = strings.Cut(k, " ")
	return method, rest
}

// serviceTypes is every exported type in the packages that do the work.
func serviceTypes(t *testing.T) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	fset := token.NewFileSet()
	for _, dir := range []string{"internal/services", "internal/repository", "api/handlers", "internal/assistant", "internal/export", "internal/billing"} {
		matches, _ := filepath.Glob(filepath.Join(repoRoot, dir, "*.go"))
		pkg := filepath.Base(dir)
		for _, p := range matches {
			if strings.HasSuffix(p, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(fset, p, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range f.Decls {
				if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.TYPE {
					for _, s := range g.Specs {
						if ts := s.(*ast.TypeSpec); ts.Name.IsExported() {
							out[pkg+"."+ts.Name.Name] = true
						}
					}
				}
			}
		}
	}
	return out
}

// dumpDiscovered prints what the gate sees, for updating the manifest:
// ACTION_COVERAGE_DUMP=1 go test ./internal/assistant -run ActionCoverage
func dumpDiscovered(t *testing.T, found []foundAction, app, shop []string, m coverageManifest) {
	known := map[string]bool{}
	for _, a := range m.Actions {
		known[a.Key] = true
	}
	var b strings.Builder
	for _, f := range found {
		mark := " "
		if !known[f.Key] {
			mark = "+"
		}
		fmt.Fprintf(&b, "%s %-7s %-60s %s\n", mark, f.Surface, f.Key, f.File)
	}
	for _, p := range app {
		fmt.Fprintf(&b, "  route   app  %s\n", p)
	}
	for _, p := range shop {
		fmt.Fprintf(&b, "  route   shop %s\n", p)
	}
	t.Log("\n" + b.String())
}

// writeSkeleton writes manifest entries, unclassified, for every action
// and changing route the manifest lacks: a starting point for a person to
// classify (ACTION_COVERAGE_SKELETON=/tmp/new.json).
func writeSkeleton(t *testing.T, out string, found []foundAction, app, shop []string, appMux, shopMux *http.ServeMux, m coverageManifest) {
	known, routed := map[string]bool{}, map[string]bool{}
	for _, a := range m.Actions {
		known[a.Key] = true
		routed[a.Route] = true
	}
	var add []coverageAction
	for _, f := range found {
		if known[f.Key] {
			continue
		}
		known[f.Key] = true
		method, path := splitKey(f.Key)
		a := coverageAction{Key: f.Key, Surface: f.Surface, Note: f.File}
		if !strings.HasPrefix(path, "<") {
			a.Route = resolveRoute(appMux, shopMux, method, path)
			routed[a.Route] = true
		}
		add = append(add, a)
	}
	for _, p := range append(slices.Clone(app), shop...) {
		method, path := splitPattern(p)
		if method == http.MethodGet || method == http.MethodHead || routed[p] {
			continue
		}
		if method == "" {
			method = "ANY"
		}
		add = append(add, coverageAction{Key: method + " " + path, Surface: "route", Route: p})
	}
	b, err := json.MarshalIndent(add, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, b, 0o644); err != nil {
		t.Fatal(err)
	}
}
