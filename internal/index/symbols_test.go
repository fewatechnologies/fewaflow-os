package index

import (
	"encoding/json"
	"testing"
)

func namesOf(t *testing.T, symbolsJSON string) []string {
	t.Helper()
	var syms []Symbol
	if err := json.Unmarshal([]byte(symbolsJSON), &syms); err != nil {
		t.Fatalf("invalid symbols JSON %q: %v", symbolsJSON, err)
	}
	var names []string
	for _, s := range syms {
		names = append(names, s.Name)
	}
	return names
}

func TestSymbolsForGo(t *testing.T) {
	src := "package main\n\nfunc Exported() {}\n\ntype Widget struct {\n\tName string\n}\n\nfunc (w *Widget) Method() {}\n"
	got := namesOf(t, symbolsFor("main.go", []byte(src)))
	want := map[string]bool{"Exported": true, "Widget": true, "Method": true}
	if len(got) != len(want) {
		t.Fatalf("symbols = %v, want 3 top-level names", got)
	}
	for _, n := range got {
		if !want[n] {
			t.Fatalf("unexpected symbol %q", n)
		}
	}
}

func TestSymbolsForGoSkipsIndentedLines(t *testing.T) {
	src := "package main\n\nfunc Outer() {\n\tfunc() { /* not top-level */ }()\n}\n"
	got := namesOf(t, symbolsFor("main.go", []byte(src)))
	if len(got) != 1 || got[0] != "Outer" {
		t.Fatalf("symbols = %v, want only [Outer]", got)
	}
}

func TestSymbolsForUnknownExtensionIsEmpty(t *testing.T) {
	got := symbolsFor("data.json", []byte(`{"a":1}`))
	if got != "[]" {
		t.Fatalf("symbolsFor on an unknown extension = %q, want []", got)
	}
}

func TestSymbolsForPython(t *testing.T) {
	src := "class Widget:\n    def method(self):\n        pass\n\ndef helper():\n    pass\n"
	got := namesOf(t, symbolsFor("widget.py", []byte(src)))
	want := map[string]bool{"Widget": true, "helper": true}
	if len(got) != 2 {
		t.Fatalf("symbols = %v, want 2 top-level names", got)
	}
	for _, n := range got {
		if !want[n] {
			t.Fatalf("unexpected symbol %q", n)
		}
	}
}

func TestSymbolsForJS(t *testing.T) {
	src := "export function build() {}\nexport class Store {}\nexport const VERSION = 1\n"
	got := namesOf(t, symbolsFor("app.ts", []byte(src)))
	want := map[string]bool{"build": true, "Store": true, "VERSION": true}
	if len(got) != 3 {
		t.Fatalf("symbols = %v, want 3 top-level names", got)
	}
	for _, n := range got {
		if !want[n] {
			t.Fatalf("unexpected symbol %q", n)
		}
	}
}
