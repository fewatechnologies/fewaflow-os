package gates

import "testing"

// THE live data-loss path the pre-mortem found: deploy.sh runs
// `php artisan db:seed --class=ModuleSectorSeeder --force` against PROD on
// every deploy.
func TestSeedersAreRedBecauseDeployShRunsThem(t *testing.T) {
	red := RedPaths(parseDeployScript("testdata/deploy.sh"))
	if !red.Match("database/seeders/ModuleSectorSeeder.php") {
		t.Fatal("seeders executed by deploy.sh must be RED")
	}
}

// Derive from the pipeline; never hand-maintain. Prove derivation actually
// does something beyond the static list: deploy.sh here also runs a sibling
// script no static glob covers.
func TestRedListIsDerivedFromDeployScript(t *testing.T) {
	withoutDeploy := RedPaths(nil)
	if withoutDeploy.Match("scripts/rotate-keys.sh") {
		t.Fatal("scripts/rotate-keys.sh must not be RED without a deploy.sh that runs it")
	}

	withDeploy := RedPaths(parseDeployScript("testdata/deploy.sh"))
	if !withDeploy.Match("scripts/rotate-keys.sh") {
		t.Fatal("scripts/rotate-keys.sh IS run by deploy.sh (testdata/deploy.sh) and must become RED via derivation, not a hand-written list")
	}
}

func TestRootDockerfileIsRed(t *testing.T) {
	red := RedPaths(nil)
	if !red.Match("Dockerfile") {
		t.Fatal("a root Dockerfile must be RED -- the docker/ prefix alone misses it")
	}
}

func TestGithubWorkflowsAreRed(t *testing.T) {
	red := RedPaths(nil)
	if !red.Match(".github/workflows/deploy.yml") {
		t.Fatal(".github/workflows/** defines the deploy trigger itself and must be RED")
	}
}

func TestLockfilesAreRed(t *testing.T) {
	red := RedPaths(nil)
	for _, p := range []string{"composer.lock", "package-lock.json", "pubspec.lock"} {
		if !red.Match(p) {
			t.Fatalf("%q must be RED", p)
		}
	}
}

func TestEnvFilesAreRed(t *testing.T) {
	red := RedPaths(nil)
	for _, p := range []string{".env", ".env.production"} {
		if !red.Match(p) {
			t.Fatalf("%q must be RED", p)
		}
	}
}

func TestDatabaseConfigIsRed(t *testing.T) {
	red := RedPaths(nil)
	if !red.Match("config/database.php") {
		t.Fatal("config/database.php must be RED")
	}
}

func TestAuthBillingPaymentsAreRed(t *testing.T) {
	red := RedPaths(nil)
	for _, p := range []string{
		"auth/Middleware.php",
		"app/Policies/PostPolicy.php",
		"billing/Invoice.php",
		"payments/Stripe.php",
		"deploy/deploy.sh",
		"docker/nginx.conf",
		"database/migrations/2026_01_01_create_x.php",
	} {
		if !red.Match(p) {
			t.Fatalf("%q must be RED", p)
		}
	}
}

func TestGreenDiffAutoDeploys(t *testing.T) {
	red := RedPaths(nil)
	for _, p := range []string{
		"resources/views/dashboard.blade.php",
		"app/Http/Controllers/InvoiceController.php",
		"public/css/app.css",
		"resources/js/app.js",
		"README.md",
	} {
		if red.Match(p) {
			t.Fatalf("%q is an ordinary GREEN path and must not be RED", p)
		}
	}
}

func TestRedDiffRequiresApproval(t *testing.T) {
	red := RedPaths(nil)
	if !red.Match("database/seeders/NewSeeder.php") {
		t.Fatal("a RED-tier path must be classified RED regardless of which specific file it is")
	}
}

func TestGatesTokenIsRed(t *testing.T) {
	red := RedPaths(nil)
	if !red.Match("app/Gates/FeatureGate.php") {
		t.Fatal("a file under a Gates/ directory must be RED")
	}
	if !red.Match("app/Providers/Gates.php") {
		t.Fatal("a Gates.php file must be RED")
	}
}
