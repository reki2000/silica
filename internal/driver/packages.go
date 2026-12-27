package driver

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"silica/internal/ast"
	"silica/internal/hir"
	"silica/internal/parser"
	"silica/internal/span"
	"silica/internal/stdlib"
)

func parseFiles(paths []string, sm *span.SourceMap, diags *span.DiagBag) ([]*ast.File, error) {
	asts := make([]*ast.File, 0, len(paths))
	for _, fp := range paths {
		srcBytes, err := os.ReadFile(fp)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", fp, err)
		}
		src := string(srcBytes)
		asts = append(asts, parser.Parse(sm.AddFile(fp, src), src, diags))
	}
	return asts, nil
}

// packageLoader reads the packages that others import. `import a.b` is the directory a/b of root.
type packageLoader struct {
	root    string
	mainDir string // empty when a single file is compiled
	sm      *span.SourceMap
	diags   *span.DiagBag
	byPath  map[string]*hir.Package // nil while the imports of the package are read
	aliases map[string]string       // alias to path
	order   []*hir.Package
}

// loadPackages returns the packages that a program needs, each after those that it imports. The
// last one is the program itself.
func loadPackages(files []*ast.File, root, mainDir string, sm *span.SourceMap, diags *span.DiagBag) ([]*hir.Package, error) {
	l := &packageLoader{root: root, mainDir: mainDir, sm: sm, diags: diags, byPath: map[string]*hir.Package{}, aliases: map[string]string{}}
	main := &hir.Package{Files: files}
	if err := l.imports(main); err != nil {
		return nil, err
	}
	return append(l.order, main), nil
}

func (l *packageLoader) imports(p *hir.Package) error {
	p.Imports = make(map[string]*hir.Package)
	for _, f := range p.Files {
		for _, imp := range f.Imports {
			if len(imp.Path) == 0 {
				continue
			}
			path, alias := strings.Join(imp.Path, "."), imp.Path[len(imp.Path)-1]
			if other, ok := l.aliases[alias]; ok && other != path {
				l.diags.Errorf("E0201", imp.Span, fmt.Sprintf("the packages `%s` and `%s` have the same name", other, path))
				continue
			}
			l.aliases[alias] = path
			if _, _, _, ok := stdlib.Lookup(path); ok {
				continue
			}
			q, err := l.load(path, alias, imp)
			if err != nil {
				return err
			}
			if q != nil {
				p.Imports[alias] = q
			}
		}
	}
	return nil
}

func (l *packageLoader) load(path, alias string, imp ast.ImportDecl) (*hir.Package, error) {
	if q, seen := l.byPath[path]; seen {
		if q == nil {
			l.diags.Errorf("E0201", imp.Span, fmt.Sprintf("the package `%s` imports itself, directly or through another package", path))
		}
		return q, nil
	}
	dir := filepath.Join(append([]string{l.root}, imp.Path...)...)
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		l.diags.Errorf("E0201", imp.Span, fmt.Sprintf("cannot find the package `%s`: `%s` is not a directory", path, dir))
		return nil, nil
	}
	if l.mainDir != "" {
		if m, err := os.Stat(l.mainDir); err == nil && os.SameFile(m, info) {
			l.diags.Errorf("E0201", imp.Span, fmt.Sprintf("the package `%s` is the one that is compiled", path))
			return nil, nil
		}
	}
	paths, _, err := collectSLCFiles(dir)
	if err != nil {
		return nil, err
	}
	files, err := parseFiles(paths, l.sm, l.diags)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if f.Package != alias {
			l.diags.Errorf("E0201", f.PackageSpan, fmt.Sprintf("package name mismatch: expected `%s`, got `%s`", alias, f.Package))
		}
	}
	l.byPath[path] = nil
	q := &hir.Package{Alias: alias, Files: files}
	if err := l.imports(q); err != nil {
		return nil, err
	}
	l.byPath[path] = q
	l.order = append(l.order, q)
	return q, nil
}

// showPackageNames writes the linked names in a message as the source does.
func showPackageNames(pkgs []*hir.Package, d *span.Diagnostic) {
	for _, p := range pkgs {
		if p.Alias == "" {
			continue
		}
		show := func(s *string) { *s = strings.ReplaceAll(*s, p.Alias+"__", p.Alias+".") }
		show(&d.Message)
		show(&d.Help)
		for i := range d.Labels {
			show(&d.Labels[i].Message)
		}
		for i := range d.Notes {
			show(&d.Notes[i])
		}
	}
}
