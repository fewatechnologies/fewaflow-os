package gates

import "testing"

// PreToolUse fires BEFORE the command runs. At `git add`, NOTHING IS STAGED
// -- there is no index to scan. The real scan happens at `git commit`.
func TestScansAtCommitNotAtAdd(t *testing.T) {
	if fires(GuardSecret, bashIn("git add .env", "/repo")) {
		t.Fatal("guard-secret must not claim to scan content at add time")
	}
}

// A clean commit at commit time must be allowed (not blocked) -- the
// commit-time scan actually running is proven by TestBlocksGitleaksFinding
// and TestBlocksStagedEnvPathWithoutGitleaks below, which show it CAN block
// when something is genuinely staged.
func TestCleanCommitIsAllowed(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "hello")
	writeFile(t, dir, "b.txt", "world")
	stageFile(t, dir, "b.txt")

	d, err := GuardSecret(bashIn(`git commit -m x`, dir))
	if err != nil {
		t.Fatal(err)
	}
	if d.Block {
		t.Fatalf("a clean staged diff must not be blocked: %+v", d)
	}
}

// Block only on a verified finding from gitleaks, not on naive entropy.
func TestBlocksGitleaksFinding(t *testing.T) {
	if !hasGitleaks() {
		t.Skip("gitleaks not on PATH")
	}
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "hello")
	// A Stripe-live-key-shaped secret -- gitleaks' default ruleset catches
	// this (confirmed empirically against the installed 8.21.2 binary).
	// Assemble the scanner fixture at runtime so repository-wide secret scans do
	// not mistake this deliberately fake value for a committed credential.
	fakeStripeKey := "sk_" + "live_" + "51H8xyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789abcdefghij"
	writeFile(t, dir, "config.php", `<?php return ['stripe_secret' => '`+fakeStripeKey+`'];`)
	stageFile(t, dir, "config.php")

	d, err := GuardSecret(bashIn(`git commit -m x`, dir))
	if err != nil {
		t.Fatal(err)
	}
	if !d.Block {
		t.Fatal("a staged live-looking secret must be blocked by gitleaks")
	}
}

func TestDoesNotBlockComposerLock(t *testing.T) {
	if !hasGitleaks() {
		t.Skip("gitleaks not on PATH")
	}
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "hello")
	writeFile(t, dir, "composer.lock", `{
    "packages": [
        {
            "name": "guzzlehttp/guzzle",
            "version": "7.8.0",
            "source": {"type": "git", "url": "https://github.com/guzzle/guzzle.git", "reference": "1ee92d382db7830b0ccb599723e9d3aa8dd94f9"},
            "dist": {"type": "zip", "url": "https://api.github.com/repos/guzzle/guzzle/zipball/1ee92d382db7830b0ccb599723e9d3aa8dd94f9", "shasum": ""}
        }
    ],
    "content-hash": "3f6f1e4a5c2b8d9e0f1a2b3c4d5e6f7a"
}`)
	stageFile(t, dir, "composer.lock")

	d, err := GuardSecret(bashIn(`git commit -m x`, dir))
	if err != nil {
		t.Fatal(err)
	}
	if d.Block {
		t.Fatalf("composer.lock must never be blocked -- this is the FP that ends the gate: %+v", d)
	}
}

func TestDoesNotBlockPackageLockIntegrityHashes(t *testing.T) {
	if !hasGitleaks() {
		t.Skip("gitleaks not on PATH")
	}
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "hello")
	writeFile(t, dir, "package-lock.json", `{
  "name": "example",
  "lockfileVersion": 3,
  "packages": {
    "node_modules/lodash": {
      "version": "4.17.21",
      "resolved": "https://registry.npmjs.org/lodash/-/lodash-4.17.21.tgz",
      "integrity": "sha512-v2kDEe57lecTulaDIuNTPy3Ry4/GjK3TfhaFpNbmMxfxjM1vE+d7f/kejr2xTZjHFI2q3Q6DDcENZOx45N7cwA=="
    }
  }
}`)
	stageFile(t, dir, "package-lock.json")

	d, err := GuardSecret(bashIn(`git commit -m x`, dir))
	if err != nil {
		t.Fatal(err)
	}
	if d.Block {
		t.Fatalf("package-lock.json integrity hashes must never be blocked: %+v", d)
	}
}

// The fast path-glob catch fires even without gitleaks -- a staged .env is
// blocked on filename alone.
func TestBlocksStagedEnvPathWithoutGitleaks(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "hello")
	writeFile(t, dir, ".env", "SECRET=1")
	stageFile(t, dir, ".env")

	d, err := GuardSecret(bashIn(`git commit -m x`, dir))
	if err != nil {
		t.Fatal(err)
	}
	if !d.Block {
		t.Fatal("a staged .env must be blocked by the path-glob check alone")
	}
}

func TestIgnoresNonCommitGit(t *testing.T) {
	if fires(GuardSecret, bashIn("git status", "/repo")) {
		t.Fatal("guard-secret must only fire on git commit")
	}
}
