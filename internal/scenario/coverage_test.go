package scenario

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// scanSource returns the scenario numbers of the TestSNN_ functions in src
// and the names of those whose body calls t.Skip, t.Skipf or t.SkipNow
// (anywhere inside, subtests included). Comments and strings do not count.
func scanSource(t *testing.T, src string) (nums, skippers []string) {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "src.go", src, 0)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		m := scenarioFunc.FindStringSubmatch(fn.Name.Name)
		if m == nil {
			continue
		}
		nums = append(nums, m[1])
		skips := false
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				switch sel.Sel.Name {
				case "Skip", "Skipf", "SkipNow":
					skips = true
				}
			}
			return true
		})
		if skips {
			skippers = append(skippers, fn.Name.Name)
		}
	}
	return
}

var scenarioFunc = regexp.MustCompile(`^TestS(\d\d)_`)

func TestScanSource(t *testing.T) {
	cases := []struct {
		name, src string
		skips     bool
	}{
		{"plain", "package x\nfunc TestS01_A(t *testing.T) { t.Log(1) }\n", false},
		{"Skip", "package x\nfunc TestS01_A(t *testing.T) { t.Skip(\"x\") }\n", true},
		{"Skipf", "package x\nfunc TestS01_A(t *testing.T) { t.Skipf(\"x\") }\n", true},
		{"SkipNow", "package x\nfunc TestS01_A(t *testing.T) { t.SkipNow() }\n", true},
		{"in subtest", "package x\nfunc TestS01_A(t *testing.T) { t.Run(\"a\", func(t *testing.T) { t.Skip(\"later\") }) }\n", true},
		{"comment only", "package x\n// t.Skip is gone\nfunc TestS01_A(t *testing.T) { t.Log(\"t.Skip\") }\n", false},
		{"other function skips", "package x\nfunc helper(t *testing.T) { t.Skip() }\nfunc TestS01_A(t *testing.T) {}\n", false},
		{"other test skips", "package x\nfunc TestS01_A(t *testing.T) {}\nfunc TestS02_B(t *testing.T) { t.Skip() }\n", true},
	}
	for _, c := range cases {
		nums, skippers := scanSource(t, c.src)
		if len(nums) == 0 {
			t.Errorf("%s: no scenario found", c.name)
		}
		if got := len(skippers) > 0; got != c.skips {
			t.Errorf("%s: skips = %v (%v), want %v", c.name, got, skippers, c.skips)
		}
	}
}

// TestScenarioCoverage fails unless every design §8.9 scenario 01-41 has a
// TestSNN_ test and no TestSNN_ file contains t.Skip.
func TestScenarioCoverage(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	var skipped []string
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		nums, skippers := scanSource(t, string(src))
		for _, n := range nums {
			have[n] = true
		}
		for _, s := range skippers {
			skipped = append(skipped, f+": "+s)
		}
	}
	var missing []string
	for n := 1; n <= 41; n++ {
		if k := fmt.Sprintf("%02d", n); !have[k] {
			missing = append(missing, "S"+k)
		}
	}
	if len(missing) > 0 {
		t.Errorf("scenarios without a test: %s", strings.Join(missing, ", "))
	}
	if len(skipped) > 0 {
		t.Errorf("scenario tests that skip: %s", strings.Join(skipped, "; "))
	}
	t.Logf("scenario coverage: %d of 41", 41-len(missing))
}
