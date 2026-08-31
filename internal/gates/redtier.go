package gates

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// RedSet is the set of paths a deploy needs an explicit owner decision for
// (spec §8.2). It combines a static base list (the paths the spec calls out
// by name) with sources DERIVED from the deploy pipeline itself, via
// parseDeployScript -- so a script added to the pipeline next month is
// caught without anyone remembering to hand-edit a list.
type RedSet struct {
	prefixes []string // repo-root-relative directory prefixes, e.g. "auth/"
	extra    []string // derived from the deploy script; same prefix semantics
}

// redPrefixes are the static RED directories from spec §8.2. Kept as
// directory PREFIXES (any path under them is RED), not single files, because
// the harm is asymmetric: a RED false negative ships an unreviewed migration
// to prod; a RED false positive only pauses for an owner decision that was
// advisory anyway (spec §0). Lean inclusive.
var redPrefixes = []string{
	"database/migrations/",
	"database/seeders/",
	"auth/",
	"Policies/",
	"billing/",
	"payments/",
	"deploy/",
	"docker/",
	".github/workflows/",
}

// RedPaths builds the RED matcher for one deploy. extra is normally the
// output of parseDeployScript -- additional sources the pipeline actually
// executes, beyond the static list above.
func RedPaths(extra []string) RedSet {
	return RedSet{prefixes: redPrefixes, extra: extra}
}

// Match reports whether path is RED-tier. Same inclusive bias as above: a
// Dockerfile anywhere (not only at the repo root, where the pre-mortem found
// the gap) and a lockfile anywhere are treated as RED, because a missed RED
// classification is the one that is not recoverable by redeploy.
func (rs RedSet) Match(path string) bool {
	p := strings.TrimPrefix(filepath.ToSlash(path), "./")
	base := filepath.Base(p)

	if strings.HasPrefix(base, ".env") {
		return true
	}
	switch base {
	case "composer.lock", "package-lock.json", "pubspec.lock", "Dockerfile":
		return true
	}
	if strings.HasPrefix(base, "Dockerfile.") {
		return true
	}
	if p == "config/database.php" || (filepath.Base(filepath.Dir(p)) == "config" && base == "database.php") {
		return true
	}
	if matchesGatesToken(p) {
		return true
	}
	// Matched at repo root OR nested at any depth ("app/Policies/X.php" is
	// exactly as RED as a root-level "Policies/X.php" -- Laravel apps keep
	// these under app/, and the harm of missing one outweighs the harm of an
	// extra advisory pause, spec §0).
	for _, pre := range rs.prefixes {
		if strings.HasPrefix(p, pre) || strings.Contains(p, "/"+pre) {
			return true
		}
	}
	for _, e := range rs.extra {
		e = filepath.ToSlash(e)
		if p == e || strings.HasPrefix(p, strings.TrimSuffix(e, "/")+"/") {
			return true
		}
	}
	return false
}

// matchesGatesToken covers the spec's "Gates" RED entry, which -- unlike its
// neighbors auth/ and Policies/ -- names neither a directory nor a full
// filename unambiguously. Laravel authorization gates commonly live in a
// `Gates` directory or a `Gates.php`/`Gate.php` file; both shapes are
// treated as RED rather than guessing at one and missing the other.
func matchesGatesToken(p string) bool {
	parts := strings.Split(p, "/")
	for _, part := range parts[:len(parts)-1] {
		if part == "Gates" {
			return true
		}
	}
	base := parts[len(parts)-1]
	name := strings.TrimSuffix(base, filepath.Ext(base))
	return name == "Gates" || name == "Gate"
}

// seederClassRe catches `php artisan db:seed --class=Foo` -- THE live
// data-loss path the pre-mortem found: deploy.sh ran
// `db:seed --class=ModuleSectorSeeder --force` against prod on every deploy,
// and a one-line Model::truncate() in that seeder was classified auto-deploy,
// no ask.
var seederClassRe = regexp.MustCompile(`--class=([A-Za-z0-9_]+)`)

// execScriptRe catches a sibling script the deploy pipeline actually
// executes (`bash scripts/x.sh`, `sh scripts/x.sh`, `source scripts/x.sh`,
// `./scripts/x.sh`) -- best-effort, not a shell parser.
var execScriptRe = regexp.MustCompile(`(?:^|[;&|]|\b(?:bash|sh|source)\s+|\.\s+)\s*(\.?/[\w./-]+\.sh|[\w][\w./-]*\.sh)\b`)

// parseDeployScript is a best-effort extraction of RED sources from a deploy
// pipeline script -- NOT a shell interpreter. Deriving from what the script
// actually executes, rather than hand-writing a list, is the point: the
// fourth seeder (or the fifth sibling script) added next month is caught
// automatically instead of silently falling outside a stale list (spec
// §8.2). Returns nil if path is empty or unreadable -- "no deploy.sh found"
// is not an error, just nothing extra to add.
func parseDeployScript(path string) []string {
	if path == "" {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	content := string(b)

	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}

	for _, m := range seederClassRe.FindAllStringSubmatch(content, -1) {
		add("database/seeders/" + m[1] + ".php")
	}
	for _, m := range execScriptRe.FindAllStringSubmatch(content, -1) {
		add(strings.TrimPrefix(m[1], "./"))
	}
	return out
}
