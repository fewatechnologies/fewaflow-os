package hook

import "testing"

// The stateless checks need no DB, so they still run in degraded mode. They
// are ~70% of the value at zero dependency (spec §5.3).
func TestStatelessGitAddAllIsCaught(t *testing.T) {
	d := StatelessGit("git add -A")
	if !d.Block {
		t.Fatal("`git add -A` must be caught by the stateless path")
	}
	if len(d.UpdatedInput) == 0 {
		t.Fatal("prefer rewriting to explicit paths over denying")
	}
}

func TestStatelessGitAddAllVariants(t *testing.T) {
	cases := []string{
		"git add -A",
		"git add --all",
		"git add .",
		"git add :/",
		"git stage -A",
	}
	for _, c := range cases {
		d := StatelessGit(c)
		if !d.Block {
			t.Fatalf("%q must be caught", c)
		}
		if len(d.UpdatedInput) == 0 {
			t.Fatalf("%q must prefer rewriting over denying", c)
		}
	}
}

func TestStatelessGitAddAllRewritesToExplicitReview(t *testing.T) {
	d := StatelessGit("git add -A")
	got, ok := d.UpdatedInput["command"].(string)
	if !ok {
		t.Fatalf("expected a rewritten command string, got %#v", d.UpdatedInput)
	}
	if got == "git add -A" {
		t.Fatalf("rewrite must not be a no-op: %q", got)
	}
}

func TestStatelessGitForceAddIsCaught(t *testing.T) {
	d := StatelessGit("git add -f config/.env")
	if !d.Block {
		t.Fatal("`git add -f` bypasses .gitignore and must be caught")
	}
}

func TestStatelessGitIgnoresOrdinaryAdd(t *testing.T) {
	d := StatelessGit("git add internal/hook/decide.go")
	if d.Block {
		t.Fatalf("an ordinary explicit-path add must not be blocked: %+v", d)
	}
}

func TestStatelessGitIgnoresNonGitCommand(t *testing.T) {
	d := StatelessGit("npm test")
	if d.Block {
		t.Fatalf("a non-git command must never be caught by StatelessGit: %+v", d)
	}
}

// Secret path globs: staging .env, *.pem, *service-account*.json,
// *adminsdk*.json must be blocked even without a daemon or DB.
func TestStatelessGitCatchesSecretPaths(t *testing.T) {
	cases := []string{
		"git add .env",
		"git add config/.env",
		"git add secrets/prod.pem",
		"git add creds/my-service-account.json",
		"git add firebase-adminsdk-x.json",
	}
	for _, c := range cases {
		d := StatelessGit(c)
		if !d.Block {
			t.Fatalf("%q looks like a secret and must be blocked", c)
		}
	}
}
