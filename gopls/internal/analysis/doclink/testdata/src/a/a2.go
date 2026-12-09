package a

import renamed "example.com/c"

var _ = renamed.C

// Links may use the name of an import of another file,
// a renaming import, or a full import path:
// [b.Func], [renamed.C], [example.com/c.C].
//
// [renamed.Missing] // want `doc link .renamed.Missing. refers to unknown symbol example.com/c.Missing`
//
// [example.com/c.Missing] // want `doc link .example.com/c.Missing. refers to unknown symbol example.com/c.Missing`
func OtherFile() {}
