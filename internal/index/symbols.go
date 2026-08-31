package index

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
)

// Symbol is one top-level declaration found in a file.
type Symbol struct {
	Kind string `json:"kind"` // func | type | class | const | interface | struct
	Name string `json:"name"`
	Line int    `json:"line"`
}

// symbolPattern pairs a regexp whose first capture group is the symbol's
// name with the Kind label to record when it matches.
type symbolPattern struct {
	re   *regexp.Regexp
	kind string
}

// Per-language patterns for TOP-LEVEL (unindented) declarations only --
// applied line-by-line, anchored at the start of the line, so a method
// inside a class/struct or a nested closure is deliberately NOT captured.
// This is intentionally a cheap regexp pass, not a real parser (spec §11:
// deterministic-first; a tree-sitter dependency is not justified for
// Phase 1's exit criteria -- swapping one in later changes neither the
// repo_map schema nor Refresh's contract, only this file).
var patternsByExt = map[string][]symbolPattern{
	".go": {
		{regexp.MustCompile(`^func\s+(?:\([^)]*\)\s+)?(\w+)`), "func"},
		{regexp.MustCompile(`^type\s+(\w+)\s+struct\b`), "struct"},
		{regexp.MustCompile(`^type\s+(\w+)\s+interface\b`), "interface"},
		{regexp.MustCompile(`^type\s+(\w+)\s`), "type"},
	},
	".js":  jsPatterns,
	".jsx": jsPatterns,
	".ts":  jsPatterns,
	".tsx": jsPatterns,
	".php": {
		{regexp.MustCompile(`^(?:final\s+|abstract\s+)?class\s+(\w+)`), "class"},
		{regexp.MustCompile(`^interface\s+(\w+)`), "interface"},
		{regexp.MustCompile(`^(?:public\s+|private\s+|protected\s+|static\s+)*function\s+(\w+)`), "func"},
	},
	".py": {
		{regexp.MustCompile(`^def\s+(\w+)`), "func"},
		{regexp.MustCompile(`^class\s+(\w+)`), "class"},
	},
	".dart": {
		{regexp.MustCompile(`^class\s+(\w+)`), "class"},
		{regexp.MustCompile(`^(?:Future<\S+>|void|[A-Z]\w*)\s+(\w+)\s*\(`), "func"},
	},
}

var jsPatterns = []symbolPattern{
	{regexp.MustCompile(`^(?:export\s+)?(?:default\s+)?function\s*\*?\s+(\w+)`), "func"},
	{regexp.MustCompile(`^(?:export\s+)?(?:default\s+)?class\s+(\w+)`), "class"},
	{regexp.MustCompile(`^export\s+(?:const|let|var)\s+(\w+)`), "const"},
	{regexp.MustCompile(`^(?:export\s+)?interface\s+(\w+)`), "interface"},
}

// symbolsFor returns a JSON array of the top-level symbols found in
// content, chosen by path's extension. An unrecognized extension (or a
// file with no matches) returns "[]", not an error -- most of a repo's
// tree (config, assets, lockfiles) has no symbols and that is a normal,
// successful result, not a failure.
func symbolsFor(path string, content []byte) string {
	patterns, ok := patternsByExt[strings.ToLower(filepath.Ext(path))]
	if !ok {
		return "[]"
	}

	var symbols []Symbol
	for lineNo, line := range strings.Split(string(content), "\n") {
		if line == "" || line[0] == ' ' || line[0] == '\t' {
			continue // blank or indented -- not a top-level declaration
		}
		for _, p := range patterns {
			if m := p.re.FindStringSubmatch(line); m != nil {
				symbols = append(symbols, Symbol{Kind: p.kind, Name: m[1], Line: lineNo + 1})
				break
			}
		}
	}

	b, err := json.Marshal(symbols)
	if err != nil {
		return "[]"
	}
	return string(b)
}
