package main

import (
	"maps"
	"strings"
	"testing"
)

func TestDeployersAllowSiteAndRevokeSiteNameTheEnvironmentAndDeployer(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.run(t, "deployers", "create", "--app", "app-a-000", "--name", "CI", "--json")
	sent := map[string]any{"applicationId": "app-a-000", "environmentId": "env-default", "deployerId": "deployer-1"}

	for _, c := range []struct{ command, said, publishers string }{
		{"allow-site", "Allowed deployer deployer-1 on environment env-default\n",
			`[{"deployerId":"deployer-1","deployerName":"CI","addedAt":"2026-12-07T00:00:00Z"}]`},
		{"revoke-site", "Revoked deployer deployer-1 on environment env-default\n", `[]`},
	} {
		args := []string{"deployers", c.command, "--app", "app-a-000", "--env", "env-default", "--id", "deployer-1"}

		got := fake.run(t, args...)

		if got.exit != exitOK || got.stdout != c.said || !maps.Equal(fake.mutations[len(fake.mutations)-1], sent) {
			t.Fatalf("%s exit %d, stdout %q, stderr %q, sent %v", c.command, got.exit, got.stdout, got.stderr, fake.mutations)
		}
		// Allowing twice changes nothing, and a second revoke is refused, so --json is read after an allow.
		fake.run(t, "deployers", "allow-site", "--app", "app-a-000", "--env", "env-default", "--id", "deployer-1")
		asJSON := fake.run(t, append(args, "--json")...)
		if want := `{"environmentId":"env-default","sitePublishers":` + c.publishers + `}`; compact(asJSON.stdout) != want {
			t.Fatalf("%s --json %s, want %s", c.command, asJSON.stdout, want)
		}
	}
}

func TestDeployersAllowSiteWithNoEnvironmentNamedUsesTheDefaultEnvironment(t *testing.T) {
	fake := signedInFake(t, fresh)
	t.Chdir(t.TempDir())
	fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "test", "--json")
	fake.run(t, "deployers", "create", "--app", "app-a-000", "--name", "CI", "--json")

	got := fake.run(t, "deployers", "allow-site", "--app", "app-a-000", "--id", "deployer-1")

	if got.exit != exitOK || got.stdout != "Allowed deployer deployer-1 on environment env-default\n" ||
		fake.mutations[len(fake.mutations)-1]["environmentId"] != "env-default" {
		t.Fatalf("exit %d, stdout %q, stderr %q, sent %v", got.exit, got.stdout, got.stderr, fake.mutations)
	}
}

func TestEnvsHelpTextsKeepTheirDescriptionBesideTheirDeployerNote(t *testing.T) {
	fake := signedInFake(t, fresh)

	for _, c := range []struct {
		command           []string
		description, note string
	}{
		{[]string{"envs", "list"}, "List an application's environments", "SITE PUBLISHERS shows the deployers allowed with deployers allow-site"},
		{[]string{"envs", "redirect-uris", "list"}, "List the callback URLs each sign-in client accepts in this environment", "a deployer sees no callback URLs"},
	} {
		help := fake.run(t, append(c.command, "--help")...)

		if help.exit != exitOK || !strings.Contains(help.stdout, c.description) || !strings.Contains(help.stdout, c.note) {
			t.Fatalf("%v --help exit %d: %s", c.command, help.exit, help.stdout)
		}
	}
}

func TestEnvsListShowsEachEnvironmentsSitePublishers(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "test", "--json")
	for _, name := range []string{"CI", "Release"} {
		fake.run(t, "deployers", "create", "--app", "app-a-000", "--name", name, "--json")
	}
	for _, id := range []string{"deployer-1", "deployer-2"} {
		fake.run(t, "deployers", "allow-site", "--app", "app-a-000", "--env", "env-default", "--id", id)
	}

	table := fake.run(t, "envs", "list", "--app", "app-a-000")
	asJSON := fake.run(t, "envs", "list", "--app", "app-a-000", "--json")

	lines := strings.Split(strings.TrimSpace(table.stdout), "\n")
	if len(lines) != 3 || !strings.HasSuffix(lines[0], "SITE PUBLISHERS") ||
		!strings.HasSuffix(lines[1], "  CI, Release") || !strings.HasSuffix(lines[2], "  -") {
		t.Fatalf("table %q", table.stdout)
	}
	if !strings.Contains(compact(asJSON.stdout), `"sitePublishers":[{"deployerId":"deployer-1","deployerName":"CI",`) ||
		!strings.Contains(compact(asJSON.stdout), `"sitePublishers":[]`) {
		t.Fatalf("json %s", asJSON.stdout)
	}
}
