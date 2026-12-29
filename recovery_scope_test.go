package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The map is reviewed at call-site granularity. Adding another send, save,
// cleanup, or delegate must put it in a row with an executable fault test.
// Follow project calls in the run packages and include I/O in their helpers.
func recoverySites(t *testing.T) (map[string]string, map[string]bool) {
	t.Helper()
	packages := strings.Fields(". budget cascade checks claim draft kagent meter records work")
	tests := map[string]bool{}
	sites := map[string]string{}
	for _, dir := range packages {
		files, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range files {
			name := entry.Name()
			if !strings.HasSuffix(name, ".go") {
				continue
			}
			test := strings.HasSuffix(name, "_test.go")
			if dir == "." && !test && (strings.HasPrefix(name, "market") || slices.Contains([]string{"setup.go", "cli.go", "report.go"}, name)) {
				continue
			}
			path := filepath.Join(dir, name)
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			for _, decl := range f.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok {
					continue
				}
				id := strings.TrimSuffix(filepath.ToSlash(path), ".go") + "." + fn.Name.Name
				if test {
					if fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Test") && len(fn.Type.Params.List) == 1 && fn.Body != nil && len(fn.Body.List) > 0 {
						tests[fn.Name.Name] = true
					}
					continue
				}
				var calls []string
				ast.Inspect(fn.Body, func(node ast.Node) bool {
					if call, ok := node.(*ast.CallExpr); ok {
						if effect := operation(call); effect != "" {
							calls = append(calls, effect)
						}
					}
					return true
				})
				if len(calls) > 0 {
					if _, exists := sites[id]; exists {
						t.Fatalf("duplicate run step %s, distinguish receivers in the recovery table", id)
					}
					sites[id] = strings.Join(calls, " ")
				}
			}
		}
	}
	return sites, tests
}

func operation(call *ast.CallExpr) string {
	var name string
	switch f := call.Fun.(type) {
	case *ast.Ident:
		name = f.Name
		if slices.Contains(strings.Fields("string int int64 uint64 float64 uint32 byte rune bool len cap append make new panic copy clear close delete min max real imag complex recover"), name) {
			return ""
		}
	case *ast.SelectorExpr:
		if obj, ok := f.X.(*ast.Ident); ok {
			if slices.Contains(strings.Fields("strings sync slices errors regexp bytes maps math sort url cmp rand bufio context strconv filepath json sha256 base64 hex unicode utf8 io fmt binary reflect log"), obj.Name) {
				if !slices.Contains(strings.Fields("Copy CopyN CopyBuffer Encode WriteString Fprintf Fprintln Fprint ServeFile ReadAll Error Serve Now AfterFunc"), f.Sel.Name) {
					return ""
				}
			}
		}
		name = f.Sel.Name
	default:
		return "indirect"
	}
	if slices.Contains(strings.Fields("Lock Unlock RLock RUnlock Done AddDate Sub Hour Year Month Day UTC UnixNano IsZero Unix Before Equal Nanosecond Seconds String Error Buffer StringVar IntVar Bool StringToBytes Grow WriteByte WriteRune Bytes TrimSpace HasPrefix Contains Index Prefix Match MatchString Split FindStringSubmatch FindAllStringSubmatch IsDir Name Size HasSuffix Len Err Header Query EncodeToString DecodeString IsInt64 StatusCode QueryEscape PathEscape CompareAndSwap Clone Format Cmp"), name) {
		return ""
	}
	if name == "call" || name == "docker" || name == "dockerTo" || name == "ask" || name == "run" || name == "Save" {
		for _, arg := range call.Args {
			switch a := arg.(type) {
			case *ast.BasicLit:
				if a.Kind == token.STRING && len(a.Value) > 2 && len(a.Value) < 32 && !strings.ContainsAny(a.Value, " \n") {
					return name + ":" + strings.Trim(a.Value, "\"")
				}
			case *ast.Ident:
				if strings.HasSuffix(a.Name, "Query") || strings.HasSuffix(a.Name, "Mutation") {
					return name + ":" + a.Name
				}
			}
		}
	}
	return name
}

func TestRecoveryCoverage(t *testing.T) {
	sites, tests := recoverySites(t)
	for _, row := range runFaults {
		if row.step == "" || row.fault == "" || row.restart == "" || len(strings.Fields(row.tests)) == 0 {
			t.Errorf("incomplete recovery case for %q", row.step)
		}
		for _, test := range strings.Fields(row.tests) {
			if !tests[test] {
				t.Errorf("%s: missing fault test %s", row.step, test)
			}
		}
		for _, site := range strings.Split(row.sites, "\n") {
			id, want, ok := strings.Cut(site, "|")
			got, found := sites[id]
			if !ok || !found || got != want {
				t.Errorf("%s: %s changed, review the interruption test for %q\n  recorded %s\n  found    %s", row.step, id, row.fault, want, got)
			}
			delete(sites, id)
		}
	}
	for id, calls := range sites {
		t.Errorf("%s: add a fault test and a recovery row for %s", id, calls)
	}
}
