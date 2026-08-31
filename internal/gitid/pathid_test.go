package gitid

import (
	"os"
	"path/filepath"
	"testing"
)

// A symlink and its target are ONE directory. A TEXT primary key on the path
// sees two different strings; (dev,ino) sees one inode. This is the whole point.
func TestIdentifyCollapsesSymlink(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real")
	link := filepath.Join(root, "link")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}

	d1, i1, _, err := Identify(real)
	if err != nil {
		t.Fatal(err)
	}
	d2, i2, _, err := Identify(link)
	if err != nil {
		t.Fatal(err)
	}

	if d1 != d2 || i1 != i2 {
		t.Fatalf("symlink not collapsed: (%d,%d) vs (%d,%d)", d1, i1, d2, i2)
	}
}

func TestIdentifyCollapsesDotDotAndTrailingSlash(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "a")
	os.Mkdir(sub, 0o755)

	_, i1, _, _ := Identify(sub)
	_, i2, _, _ := Identify(sub + "/")
	_, i3, _, _ := Identify(filepath.Join(root, "a", "..", "a"))
	if i1 != i2 || i1 != i3 {
		t.Fatalf("path variants not collapsed: %d %d %d", i1, i2, i3)
	}
}
