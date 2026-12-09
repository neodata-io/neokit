package neokit_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// docs is every page that names neokit symbols. docs/using-neokit.md is what
// a consuming service's agent reads, so a stale name there is copied into code.
var docs = []string{"README.md", "CLAUDE.md", "docs/architecture.md", "docs/using-neokit.md"}

// Only the name after the package is checked: in `app.HTTP.Test` the last
// part is Fiber's, not ours.
var symbolRef = regexp.MustCompile(`\b([a-z]+)\.([A-Z]\w*)`)

func TestDocsNameOnlySymbolsThatExist(t *testing.T) {
	exported, _ := neokitNames(t)
	for _, doc := range docs {
		text, err := os.ReadFile(doc)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(text), "\n") {
			for _, m := range symbolRef.FindAllStringSubmatch(line, -1) {
				names, ok := exported[m[1]]
				if !ok {
					continue // not a neokit package: fiber.Ctx, time.Now
				}
				if !names[m[2]] {
					t.Errorf("%s:%d: %s is not a name neokit declares", doc, i+1, m[0])
				}
			}
		}
	}
}

// exempt lists exported names that need no row in the guide: a service would
// not hand-roll them, or another row already leads there.
const exemptFile = "testdata/guide-exempt.txt"

// Each new exported name fails here until someone decides whether a service
// would otherwise hand-roll it. That decision is what keeps the guide current.
func TestEveryExportedNameIsInTheGuideOrExempt(t *testing.T) {
	_, topLevel := neokitNames(t)
	guide, err := os.ReadFile("docs/using-neokit.md")
	if err != nil {
		t.Fatal(err)
	}
	inGuide := map[string]bool{}
	for _, m := range symbolRef.FindAllStringSubmatch(string(guide), -1) {
		inGuide[m[0]] = true
	}
	exempt := map[string]bool{}
	text, err := os.ReadFile(exemptFile)
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(text)) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			exempt[line] = true
		}
	}

	for _, name := range slices.Sorted(maps.Keys(topLevel)) {
		if !inGuide[name] && !exempt[name] {
			t.Errorf("%s is in neither docs/using-neokit.md nor %s. If a service would otherwise "+
				"hand-roll what it does, add a row to the guide's table; if not, add it to %s.", name, exemptFile, exemptFile)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(exempt)) {
		switch {
		case !topLevel[name]:
			t.Errorf("%s: %s is no longer exported; remove the line", exemptFile, name)
		case inGuide[name]:
			t.Errorf("%s: %s is in the guide now; remove the line", exemptFile, name)
		}
	}
}

// neokitNames parses every neokit package. all maps a package name to every
// name it declares, fields and methods included, since docs say `app.HTTP` for
// a field of App. topLevel holds the exported package-level names as "pkg.Name".
func neokitNames(t *testing.T) (all map[string]map[string]bool, topLevel map[string]bool) {
	t.Helper()
	all, topLevel = map[string]map[string]bool{}, map[string]bool{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && slices.Contains([]string{"examples", "testdata", ".git"}, d.Name()) {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		pkg := f.Name.Name
		names := all[pkg]
		if names == nil {
			names = map[string]bool{}
			all[pkg] = names
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				names[n.Name.Name] = true
			case *ast.TypeSpec:
				names[n.Name.Name] = true
			case *ast.ValueSpec:
				for _, id := range n.Names {
					names[id.Name] = true
				}
			case *ast.Field:
				for _, id := range n.Names {
					names[id.Name] = true
				}
			}
			return true
		})
		for _, decl := range f.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if decl.Recv == nil && decl.Name.IsExported() {
					topLevel[pkg+"."+decl.Name.Name] = true
				}
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					switch spec := spec.(type) {
					case *ast.TypeSpec:
						if spec.Name.IsExported() {
							topLevel[pkg+"."+spec.Name.Name] = true
						}
					case *ast.ValueSpec:
						for _, id := range spec.Names {
							if id.IsExported() {
								topLevel[pkg+"."+id.Name] = true
							}
						}
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return all, topLevel
}
