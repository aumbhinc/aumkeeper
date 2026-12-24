// Package dollarguard holds one check: new code may not write a dollar sign
// before an amount (#1344, part of Operation Aum Global #1332). A business
// has one currency, so its amounts go through the shared currency formatter,
// which knows the symbol, the grouping and the decimals.
//
// The check reads the source of the app, not its output. It looks at Go
// string and character literals, page templates, scripts, styles and SQL. It
// can't see a sign assembled at run time from something other than a literal.
//
// Signs belong in internal/currency. testdata/approved.txt lists other files
// that may write dollars, each with the reason. testdata/existing.txt lists
// the lines that did when the check was added; it should only get shorter.
package dollarguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const (
	repoRoot     = "../.."
	approvedFile = "testdata/approved.txt"
	existingFile = "testdata/existing.txt"
	updateEnv    = "UPDATE_DOLLAR_BASELINE"

	// currencyPackage holds the symbols (#1333), so signs belong there.
	currencyPackage = "internal/currency/"
)

// roots are the folders with code that can reach an owner or a customer.
var roots = []string{"api", "cmd", "db", "examples", "internal"}

// finding is one line that writes a dollar sign before an amount.
type finding struct {
	File string // slash path from the repo root
	Line int
	Text string // the source line with its white space collapsed
}

// key identifies a finding in existing.txt. It has no line number, so moving
// code around a file doesn't change it.
func (f finding) key() string { return f.File + "\t" + f.Text }

// TestNoNewHardcodedDollarSigns fails when code outside the approved files
// writes a dollar sign that existing.txt doesn't already list.
func TestNoNewHardcodedDollarSigns(t *testing.T) {
	approved := readApproved(t)
	found, err := scanTree(os.DirFS(repoRoot), roots, approved)
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv(updateEnv) != "" {
		writeExisting(t, found)
		return
	}
	fresh, gone := compare(found, readExisting(t))
	for _, f := range fresh {
		t.Errorf("%s:%d writes a dollar sign before an amount:\n\t%s", f.File, f.Line, f.Text)
	}
	if len(fresh) > 0 {
		t.Errorf("Not every business uses dollars. Format a business's amount with the shared helper "+
			"(render.USD in Go, {{ currency }} in a page), or send the page formatted text. "+
			"If the amount is one AumKeeper itself charges, which stays in USD, add the file to internal/dollarguard/%s with the reason. "+
			"If you only edited or moved a line that was already listed, run %s=1 go test ./internal/dollarguard and commit %s.",
			approvedFile, updateEnv, existingFile)
	}
	// Not a failure: work that removes dollar signs shouldn't turn main red
	// because another pull request changed this list first.
	for _, key := range gone {
		t.Logf("no longer in the code, remove it from %s: %s", existingFile, key)
	}
}

// Every approved file must exist, so a renamed file can't leave a hole that
// a later file of the same name falls into.
func TestApprovedFilesExist(t *testing.T) {
	for name := range readApproved(t) {
		if _, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(name))); err != nil {
			t.Errorf("%s lists %s: %v", approvedFile, name, err)
		}
	}
}

// TestGuardFailsOnDeliberateViolation adds a violation of each kind to a
// made-up tree and checks it against the real lists, the way the check above
// runs.
func TestGuardFailsOnDeliberateViolation(t *testing.T) {
	violations := map[string]string{
		"internal/services/new.go":         "package services\n\nimport \"fmt\"\n\nfunc total(v float64) string { return fmt.Sprintf(\"Total $%.2f\", v) }\n",
		"api/templates/new.html":           "<p>Total: ${{ .Total }}</p>\n",
		"api/static/js/new.js":             "el.textContent = \"$\" + total.toFixed(2);\n",
		"db/migrations/299901010000_x.sql": "SELECT '$' || total FROM orders;\n",
	}
	approved, existing := readApproved(t), readExisting(t)
	for name, src := range violations {
		dir := t.TempDir()
		full := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		found, err := scanTree(os.DirFS(dir), roots, approved)
		if err != nil {
			t.Fatal(err)
		}
		if fresh, _ := compare(found, existing); len(fresh) != 1 || fresh[0].File != name {
			t.Errorf("%s: the guard reported %v, want exactly this file", name, fresh)
		}
	}
}

// A second copy of a line that is already listed is new code too.
func TestGuardCountsRepeatedLines(t *testing.T) {
	line := finding{File: "a.go", Line: 1, Text: `"$" + x`}
	again := line
	again.Line = 9
	fresh, gone := compare([]finding{line, again}, map[string]int{line.key(): 1, "b.go\tgone": 1})
	if len(fresh) != 1 || fresh[0].Line != 9 {
		t.Errorf("fresh = %v, want the second copy", fresh)
	}
	if len(gone) != 1 || gone[0] != "b.go\tgone" {
		t.Errorf("gone = %v", gone)
	}
}

func TestDollarRules(t *testing.T) {
	cases := []struct {
		file, src string
		want      bool
	}{
		// Go: amounts.
		{"a.go", `var s = fmt.Sprintf("$%d.%02d", a, b)`, true},
		{"a.go", `var s = fmt.Sprintf("%s$%s.%02d", sign, a, b)`, true},
		{"a.go", `var s = "$" + v`, true},
		{"a.go", `var s = "change $" + v`, true},
		{"a.go", `func f() { b.WriteByte('$') }`, true},
		{"a.go", `func f() { b.WriteRune('\u0024') }`, true},
		{"a.go", `var s = "It costs $5 a month."`, true},
		{"a.go", `var s = fmt.Sprintf("Free stays $%d, with no time limit.", n)`, true},
		{"a.go", `var s = fmt.Sprintf("%s ($%d off)", name, n)`, true},
		{"a.go", `var s = "such as $1,200.50"`, true},
		{"a.go", "var s = `SELECT '$' || total FROM orders`", true},
		{"a.go", `var label = "Cost ($)"`, true},
		{"a.go", `const sign = "$"`, true},
		{"a.go", `var s = price("$5") + " a month"`, true},
		{"a.go", "var s = `<b>${{ .Total }}</b>`", true},
		// Go: not amounts.
		{"a.go", "var s = `SELECT id FROM orders WHERE id = $1 AND total > $2`", false},
		{"a.go", `var s = " AND o.status = $3"`, false},
		{"a.go", "var s = `SELECT id FROM tasks WHERE ` + taskDay(\"$2\") + ` >= $1`", false},
		{"a.go", `func f() { add("c.order_id = $%d", id) }`, false},
		{"a.go", "var re = regexp.MustCompile(`^[a-z]+$`)", false},
		{"a.go", `var s = groups.ReplaceAllString(v, "$1 $2")`, false},
		{"a.go", `var s = groups.ReplaceAllString(v, "$$5 off")`, true},
		{"a.go", `var s = label(groups.ReplaceAllString(v, "x"), "$5")`, true},
		{"a.go", `var s = groups.ReplaceAllString("costs $5", v)`, true},
		{"a.go", `var s = strings.ReplaceAll(msg, "$", symbol)`, false},
		{"a.go", `var s = strings.ReplaceAll(msg, "USD ", "$5 ")`, true},
		{"a.go", `var q = fmt.Sprintf("$%d", len(args))`, false},
		{"a.go", `var q = fmt.Sprintf("$%d", len(args)+1)`, false},
		{"a.go", `var s = fmt.Sprintf("$%d", dollars)`, true},
		{"a.go", `var s = fmt.Sprintf("$%d", len(args)*5)`, true},
		{"a.go", `var s = fmt.Sprintf("Total $%d", len(args))`, true},
		{"a.go", `var s = strings.TrimPrefix(v, "$")`, false},
		{"a.go", `var s = strings.NewReplacer("$", "", ",", "").Replace(v)`, false},
		{"a.go", `func f(r rune) bool { return r == '$' }`, false},
		{"a.go", "// Costs $5.00.\nvar s = 1", false},
		{"a.go", `var s = render.USD(v)`, false},
		// Pages.
		{"a.html", `<b>${{ .Price }}</b>`, true},
		{"a.html", `<b>$ {{ .Price }}</b>`, true},
		{"a.html", `<b>{{ printf "$%.2f" .Price }}</b>`, true},
		{"a.html", `<span class="prefix">$</span><input name="price">`, true},
		{"a.html", `<input placeholder="$0.00">`, true},
		{"a.html", `<b>&#36;{{ .Price }}</b>`, true},
		{"a.html", `<b>&dollar;{{ .Price }}</b>`, true},
		{"a.html", `<label for="cost">Cost ($)</label>`, true},
		{"a.html", `<b>{{ currency .Price }}</b>`, false},
		{"a.html", `{{ $v := .Orders }}{{ range $i, $x := $v.Rows }}{{ $x.Name }}{{ $.Slug }}{{ template "x" $ }}{{ end }}`, false},
		{"a.html", "{{/* costs $5 */}}<!-- $5 -->", false},
		// Scripts and styles.
		{"a.js", `x.textContent = "$" + cents;`, true},
		{"a.js", `x.textContent = n < 0 ? "−$" : "$";`, true},
		{"a.js", "x.textContent = `$${cents}`;", true},
		{"a.js", `x.textContent = "\u0024" + cents;`, true},
		{"a.js", "x.textContent = `${name}`; $(x); $el.hide(); $.get(u);", false},
		{"a.js", `if (/^[0-9]+$/.test(v) || /\.\d{2}$/i.test(v)) v = v.replace("$", "").replace(/[$,]/g, "");`, false},
		{"a.js", `s = s.replace(/(\d)(\d{3})/, "$1,$2");`, false},
		{"a.js", "// costs $5\nx();", false},
		{"a.css", `.price::before{content:"$"}`, true},
		{"a.css", `a[href$=".pdf"]{color:red}`, false},
		// SQL.
		{"a.sql", `SELECT '$' || total FROM orders;`, true},
		{"a.sql", "CREATE FUNCTION f() RETURNS trigger AS $$ BEGIN RETURN NEW; END $$ LANGUAGE plpgsql;\nDO $body$ BEGIN END $body$;", false},
		{"a.sql", `ALTER TABLE t ADD CHECK (slug ~ '^[a-z]+$'); -- $5`, false},
	}
	for _, c := range cases {
		src := c.src
		if strings.HasSuffix(c.file, ".go") {
			src = "package a\n\n" + src + "\n"
		}
		got, err := scanFile(c.file, []byte(src))
		if err != nil {
			t.Errorf("%s: %v", c.src, err)
			continue
		}
		if (len(got) > 0) != c.want {
			t.Errorf("%s %s\n\treported %v, want reported = %v", c.file, c.src, got, c.want)
		}
	}
}

// compare splits what was found into lines existing doesn't cover and the
// existing entries nothing matched any more.
func compare(found []finding, existing map[string]int) (fresh []finding, gone []string) {
	left := make(map[string]int, len(existing))
	for k, n := range existing {
		left[k] = n
	}
	for _, f := range found {
		if left[f.key()] > 0 {
			left[f.key()]--
			continue
		}
		fresh = append(fresh, f)
	}
	for k, n := range left {
		if n > 0 {
			gone = append(gone, k)
		}
	}
	sort.Strings(gone)
	return fresh, gone
}

// scanTree reads every source file under roots except tests, vendored
// scripts, the currency package and approved files.
func scanTree(tree fs.FS, roots []string, approved map[string]string) ([]finding, error) {
	var out []finding
	for _, root := range roots {
		if _, err := fs.Stat(tree, root); err != nil {
			continue // a made-up tree has only the folders it needs
		}
		err := fs.WalkDir(tree, root, func(name string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "testdata" || d.Name() == "vendor" {
					return fs.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(name, "_test.go") || strings.HasPrefix(name, currencyPackage) || approved[name] != "" {
				return nil
			}
			src, err := fs.ReadFile(tree, name)
			if err != nil {
				return err
			}
			found, err := scanFile(name, src)
			out = append(out, found...)
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func scanFile(name string, src []byte) ([]finding, error) {
	lines := map[int]bool{}
	switch path.Ext(name) {
	case ".go":
		if err := scanGo(name, src, lines); err != nil {
			return nil, err
		}
	case ".html", ".tmpl", ".gohtml", ".js", ".css", ".svg", ".webmanifest":
		scanPage(string(src), path.Ext(name), lines)
	case ".sql":
		s := blank(sqlComment, string(src))
		markAll(s, sqlDollar, lines)
	default:
		return nil, nil
	}
	text := strings.Split(string(src), "\n")
	var out []finding
	for n := range lines {
		out = append(out, finding{File: name, Line: n, Text: strings.Join(strings.Fields(text[n-1]), " ")})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Line < out[j].Line })
	return out, nil
}

var (
	// A sign, then a number, a format verb, or nothing: the amount follows
	// from the next part of the expression. The rest is for page and script
	// text held in Go: ${{ .Total }}, <b>$</b>, "$" + total.
	goAmount = regexp.MustCompile(`\$\s?(?:%[-+# 0-9.*]*[a-zA-Z]|[0-9]|$|\{\{|<|\)|["']\s*\+)`)
	// "$1" and "$%d" in SQL are parameters, not amounts.
	sqlText  = regexp.MustCompile(`\b(?:SELECT|INSERT|UPDATE|DELETE|WHERE|VALUES|JOIN|RETURNING|LIMIT|OFFSET|INTERVAL|ANY)\b|[=<>]\s*\$[0-9%]|\$[0-9]+::|[,(]\s*\$[0-9]+\s*[,)]`)
	sqlParam = regexp.MustCompile(`\$(?:[0-9]+|%d)`)
	// A quoted sign inside SQL, joined to an amount.
	sqlDollar  = regexp.MustCompile(`'[^'\n]*\$'\s*\|\||\$[0-9]+\.[0-9]{2}\b`)
	sqlComment = regexp.MustCompile(`--[^\n]*`)
	oneParam   = regexp.MustCompile(`^\$[1-9][0-9]?$`)
)

// readers are the calls that look for a sign in text someone typed, or build
// a pattern. They don't write one.
var readers = map[string]bool{
	"Trim": true, "TrimLeft": true, "TrimPrefix": true, "TrimSuffix": true, "TrimSpace": true, "NewReplacer": true,
	"Cut": true, "CutPrefix": true, "Contains": true, "ContainsRune": true, "ContainsAny": true, "HasPrefix": true, "HasSuffix": true,
	"Index": true, "IndexByte": true, "IndexRune": true, "Split": true, "Count": true,
	"MustCompile": true, "Compile": true, "MatchString": true,
}

func scanGo(name string, src []byte, lines map[int]bool) error {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	var stack []ast.Node
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		lit, ok := n.(*ast.BasicLit)
		if !ok || (lit.Kind != token.STRING && lit.Kind != token.CHAR) {
			return true
		}
		value, err := strconv.Unquote(lit.Value)
		if err != nil || !strings.Contains(value, "$") || readsSign(stack) || namesParam(value, stack) || namesGroups(value, stack) || numbersParam(value, stack) {
			return true
		}
		for _, at := range goDollars(value) {
			// A raw string spans lines: report the one with the sign.
			line := fset.Position(lit.Pos()).Line
			if strings.HasPrefix(lit.Value, "`") {
				line += strings.Count(value[:at], "\n")
			}
			lines[line] = true
		}
		return true
	})
	return nil
}

// goDollars is where value writes a sign before an amount.
func goDollars(value string) []int {
	if sqlText.MatchString(value) {
		var at []int
		for _, m := range sqlDollar.FindAllStringIndex(value, -1) {
			at = append(at, m[0])
		}
		// Anything after the sign other than a parameter is still an amount.
		rest := sqlParam.ReplaceAllStringFunc(value, func(s string) string { return strings.Repeat("_", len(s)) })
		for _, m := range goAmount.FindAllStringIndex(rest, -1) {
			at = append(at, m[0])
		}
		return at
	}
	var at []int
	for _, m := range goAmount.FindAllStringIndex(value, -1) {
		at = append(at, m[0])
	}
	return at
}

// readsSign reports whether the literal at the top of the stack is compared
// with text or handed to a call that searches it.
func readsSign(stack []ast.Node) bool {
	for i := len(stack) - 2; i >= 0; i-- {
		switch p := stack[i].(type) {
		case *ast.BinaryExpr:
			if p.Op == token.EQL || p.Op == token.NEQ {
				return true
			}
			if p.Op != token.ADD {
				return false
			}
		case *ast.ParenExpr:
		case *ast.CaseClause:
			for _, e := range p.List {
				if e == stack[i+1] {
					return true
				}
			}
			return false
		case *ast.CallExpr:
			switch fn := p.Fun.(type) {
			case *ast.SelectorExpr:
				// strings.ReplaceAll(s, "$", symbol) looks for the sign in
				// order to replace it. Only that second argument is read;
				// the third is written, and is still checked.
				if fn.Sel.Name == "ReplaceAll" || fn.Sel.Name == "Replace" {
					return len(p.Args) > 2 && p.Args[1] == stack[i+1]
				}
				return readers[fn.Sel.Name]
			case *ast.Ident:
				return readers[fn.Name]
			}
			return false
		default:
			return false
		}
	}
	return false
}

// expanders are the regexp calls whose replacement text names the groups a
// pattern matched: in "$1 $2" the signs are references, not amounts. Each
// has that text as its second argument; the others are ordinary text.
var expanders = map[string]bool{"ReplaceAllString": true, "ExpandString": true}

// namesGroups reports whether value is the replacement text of such a call,
// as in ssnGroups.ReplaceAllString(s, "$1 $2"). There "$$" is how a real sign
// is written, so text holding one is still checked.
func namesGroups(value string, stack []ast.Node) bool {
	if len(stack) < 2 || strings.Contains(value, "$$") {
		return false
	}
	call, ok := stack[len(stack)-2].(*ast.CallExpr)
	if !ok || len(call.Args) < 2 || call.Args[1] != stack[len(stack)-1] {
		return false
	}
	fn, ok := call.Fun.(*ast.SelectorExpr)
	return ok && expanders[fn.Sel.Name]
}

// numbersParam reports whether value is the "$%d" of a query placeholder
// numbered by how many arguments there are so far:
// fmt.Sprintf("$%d", len(args)). A "$%d" filled with anything else can be
// whole dollars, and is still checked.
func numbersParam(value string, stack []ast.Node) bool {
	if value != "$%d" || len(stack) < 2 {
		return false
	}
	call, ok := stack[len(stack)-2].(*ast.CallExpr)
	if !ok || len(call.Args) != 2 || call.Args[0] != stack[len(stack)-1] {
		return false
	}
	if fn, ok := call.Fun.(*ast.SelectorExpr); !ok || fn.Sel.Name != "Sprintf" {
		return false
	}
	count := call.Args[1]
	if sum, ok := count.(*ast.BinaryExpr); ok && sum.Op == token.ADD {
		if n, ok := sum.Y.(*ast.BasicLit); !ok || n.Kind != token.INT {
			return false
		}
		count = sum.X
	}
	length, ok := count.(*ast.CallExpr)
	if !ok {
		return false
	}
	name, ok := length.Fun.(*ast.Ident)
	return ok && name.Name == "len"
}

// namesParam reports whether value is a parameter such as "$2" handed to a
// function that builds part of a query: `... AND ` + taskDay("$2") + ` ...`.
func namesParam(value string, stack []ast.Node) bool {
	if len(stack) < 3 || !oneParam.MatchString(value) {
		return false
	}
	if _, ok := stack[len(stack)-2].(*ast.CallExpr); !ok {
		return false
	}
	query := false
	for i := len(stack) - 3; i >= 0 && !query; i-- {
		sum, ok := stack[i].(*ast.BinaryExpr)
		if !ok {
			break
		}
		ast.Inspect(sum, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING && sqlText.MatchString(lit.Value) {
				query = true
			}
			return !query
		})
	}
	return query
}

var (
	templateNote  = regexp.MustCompile(`(?s)\{\{-?\s*/\*.*?\*/\s*-?\}\}`)
	templatePart  = regexp.MustCompile(`(?s)\{\{.*?\}\}`)
	quotedPart    = regexp.MustCompile("\"(?:[^\"\\\\\n]|\\\\.)*\"|`[^`]*`")
	htmlNote      = regexp.MustCompile(`(?s)<!--.*?-->`)
	blockNote     = regexp.MustCompile(`(?s)/\*.*?\*/`)
	lineNote      = regexp.MustCompile(`(?m)(^|[\s;{}])//[^\n]*`)
	writtenAsCode = regexp.MustCompile(`&#0*36;|&#[xX]0*24;|&dollar;|\\u0024|\\u\{0*24\}|\\x24`)
	// String.replace(pattern, "$1") puts back what the pattern matched, and
	// replace("$", "") removes a sign.
	scriptReader = regexp.MustCompile(`\.(?:replace|replaceAll|split|startsWith|indexOf|includes)\(\s*(?:/(?:[^/\\\n]|\\.)+/[a-z]*|"[^"\n]*"|'[^'\n]*')(?:\s*,\s*(?:"[^"\n]*"|'[^'\n]*'))?`)
	// A script regular expression, after something a value can't follow.
	scriptPattern = regexp.MustCompile(`([=(,:!&|?]\s*)/(?:[^/\\\n]|\\.)+/`)
	// What follows a written sign: the value, a number, the end of a string
	// or of an element. A letter, "." or "(" is a name, "{" a placeholder.
	// "($)" is the unit in a field's label.
	pageAmount = regexp.MustCompile("\\(\\$\\)|\\$(?:\\s*\x00|\\s?[0-9]|\\s*[\"'`<]|%|\\$\\{)")
)

// scanPage handles templates, scripts and styles. Everything that can't be a
// written sign is blanked first, keeping line breaks so lines still match.
func scanPage(src, ext string, lines map[int]bool) {
	s := blank(templateNote, src)
	s = templatePart.ReplaceAllStringFunc(s, func(part string) string {
		out := []byte(strings.Repeat("\x00", len(part)))
		for i := range out {
			if part[i] == '\n' {
				out[i] = '\n'
			}
		}
		// Keep the quoted text: {{ printf "$%.2f" .Price }}.
		for _, q := range quotedPart.FindAllStringIndex(part, -1) {
			copy(out[q[0]:q[1]], part[q[0]:q[1]])
		}
		return string(out)
	})
	s = blank(htmlNote, s)
	s = blank(blockNote, s)
	if ext != ".css" && ext != ".svg" {
		s = blank(lineNote, s)
		s = blank(scriptReader, s)
		s = blank(scriptPattern, s)
	}
	markAll(s, writtenAsCode, lines)
	markAll(s, pageAmount, lines)
}

// blank replaces each match with spaces, keeping its line breaks.
func blank(re *regexp.Regexp, s string) string {
	return re.ReplaceAllStringFunc(s, func(m string) string {
		return strings.Map(func(r rune) rune {
			if r == '\n' {
				return r
			}
			return ' '
		}, m)
	})
}

func markAll(s string, re *regexp.Regexp, lines map[int]bool) {
	for _, m := range re.FindAllStringIndex(s, -1) {
		lines[1+strings.Count(s[:m[0]], "\n")] = true
	}
}

// readApproved returns the approved files and their reasons.
func readApproved(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, line := range readLines(t, approvedFile) {
		name, reason, _ := strings.Cut(line, "\t")
		if strings.TrimSpace(reason) == "" {
			t.Fatalf("%s: %q needs a tab and a reason", approvedFile, line)
		}
		out[name] = reason
	}
	return out
}

func readExisting(t *testing.T) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, line := range readLines(t, existingFile) {
		if !strings.Contains(line, "\t") {
			t.Fatalf("%s: %q needs a file, a tab and the line", existingFile, line)
		}
		out[line]++
	}
	return out
}

// readLines skips blank lines and lines that start with "# ".
func readLines(t *testing.T, name string) []string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) != "" && !strings.HasPrefix(line, "# ") {
			out = append(out, line)
		}
	}
	return out
}

func writeExisting(t *testing.T, found []finding) {
	t.Helper()
	keys := make([]string, 0, len(found))
	for _, f := range found {
		keys = append(keys, f.key())
	}
	sort.Strings(keys)
	head := fmt.Sprintf("# Lines that already wrote a dollar sign before an amount: file, tab, line.\n"+
		"# This list should only get shorter. Do not add new code to it.\n"+
		"# Rewrite it with %s=1 go test ./internal/dollarguard\n", updateEnv)
	if err := os.WriteFile(existingFile, []byte(head+strings.Join(keys, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}
