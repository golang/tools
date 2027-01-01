// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package doclink

import (
	_ "embed"
	"fmt"
	"go/ast"
	"go/doc/comment"
	"go/token"
	"go/types"
	"iter"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/internal/analysis/analyzerutil"
)

//go:embed doc.go
var doc string

var Analyzer = &analysis.Analyzer{
	Name: "doclink",
	Doc:  analyzerutil.MustExtractDoc(doc, "doclink"),
	Run:  run,
	URL:  "https://pkg.go.dev/golang.org/x/tools/gopls/internal/analysis/doclink",
}

func run(pass *analysis.Pass) (any, error) {
	// Index the imports of all files by import path and by name.
	// As in go/doc, a name used by imports of
	// two different packages is ambiguous (nil).
	byPath := make(map[string]*types.Package)
	byName := make(map[string]*types.Package)
	for _, file := range pass.Files {
		for _, spec := range file.Imports {
			pkgname := pass.TypesInfo.PkgNameOf(spec)
			if pkgname == nil {
				continue
			}
			imported := pkgname.Imported()
			byPath[imported.Path()] = imported
			if name := pkgname.Name(); name != "_" && name != "." {
				if prev, ok := byName[name]; !ok {
					byName[name] = imported
				} else if prev != imported {
					byName[name] = nil // ambiguous
				}
			}
		}
	}

	parser := &comment.Parser{
		// LookupPackage resolves the package part of a doc link
		// in the same way as go/doc.
		LookupPackage: func(name string) (string, bool) {
			if pkg, ok := byName[name]; ok {
				if pkg == nil {
					return "", false // ambiguous
				}
				return pkg.Path(), true
			}
			if name == pass.Pkg.Name() {
				return "", true // the current package
			}
			return "", false
		},
		// LookupSym accepts every [Name] and [Recv.Name] as a doc
		// link (go/doc would treat unknown ones as plain text),
		// so that check can report the ones that do not resolve.
		LookupSym: func(recv, name string) bool { return true },
	}

	// check returns a description of the problem with the doc link,
	// or "" if the link resolves or cannot be checked.
	check := func(link *comment.DocLink) string {
		pkg := pass.Pkg
		if link.ImportPath != "" && link.ImportPath != pkg.Path() {
			pkg = byPath[link.ImportPath]
			if pkg == nil {
				return "" // a package we do not import; can't check
			}
		}
		if link.Name == "" {
			return "" // a link to a package
		}
		if pkg.Path() == "syscall" || strings.HasPrefix(pkg.Path(), "golang.org/x/sys/") {
			return "" // the symbol may exist on another platform
		}
		qual := qualifier(pass.Pkg, pkg)
		if link.Recv == "" {
			if pkg.Scope().Lookup(link.Name) == nil {
				return fmt.Sprintf("unknown symbol %s%s", qual, link.Name)
			}
			return ""
		}
		switch obj := pkg.Scope().Lookup(link.Recv).(type) {
		case nil:
			return fmt.Sprintf("unknown type %s%s", qual, link.Recv)
		case *types.TypeName:
			if m, _, _ := types.LookupFieldOrMethod(obj.Type(), true, pkg, link.Name); m == nil {
				return fmt.Sprintf("unknown field or method %s%s.%s", qual, link.Recv, link.Name)
			}
		default:
			return fmt.Sprintf("%s%s.%s, but %s is not a type", qual, link.Recv, link.Name, link.Recv)
		}
		return ""
	}

	for _, file := range pass.Files {
		// Skip test files: their doc comments are not part of the
		// package documentation, and the doc comment of an example
		// in an external test package refers to the package under
		// test, which this analyzer does not model.
		// Also skip generated files, which the user cannot fix.
		if strings.HasSuffix(pass.Fset.File(file.FileStart).Name(), "_test.go") || ast.IsGenerated(file) {
			continue
		}
		for _, cg := range docComments(file) {
			// The parser does not record the positions of doc links,
			// so find each broken link by searching for its text.
			// The search for a given text resumes after the
			// previous match, so repeated links are reported
			// at successive occurrences.
			resume := make(map[string]token.Pos)
			for link := range docLinks(parser.Parse(cg.Text())) {
				text := linkText(link)
				// Skip unqualified names such as [Name], and names
				// in all caps such as [FT.SEARCH]: most of them are
				// some other notation in brackets, not doc links.
				if !strings.Contains(text, ".") || text == strings.ToUpper(text) {
					continue
				}
				problem := check(link)
				if problem == "" {
					continue
				}
				text = "[" + text + "]"
				pos, end := findLink(cg, text, resume[text])
				if !pos.IsValid() {
					pos, end = cg.Pos(), cg.End() // can't happen
				}
				resume[text] = end
				pass.Report(analysis.Diagnostic{
					Pos:     pos,
					End:     end,
					Message: fmt.Sprintf("doc link %s refers to %s", text, problem),
				})
			}
		}
	}
	return nil, nil
}

// qualifier returns the prefix used to qualify the names of package
// pkg in messages about the current package.
func qualifier(current, pkg *types.Package) string {
	if pkg == current {
		return ""
	}
	return pkg.Path() + "."
}

// docComments returns the doc comments of the package clause and
// package-level declarations of the file, including those of struct
// fields and interface methods within declared types.
// These are the comments that go/doc renders.
func docComments(file *ast.File) []*ast.CommentGroup {
	var docs []*ast.CommentGroup
	add := func(cg *ast.CommentGroup) {
		if cg != nil {
			docs = append(docs, cg)
		}
	}
	add(file.Doc)
	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			add(decl.Doc)
		case *ast.GenDecl:
			add(decl.Doc)
			for _, spec := range decl.Specs {
				switch spec := spec.(type) {
				case *ast.ValueSpec:
					add(spec.Doc)
				case *ast.TypeSpec:
					add(spec.Doc)
					ast.Inspect(spec.Type, func(n ast.Node) bool {
						if field, ok := n.(*ast.Field); ok {
							add(field.Doc)
						}
						return true
					})
				}
			}
		}
	}
	return docs
}

// docLinks returns the doc links in the parsed doc comment.
func docLinks(doc *comment.Doc) iter.Seq[*comment.DocLink] {
	return func(yield func(*comment.DocLink) bool) {
		var texts func([]comment.Text) bool
		texts = func(list []comment.Text) bool {
			for _, t := range list {
				if link, ok := t.(*comment.DocLink); ok && !yield(link) {
					return false
				}
			}
			return true
		}
		var blocks func([]comment.Block) bool
		blocks = func(list []comment.Block) bool {
			for _, b := range list {
				switch b := b.(type) {
				case *comment.Heading:
					if !texts(b.Text) {
						return false
					}
				case *comment.Paragraph:
					if !texts(b.Text) {
						return false
					}
				case *comment.List:
					for _, item := range b.Items {
						if !blocks(item.Content) {
							return false
						}
					}
				}
			}
			return true
		}
		blocks(doc.Content)
	}
}

// linkText returns the text of a doc link, without brackets,
// as it appears in the comment.
func linkText(link *comment.DocLink) string {
	var buf strings.Builder
	var add func([]comment.Text)
	add = func(list []comment.Text) {
		for _, t := range list {
			switch t := t.(type) {
			case comment.Plain:
				buf.WriteString(string(t))
			case comment.Italic:
				buf.WriteString(string(t))
			}
		}
	}
	add(link.Text)
	return buf.String()
}

// findLink returns the position of the first occurrence of text
// (a doc link such as "[fmt.Println]") in the comment group at or
// after pos that is, like a doc link, preceded and followed by
// punctuation, a space, a tab, or a line boundary.
// It returns token.NoPos if there is no such occurrence.
func findLink(cg *ast.CommentGroup, text string, pos token.Pos) (start, end token.Pos) {
	for _, c := range cg.List {
		if c.End() <= pos {
			continue
		}
		offset := 0
		if pos > c.Pos() {
			offset = int(pos - c.Pos())
		}
		for {
			i := strings.Index(c.Text[offset:], text)
			if i < 0 {
				break
			}
			i += offset
			j := i + len(text)
			if isDelim(c.Text[:i], true) && isDelim(c.Text[j:], false) {
				return c.Pos() + token.Pos(i), c.Pos() + token.Pos(j)
			}
			offset = i + 1
		}
	}
	return token.NoPos, token.NoPos
}

// isDelim reports whether the text before (or after) a doc link
// permits the link, following go/doc/comment: the adjacent rune must
// be punctuation, a space, a tab, or a newline, or there must be none.
func isDelim(s string, before bool) bool {
	if s == "" {
		return true
	}
	var r rune
	if before {
		r, _ = utf8.DecodeLastRuneInString(s)
	} else {
		r, _ = utf8.DecodeRuneInString(s)
	}
	return unicode.IsPunct(r) || r == ' ' || r == '\t' || r == '\n'
}
