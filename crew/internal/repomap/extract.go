package repomap

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"regexp"
	"strings"
)

func langOf(p string) string {
	switch strings.ToLower(path.Ext(p)) {
	case ".go":
		return "go"
	case ".sh", ".bash":
		return "sh"
	case ".nix":
		return "nix"
	case ".py":
		return "py"
	case ".ts", ".tsx", ".js", ".jsx", ".mjs":
		return "ts"
	case ".md":
		return "md"
	}
	return ""
}

// goDefs lists top-level declarations with go/parser; a file that does not
// parse at all yields none.
func goDefs(src []byte) []def {
	fset := token.NewFileSet()
	// A partial AST still lists what parsed, so the error is not fatal.
	f, _ := parser.ParseFile(fset, "", src, parser.SkipObjectResolution)
	if f == nil {
		return nil
	}
	var out []def
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if !d.Name.IsExported() {
				continue
			}
			sig := "func "
			if d.Recv != nil && len(d.Recv.List) == 1 {
				sig += "(" + exprStr(src, fset, d.Recv.List[0].Type) + ") "
			}
			out = append(out, def{d.Name.Name, sig + d.Name.Name + "()"})
		case *ast.GenDecl:
			for _, sp := range d.Specs {
				switch sp := sp.(type) {
				case *ast.TypeSpec:
					kind := "type"
					switch sp.Type.(type) {
					case *ast.StructType:
						kind = "struct"
					case *ast.InterfaceType:
						kind = "interface"
					}
					if sp.Name.IsExported() {
						out = append(out, def{sp.Name.Name, kind + " " + sp.Name.Name})
					}
				case *ast.ValueSpec:
					for _, n := range sp.Names {
						if n.IsExported() {
							out = append(out, def{n.Name, d.Tok.String() + " " + n.Name})
						}
					}
				}
			}
		}
	}
	return out
}

func exprStr(src []byte, fset *token.FileSet, e ast.Expr) string {
	s, t := fset.Position(e.Pos()).Offset, fset.Position(e.End()).Offset
	if s < 0 || t > len(src) || s >= t {
		return ""
	}
	return string(src[s:t])
}

type pattern struct {
	re   *regexp.Regexp
	kind string
}

var langPatterns = map[string][]pattern{
	"sh": {
		{regexp.MustCompile(`^(?:function\s+)?([A-Za-z_][A-Za-z0-9_-]*)\s*\(\)`), "fn"},
		{regexp.MustCompile(`^function\s+([A-Za-z_][A-Za-z0-9_-]*)`), "fn"},
	},
	"py": {
		{regexp.MustCompile(`^(?:async\s+)?def\s+([A-Za-z_][A-Za-z0-9_]*)`), "def"},
		{regexp.MustCompile(`^class\s+([A-Za-z_][A-Za-z0-9_]*)`), "class"},
	},
	"ts": {
		{regexp.MustCompile(`^(?:export\s+)?(?:default\s+)?(?:async\s+)?function\s*\*?\s*([A-Za-z_$][A-Za-z0-9_$]*)`), "function"},
		{regexp.MustCompile(`^(?:export\s+)?(?:default\s+)?(?:abstract\s+)?class\s+([A-Za-z_$][A-Za-z0-9_$]*)`), "class"},
		{regexp.MustCompile(`^(?:export\s+)?(?:interface|type|enum)\s+([A-Za-z_$][A-Za-z0-9_$]*)`), "type"},
		{regexp.MustCompile(`^export\s+(?:const|let|var)\s+([A-Za-z_$][A-Za-z0-9_$]*)`), "const"},
	},
	// Nix: attribute bindings at zero to two spaces of indent.
	"nix": {
		{regexp.MustCompile(`^ {0,2}([A-Za-z_][A-Za-z0-9_'-]*)\s*=\s`), "attr"},
	},
	"md": {
		{regexp.MustCompile(`^#{1,3}\s+(.+?)\s*#*$`), "#"},
	},
}

// regexDefs lists definitions by line-anchored patterns; Markdown headings
// inside code fences are skipped.
func regexDefs(lang, src string) []def {
	pats := langPatterns[lang]
	var out []def
	fenced := false
	for line := range strings.SplitSeq(src, "\n") {
		if lang == "md" && strings.HasPrefix(line, "```") {
			fenced = !fenced
			continue
		}
		if fenced {
			continue
		}
		for _, p := range pats {
			m := p.re.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			if lang == "md" {
				out = append(out, def{"", "# " + truncate(m[1], 80)})
			} else {
				name := m[1]
				if lang == "nix" {
					name = "" // attribute names are too generic to link files
				}
				out = append(out, def{name, p.kind + " " + m[1]})
			}
			break
		}
	}
	return out
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
