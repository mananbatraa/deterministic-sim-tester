// Package detlint finds sources of nondeterminism in Go code.
//
// It backs the rule that the native engine contains no goroutines, no real
// clock, no global randomness and no map iteration. A test runs it over the
// engine's own packages, so breaking the rule breaks the build.
package detlint

import (
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// allowDirective suppresses findings on its line. It must give a reason.
const allowDirective = "//dst:allow"

var bannedImports = map[string]string{
	"math/rand":    "use sim/rng",
	"math/rand/v2": "use sim/rng",
	"crypto/rand":  "use sim/rng",
	"hash/maphash": "its seed is random per process",
	"os":           "the engine must not read its environment",
	"net":          "the network is simulated",
	"sync":         "the engine is single threaded",
	"sync/atomic":  "the engine is single threaded",
	"runtime":      "the engine must not depend on the scheduler",
}

// bannedFuncs maps types.Func.FullName to a reason.
var bannedFuncs = map[string]string{}

func init() {
	for _, f := range []string{"Now", "Since", "Until", "Sleep", "After", "AfterFunc", "Tick", "NewTimer", "NewTicker"} {
		bannedFuncs["time."+f] = "reads the real clock"
	}
	for _, f := range []string{
		"maps.All", "maps.Keys", "maps.Values",
		"(reflect.Value).MapRange", "(reflect.Value).MapKeys", "(reflect.Value).Seq", "(reflect.Value).Seq2",
	} {
		bannedFuncs[f] = "map order is random"
	}
}

// Finding is one violation.
type Finding struct {
	// Pos is where the violation is.
	Pos token.Position
	// Msg describes it.
	Msg string
}

// String formats the finding as file:line: message.
func (f Finding) String() string {
	return fmt.Sprintf("%s:%d: %s", f.Pos.Filename, f.Pos.Line, f.Msg)
}

// Check analyses the non-test files of the package in dir.
func Check(dir string) ([]Finding, error) {
	fset := token.NewFileSet()
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return nil, fmt.Errorf("detlint: %w", err)
	}
	var files []*ast.File
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, p, nil, parser.ParseComments)
		if err != nil {
			return nil, fmt.Errorf("detlint: %w", err)
		}
		files = append(files, f)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("detlint: no Go files in %s: %w", dir, fs.ErrNotExist)
	}

	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{},
		Uses:  map[*ast.Ident]types.Object{},
	}
	var typeErrs []error
	conf := types.Config{
		Importer: importer.ForCompiler(fset, "source", nil),
		Error:    func(err error) { typeErrs = append(typeErrs, err) },
	}
	// Missing type information would hide findings, so type errors are fatal.
	if _, err := conf.Check(dir, fset, files, info); err != nil {
		return nil, fmt.Errorf("detlint: type-check %s: %w", dir, errors.Join(typeErrs...))
	}

	c := &checker{fset: fset, info: info}
	for _, f := range files {
		c.file(f)
	}
	slices.SortStableFunc(c.findings, func(a, b Finding) int {
		if d := strings.Compare(a.Pos.Filename, b.Pos.Filename); d != 0 {
			return d
		}
		return a.Pos.Offset - b.Pos.Offset
	})
	return c.findings, nil
}

type checker struct {
	fset     *token.FileSet
	info     *types.Info
	allowed  map[int]bool // lines of the current file
	findings []Finding
}

func (c *checker) file(f *ast.File) {
	c.allowed = map[int]bool{}
	for _, g := range f.Comments {
		for _, cm := range g.List {
			reason, ok := strings.CutPrefix(cm.Text, allowDirective)
			if !ok {
				continue
			}
			if strings.TrimSpace(reason) == "" {
				c.report(cm.Pos(), allowDirective+" needs a reason")
				continue
			}
			c.allowed[c.fset.Position(cm.Pos()).Line] = true
		}
	}
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue // the parser accepted it, so this cannot happen
		}
		if why, bad := bannedImports[path]; bad {
			c.report(imp.Pos(), fmt.Sprintf("import of %s: %s", path, why))
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.GoStmt:
			c.report(n.Pos(), "goroutine: scheduling is not deterministic")
		case *ast.SelectStmt:
			c.report(n.Pos(), "select: picks a ready case at random")
		case *ast.RangeStmt:
			if t := c.info.TypeOf(n.X); t != nil {
				if _, isMap := t.Underlying().(*types.Map); isMap {
					c.report(n.Pos(), "range over a map: order is random")
				}
			}
		case *ast.Ident:
			if fn, ok := c.info.Uses[n].(*types.Func); ok {
				if why, bad := bannedFuncs[fn.Origin().FullName()]; bad {
					c.report(n.Pos(), fmt.Sprintf("use of %s: %s", fn.Origin().FullName(), why))
				}
			}
		}
		return true
	})
}

func (c *checker) report(pos token.Pos, msg string) {
	p := c.fset.Position(pos)
	if !c.allowed[p.Line] {
		c.findings = append(c.findings, Finding{Pos: p, Msg: msg})
	}
}
