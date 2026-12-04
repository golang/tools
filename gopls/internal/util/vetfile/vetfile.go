// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package vetfile defines the syntax of go.vet files, whose
// directives enable analyzers in go test (GOEXPERIMENT=vetfiles), and
// the directory structure that determines the packages to which they
// apply.
//
// Copied from cmd/go/internal/vetfile (CL 866033, commit 146327d7b3) with local
// replacements for cmd/go/internal/{cfg,search,str} and Read omitted.
//
// TODO(hxjiang): use metadata.PackagePath for package paths once upstream
// changes are merged.
package vetfile

import (
	"errors"
	"fmt"
	"go/token"
	"iter"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
)

// Name is the base name of all go.vet files, which hold the analysis
// declarations of its directory (which need not contain a Go package).
const Name = "go.vet"

// A File is the parsed form of a go.vet file.
type File struct {
	Filename string  // name of the file, for display
	Decls    []*Decl // declarations, in order
}

// A Decl is a declaration in a go.vet file such as:
//
//	enable ./... example.com/db/check.Query
//
// Each declaration is of the form:
//
//	VERB SCOPE REF
//
// where:
//
//   - VERB is "enable" or "disable";
//   - SCOPE is ".", "./...", or "importers" (not for disable), or
//     "global" (not for disable, and only in GOROOT/src/go.vet); and
//   - REF is "pkg.Var", "pkg.Var[*]", or "pkg.Var[A,B,...]".
//
// A disable declaration may instead name analyzers by their
// Analyzer.Name, as a quoted string (e.g. `disable . "printf"`);
// since names are not unique, this disables every analyzer of that
// name. (An unquoted operand is always a reference, so a reference
// that lacks its package path is an error, not a disable by name.)
//
// Declarations may also be grouped in blocks, as in go.mod:
//
//	enable (
//		./...     example.com/check.Housekeeping
//		importers example.com/check.Query
//	)
type Decl struct {
	Enable  bool     // enable or disable
	Scope   string   // ".", "./...", "importers", or "global"
	Var     Var      // the referenced variable
	Members []string // nil for an analyzer (pkg.Var); ["*"] or names for a suite (pkg.Var[...])
	Name    string   // for a disable by name: the Analyzer.Name (Var and Members are empty)

	File   *File            // the declaring file, or nil for a synthesized declaration (e.g. from the -vet flag)
	Pos    modfile.Position // position of the declaration's first token, within File
	Syntax *modfile.Line
}

// Filename returns the name of the declaring file, or "" for a
// synthesized declaration.
func (decl *Decl) Filename() string {
	if decl.File == nil {
		return ""
	}
	return decl.File.Filename
}

// Position returns the position of the declaration as "file:line:col",
// or "" for a synthesized declaration.
func (decl *Decl) Position() string {
	return formatPos(decl.File, decl.Pos)
}

// Verb returns "enable" or "disable".
func (decl *Decl) Verb() string {
	if decl.Enable {
		return "enable"
	}
	return "disable"
}

// Ref returns the reference as written, e.g. "pkgpath.Var[A,B]", or
// the quoted analyzer name of a disable by name.
func (decl *Decl) Ref() string {
	if decl.Name != "" {
		return strconv.Quote(decl.Name)
	}
	ref := decl.Var.String()
	if decl.Members != nil {
		ref += "[" + strings.Join(decl.Members, ",") + "]"
	}
	return ref
}

func (decl *Decl) String() string {
	return decl.Verb() + " " + decl.Scope + " " + decl.Ref()
}

// A Var identifies an exported analyzer or suite variable,
// pkgpath.Name, referenced by a declaration.
type Var struct {
	PkgPath string
	Name    string
}

func (v Var) String() string { return v.PkgPath + "." + v.Name }

// formatPos formats a position within a file as "file:line:col", or
// "file" if pos is zero, or "" if file is nil. The column is in runes,
// as in go.mod errors.
func formatPos(file *File, pos modfile.Position) string {
	switch {
	case file == nil:
		return ""
	case pos.Line == 0:
		return file.Filename
	case pos.LineRune == 0:
		return fmt.Sprintf("%s:%d", file.Filename, pos.Line)
	default:
		return fmt.Sprintf("%s:%d:%d", file.Filename, pos.Line, pos.LineRune)
	}
}

func addError(errs *modfile.ErrorList, filename string, pos modfile.Position, err error) {
	*errs = append(*errs, modfile.Error{Filename: filename, Pos: pos, Err: err})
}

// Parse parses a go.vet file.
//
// Lexical structure follows go.mod files. Spaces are not significant:
// "pkg.Var [A, B] " equals "pkg.Var[A,B]". See [Decl] for declaration
// syntax.
//
// As with [modfile.Parse], any error is fatal: if the file is not
// valid, Parse returns no File, and an error, a [modfile.ErrorList],
// that reports every problem found.
//
// TODO(adonovan): move to golang.org/x/mod/modfile.ParseVet.
// Also, improve fidelity of start/end x line/column reporting.
func Parse(filename string, data []byte) (*File, error) {
	file, errs := parse(filename, data)
	if len(errs) > 0 {
		return nil, errs
	}
	return file, nil
}

// parse is like [Parse] but returns, in addition to the errors, a
// File holding the well-formed declarations.
// If the go.mod parser rejects the file, the File has no
// declarations.
func parse(filename string, data []byte) (*File, modfile.ErrorList) {
	var (
		file = &File{Filename: filename}
		errs modfile.ErrorList
	)

	f, err := modfile.ParseLax(filename, data, nil)
	if err != nil {
		if list, ok := errors.AsType[modfile.ErrorList](err); ok {
			return file, list
		}
		addError(&errs, filename, modfile.Position{}, err) // whole file
		return file, errs
	}

	parseLine := func(verb string, line *modfile.Line, args []string) {
		d, err := parseDecl(verb, args)
		if err != nil {
			addError(&errs, filename, line.Start, err)
			return
		}
		d.File = file
		d.Pos = line.Start
		d.Syntax = line
		file.Decls = append(file.Decls, d)
	}
	for _, stmt := range f.Syntax.Stmt {
		switch x := stmt.(type) {
		case *modfile.Line:
			parseLine(x.Token[0], x, x.Token[1:])
		case *modfile.LineBlock: // e.g. "enable ( ... )"
			if len(x.Token) > 1 || !isVerb(x.Token[0]) {
				addError(&errs, filename, x.Start, fmt.Errorf("unknown block type: %s", x.Token[0]))
				continue
			}
			for _, line := range x.Line {
				parseLine(x.Token[0], line, line.Token)
			}
		}
	}
	return file, errs
}

func isVerb(verb string) bool { return verb == "enable" || verb == "disable" }

// parseDecl parses a declaration with the specified verb and
// operands (tokens). The result has no file or position.
func parseDecl(verb string, args []string) (*Decl, error) {
	if !isVerb(verb) {
		return nil, fmt.Errorf("unknown directive: %s (want enable or disable)", verb)
	}
	// A reference is a name, optionally followed by a bracketed
	// member list, which the lexer splits into tokens.
	if len(args) < 2 {
		return nil, fmt.Errorf("malformed %s declaration: want scope and reference (e.g. %q)", verb, verb+" . example.com/check.Analyzer")
	}
	if len(args) > 2 && args[2] != "[" {
		return nil, fmt.Errorf("malformed %s declaration: extra operand %q (want scope and reference)", verb, args[2])
	}

	d := &Decl{Enable: verb == "enable", Scope: args[0]}
	switch d.Scope {
	case ".", "./...":
	case "importers", "global":
		if !d.Enable {
			return nil, fmt.Errorf("disable does not accept scope %q (want . or ./...)", d.Scope)
		}
	default:
		if !d.Enable {
			return nil, fmt.Errorf("invalid scope %q in disable declaration (want . or ./...)", d.Scope)
		}
		return nil, fmt.Errorf("invalid scope %q in enable declaration (want ., ./..., or importers)", d.Scope)
	}

	// TODO(adonovan): parse the member list from the tokens
	// directly (name, "[", A, ",", B, "]") instead of joining them
	// and splitting the result again.
	ref := strings.Join(args[1:], "")

	// A quoted string is an Analyzer.Name, permitted only in
	// disable declarations.
	if ref != "" && (ref[0] == '"' || ref[0] == '`') {
		if d.Enable {
			return nil, fmt.Errorf("invalid reference %s: enable requires a qualified name pkgpath.Var (analyzer names may be used only in disable)", ref)
		}
		name, err := strconv.Unquote(ref)
		if err != nil {
			return nil, fmt.Errorf("invalid analyzer name %s: want a quoted identifier", ref)
		}
		if !token.IsIdentifier(name) {
			return nil, fmt.Errorf("invalid analyzer name %s: not an identifier", ref)
		}
		d.Name = name
		return d, nil
	}

	// suite? e.g. pkg.Var[x,y,z]
	name, list, ok := strings.Cut(ref, "[")
	if ok {
		list, ok = strings.CutSuffix(list, "]")
		if !ok {
			return nil, fmt.Errorf("invalid reference %q: missing ']'", ref)
		}
		if list == "*" {
			d.Members = []string{"*"}
		} else {
			d.Members = strings.Split(list, ",")
			seen := make(map[string]bool)
			for _, m := range d.Members {
				if m == "" {
					return nil, fmt.Errorf("invalid reference %q: empty member name", ref)
				}
				if !token.IsIdentifier(m) {
					return nil, fmt.Errorf("invalid reference %q: invalid member name %q", ref, m)
				}
				if seen[m] {
					return nil, fmt.Errorf("invalid reference %q: duplicate member name %q", ref, m)
				}
				seen[m] = true
			}
		}
	}
	d.Var.PkgPath, d.Var.Name, ok = cutLast(name, ".")
	if !ok {
		if !d.Enable && token.IsIdentifier(ref) {
			// Perhaps a name was intended.
			return nil, fmt.Errorf("invalid reference %q: want qualified name pkgpath.Var (to disable analyzers by name, quote it: %q)", ref, ref)
		}
		return nil, fmt.Errorf("invalid reference %q: want qualified name pkgpath.Var", ref)
	}
	if d.Var.PkgPath == "" {
		return nil, fmt.Errorf("invalid reference %q: empty package path", ref)
	}
	if err := module.CheckImportPath(d.Var.PkgPath); err != nil {
		return nil, fmt.Errorf("invalid reference %q: %v", ref, err)
	}
	if !token.IsIdentifier(d.Var.Name) || !token.IsExported(d.Var.Name) {
		return nil, fmt.Errorf("invalid reference %q: %q is not an exported identifier", ref, d.Var.Name)
	}
	return d, nil
}

// EnclosingDirs returns the sequence of (dir, import path) pairs for
// successively enclosing directories, starting with (pkgdir, pkgPath),
// that may hold a go.vet file whose "." or "./..." declarations could
// apply to the specified package. (A "." declaration applies only in
// pkgdir itself.)
//
// The sequence ends at the root of the package's module, whose path is
// modPath; for a package in GOROOT, the root is GOROOT/src/cmd (path
// "cmd") or GOROOT/src (path ""). It ends early at a directory that
// ./... would not cross: a vendor or testdata directory, or one whose
// name begins with "." or "_". It is empty for a package in no module.
//
// For example, for package example.com/m/a/b in directory /home/u/m/a/b
// of module example.com/m, the sequence is:
//
//	/home/u/m/a/b  example.com/m/a/b
//	/home/u/m/a    example.com/m/a
//	/home/u/m      example.com/m
//
// Had a been named testdata, the sequence would end at /home/u/m/a.
func EnclosingDirs(pkgdir, pkgPath, modPath, gorootSrc string) iter.Seq2[string, string] {
	return func(yield func(dir, path string) bool) {
		pkgdir := filepath.Clean(pkgdir)
		root, ok := treeRoot(pkgdir, pkgPath, modPath, gorootSrc)
		if !ok {
			return
		}
		// Walk up the directory tree and the import path together.
		dir, path := pkgdir, pkgPath
		for yield(dir, path) && path != root && descends(filepath.Base(dir)) {
			dir, path = filepath.Dir(dir), parentPath(path)
		}
	}
}

// treeRoot returns the import path of the root of the tree of the
// package in pkgdir, whose import path is pkgPath, and whose module
// path is modPath. It returns false if the package is in no tree.
func treeRoot(pkgdir, pkgPath, modPath, gorootSrc string) (root string, ok bool) {
	std := InStd(pkgdir, pkgPath, gorootSrc)
	switch {
	case std && hasPathPrefix(pkgPath, "cmd"):
		root = "cmd" // GOROOT/src/cmd
	case std:
		root = "" // GOROOT/src
	case modPath != "":
		root = modPath
	default:
		return "", false // not in a module
	}
	return root, hasPathPrefix(pkgPath, root)
}

// InStd reports whether the package in pkgdir, whose import path is
// pkgPath, belongs to the standard library (std or cmd): its path is
// that of a standard package and it is in GOROOT/src. (The module
// loader's test, loadPkg.inStd, is the same.) So a main module whose
// path happens to lack a dot does not belong to it; nor, when cmd is
// the main module, do the packages vendored into GOROOT/src/cmd/vendor,
// whose paths are then those of their modules.
//
// This is a property of a package, and so of its tree: the go.vet
// files of a package's directory and its ancestors (see
// [EnclosingDirs]) belong to the standard library if the package does.
func InStd(pkgdir, pkgPath, gorootSrc string) bool {
	return gorootSrc != "" &&
		isStandardImportPath(pkgPath) &&
		hasFilePathPrefix(filepath.Clean(pkgdir), filepath.Clean(gorootSrc))
}

// descends reports whether the ./... pattern descends into a
// directory of the specified name.
func descends(name string) bool {
	return name != "vendor" && name != "testdata" && name[0] != '.' && name[0] != '_'
}

// parentPath returns the import path of the parent of the directory
// whose import path is path. The parent of a top-level directory of
// std (e.g. "fmt") is GOROOT/src, whose import path is "".
func parentPath(path string) string {
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		return path[:i]
	}
	return ""
}

// Visible reports whether the package whose import path is
// pkgPath is visible, by the rule for internal packages, from the
// directory whose import path is from. fromStd reports whether that
// directory belongs to the standard library (see [InStd]), whose
// top-level internal packages are visible throughout the standard
// library.
//
// A reference in a go.vet file must be visible from the file's
// directory. (An "importers" declaration applies to every importer,
// even one from which its analyzer is not visible; such an importer
// can disable the analyzer by name.)
//
// (The logic is that of load.disallowInternal, which applies to
// imports, specialized to import paths.)
//
// TODO(adonovan): move load.findInternal into this package (or str)
// so that disallowInternal and Visible share it.
func Visible(from string, fromStd bool, pkgPath string) bool {
	// The final "internal" element governs.
	parent, _, ok := cutLast("/"+pkgPath+"/", "/internal/")
	switch {
	case !ok:
		return true // not internal
	case parent == "":
		return fromStd // top-level internal package of std
	default:
		return hasPathPrefix(from, parent[len("/"):])
	}
}

// cutLast slices s around the last instance of sep, returning the text
// before and after sep. The found result reports whether sep appears
// in s. If sep does not appear in s, cutLast returns s, "", false.
//
// TODO(adonovan): use strings.CutLast once the bootstrap toolchain is
// go1.27 or later.
func cutLast(s, sep string) (before, after string, found bool) {
	if i := strings.LastIndex(s, sep); i >= 0 {
		return s[:i], s[i+len(sep):], true
	}
	return s, "", false
}

// isStandardImportPath reports whether $GOROOT/src/path should be considered
// part of the standard distribution.
// Copied from cmd/go/internal/search.IsStandardImportPath.
func isStandardImportPath(path string) bool {
	i := strings.Index(path, "/")
	if i < 0 {
		i = len(path)
	}
	elem := path[:i]
	return !strings.Contains(elem, ".")
}

// hasPathPrefix reports whether the slash-separated path s
// begins with the elements in prefix.
// Copied from cmd/go/internal/str.HasPathPrefix.
func hasPathPrefix(s, prefix string) bool {
	if len(s) == len(prefix) {
		return s == prefix
	}
	if prefix == "" {
		return true
	}
	if len(s) > len(prefix) {
		if prefix[len(prefix)-1] == '/' || s[len(prefix)] == '/' {
			return s[:len(prefix)] == prefix
		}
	}
	return false
}

// hasFilePathPrefix reports whether the filesystem path s
// begins with the elements in prefix.
// Copied from cmd/go/internal/str.HasFilePathPrefix.
func hasFilePathPrefix(s, prefix string) bool {
	sv := filepath.VolumeName(s)
	pv := filepath.VolumeName(prefix)

	s = s[len(sv):]
	prefix = prefix[len(pv):]

	if sv != pv {
		sv = strings.ToUpper(sv)
		pv = strings.ToUpper(pv)
	}

	switch {
	default:
		return false
	case sv != pv:
		return false
	case len(s) == len(prefix):
		return s == prefix
	case prefix == "":
		return true
	case len(s) > len(prefix):
		if prefix[len(prefix)-1] == filepath.Separator {
			return strings.HasPrefix(s, prefix)
		}
		return s[len(prefix)] == filepath.Separator && s[:len(prefix)] == prefix
	}
}
