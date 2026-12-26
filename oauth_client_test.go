package main

import (
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func TestOAuthClientCreateRegistersTheClientAndTheProjectRemembersIt(t *testing.T) {
	fake := projectFake(t)
	fake.run(t, "init", "--app", "app-a-000", "--tenant", "tenant-a", "--json")
	got := fake.run(t, "oauth-client", "create", "--name", "Web", "--redirect-uri", "https://app.example.com/callback",
		"--redirect-uri", "http://localhost:5173/callback", "--json")
	if got.exit != exitOK {
		t.Fatalf("exit %d: %s", got.exit, got.stdout)
	}
	want := map[string]any{"input": map[string]any{"name": "Web", "redirectUris": []any{"https://app.example.com/callback", "http://localhost:5173/callback"}}}
	if len(fake.mutations) != 1 || !reflect.DeepEqual(fake.mutations[0], want) {
		t.Fatalf("sent %v, want %v", fake.mutations, want)
	}
	if last := fake.scopes[len(fake.scopes)-1]; last != "client-a/app-a-000" {
		t.Fatalf("scope %q", last)
	}
	if saved := readProjectForTest(t).OAuthClientID; saved != "oauth-client-1" {
		t.Fatalf("multipaas.json oauthClientId %q", saved)
	}
	fake.run(t, "init", "--app", "app-b", "--tenant", "tenant-b", "--json")
	if saved := readProjectForTest(t).OAuthClientID; saved != "" {
		t.Fatalf("init for another application kept oauthClientId %q", saved)
	}
}

func TestOAuthClientCreateNamesTheNewClientWhenItCannotSaveIt(t *testing.T) {
	fake := projectFake(t)
	if err := os.WriteFile(projectFile, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := fake.run(t, "oauth-client", "create", "--app", "app-a-000", "--name", "Web", "--redirect-uri", "https://app.example.com/callback", "--json")
	assertFailure(t, got, exitRefused, "CLI_ERROR")
	if !strings.Contains(got.stdout, "oauth-client-1") {
		t.Fatalf("the new client's id is not in %s", got.stdout)
	}
}

func TestOAuthClientUpdateGivenOnlyANameSendsOnlyTheName(t *testing.T) {
	fake := projectFake(t)
	fake.oauthClients = []map[string]any{{"id": "oauth-client-1", "name": "Web", "redirectUris": []any{"https://app.example.com/callback"}, "createdAt": "x"}}
	got := fake.run(t, "oauth-client", "update", "--app", "app-a-000", "--id", "oauth-client-1", "--name", "Web app", "--json")
	if got.exit != exitOK {
		t.Fatalf("exit %d: %s", got.exit, got.stdout)
	}
	want := map[string]any{"input": map[string]any{"id": "oauth-client-1", "name": "Web app"}}
	if !reflect.DeepEqual(fake.mutations[0], want) {
		t.Fatalf("sent %v, want %v", fake.mutations[0], want)
	}
}

func TestOAuthClientUpdateGivenOnlyRedirectURIsSendsOnlyThem(t *testing.T) {
	fake := projectFake(t)
	fake.oauthClients = []map[string]any{{"id": "oauth-client-1", "name": "Web", "redirectUris": []any{"https://app.example.com/callback"}, "createdAt": "x"}}
	got := fake.run(t, "oauth-client", "update", "--app", "app-a-000", "--id", "oauth-client-1", "--redirect-uri", "https://b.example.com/callback", "--json")
	if got.exit != exitOK {
		t.Fatalf("exit %d: %s", got.exit, got.stdout)
	}
	want := map[string]any{"input": map[string]any{"id": "oauth-client-1", "redirectUris": []any{"https://b.example.com/callback"}}}
	if !reflect.DeepEqual(fake.mutations[0], want) {
		t.Fatalf("sent %v, want %v", fake.mutations[0], want)
	}
}

func TestOAuthClientUpdateSendsAnEmptyName(t *testing.T) {
	fake := projectFake(t)
	fake.oauthClients = []map[string]any{{"id": "oauth-client-1", "name": "Web", "redirectUris": []any{"https://app.example.com/callback"}, "createdAt": "x"}}
	fake.run(t, "oauth-client", "update", "--app", "app-a-000", "--id", "oauth-client-1", "--name", "", "--json")
	want := map[string]any{"input": map[string]any{"id": "oauth-client-1", "name": ""}}
	if len(fake.mutations) != 1 || !reflect.DeepEqual(fake.mutations[0], want) {
		t.Fatalf("sent %v, want %v", fake.mutations, want)
	}
}

func TestUpdatingAClientTheApplicationDoesNotHaveIsNotFound(t *testing.T) {
	fake := projectFake(t)
	got := fake.run(t, "oauth-client", "update", "--app", "app-a-000", "--id", "oauth-client-9", "--name", "Web", "--json")
	assertFailure(t, got, exitRefused, "NOT_FOUND")
}

func TestWithoutManageOAuthTheClientCommandsAreRefusedUnauthorized(t *testing.T) {
	fake := projectFake(t)
	fake.noManageOAuth = true
	got := fake.run(t, "oauth-client", "create", "--app", "app-a-000", "--name", "Web", "--redirect-uri", "https://app.example.com/callback", "--json")
	assertFailure(t, got, exitRefused, "UNAUTHORIZED")
}

func TestOAuthClientCreateAlwaysAllowChangesSendsTrueAndShowsIt(t *testing.T) {
	fake := projectFake(t)
	got := fake.run(t, "oauth-client", "create", "--app", "app-a-000", "--name", "Web", "--redirect-uri", "https://app.example.com/callback",
		"--always-allow-changes", "--json")
	if got.exit != exitOK {
		t.Fatalf("exit %d: %s", got.exit, got.stdout)
	}
	want := map[string]any{"input": map[string]any{"name": "Web", "redirectUris": []any{"https://app.example.com/callback"}, "alwaysAllowChanges": true}}
	if !reflect.DeepEqual(fake.mutations[0], want) {
		t.Fatalf("sent %v, want %v", fake.mutations[0], want)
	}
	if !strings.Contains(got.stdout, `"alwaysAllowChanges": true`) {
		t.Fatalf("--json output does not carry the setting: %s", got.stdout)
	}
}

func TestOAuthClientUpdateAlwaysAllowChangesFalseTurnsItOffAndKeepsTheRest(t *testing.T) {
	fake := projectFake(t)
	fake.oauthClients = []map[string]any{{"id": "oauth-client-1", "name": "Web", "redirectUris": []any{"https://app.example.com/callback"}, "alwaysAllowChanges": true, "createdAt": "x"}}
	got := fake.run(t, "oauth-client", "update", "--app", "app-a-000", "--id", "oauth-client-1", "--always-allow-changes=false", "--json")
	if got.exit != exitOK {
		t.Fatalf("exit %d: %s", got.exit, got.stdout)
	}
	want := map[string]any{"input": map[string]any{"id": "oauth-client-1", "alwaysAllowChanges": false}}
	if !reflect.DeepEqual(fake.mutations[0], want) {
		t.Fatalf("sent %v, want %v", fake.mutations[0], want)
	}
}

func TestOAuthClientCreateAndUpdateSendTheSignInLengthOnlyWhenTheFlagIsGiven(t *testing.T) {
	fake := projectFake(t)
	created := fake.run(t, "oauth-client", "create", "--app", "app-a-000", "--name", "Web", "--redirect-uri", "https://app.example.com/callback", "--sign-in-days", "30", "--json")
	if created.exit != exitOK {
		t.Fatalf("create exit %d: %s", created.exit, created.stdout)
	}
	wantCreate := map[string]any{"input": map[string]any{"name": "Web", "redirectUris": []any{"https://app.example.com/callback"}, "signInDays": float64(30)}}
	if !reflect.DeepEqual(fake.mutations[0], wantCreate) {
		t.Fatalf("create sent %v, want %v", fake.mutations[0], wantCreate)
	}
	if !strings.Contains(created.stdout, `"signInDays": 30`) {
		t.Fatalf("--json output does not carry the length: %s", created.stdout)
	}

	plain := fake.run(t, "oauth-client", "create", "--app", "app-a-000", "--name", "Plain", "--redirect-uri", "https://app.example.com/callback", "--json")
	if _, sent := fake.mutations[1]["input"].(map[string]any)["signInDays"]; sent {
		t.Fatalf("a create without the flag sent the length: %v", fake.mutations[1])
	}
	if plain.exit != exitOK {
		t.Fatalf("create exit %d: %s", plain.exit, plain.stdout)
	}

	zero := fake.run(t, "oauth-client", "update", "--app", "app-a-000", "--id", "oauth-client-1", "--sign-in-days", "0", "--json")
	wantUpdate := map[string]any{"input": map[string]any{"id": "oauth-client-1", "signInDays": float64(0)}}
	if !reflect.DeepEqual(fake.mutations[2], wantUpdate) {
		t.Fatalf("update sent %v, want %v", fake.mutations[2], wantUpdate)
	}
	assertFailure(t, zero, exitRefused, "VALIDATION")

	kept := fake.run(t, "oauth-client", "update", "--app", "app-a-000", "--id", "oauth-client-1", "--name", "Web app", "--json")
	if _, sent := fake.mutations[3]["input"].(map[string]any)["signInDays"]; sent {
		t.Fatalf("an update without the flag sent the length: %v", fake.mutations[3])
	}
	if kept.exit != exitOK {
		t.Fatalf("update exit %d: %s", kept.exit, kept.stdout)
	}
}

func TestOAuthClientHumanOutputShowsTheSignInLength(t *testing.T) {
	fake := projectFake(t)
	fake.oauthClients = []map[string]any{{"id": "oauth-client-1", "name": "Web", "redirectUris": []any{"https://app.example.com/callback"}, "signInDays": 45, "createdAt": "x"}}
	listed := fake.run(t, "oauth-client", "list", "--app", "app-a-000")
	if listed.exit != exitOK {
		t.Fatalf("list exit %d: %s", listed.exit, listed.stdout)
	}
	if !strings.Contains(listed.stdout, "SIGN-IN DAYS") {
		t.Fatalf("list has no SIGN-IN DAYS column: %s", listed.stdout)
	}
	if !strings.Contains(listed.stdout, "45") {
		t.Fatalf("list does not show the length: %s", listed.stdout)
	}
	updated := fake.run(t, "oauth-client", "update", "--app", "app-a-000", "--id", "oauth-client-1", "--name", "Web app")
	if updated.exit != exitOK || !strings.Contains(updated.stdout, "sign-ins last 45 days\n") {
		t.Fatalf("update exit %d: %s", updated.exit, updated.stdout)
	}
	fake.oauthClients[0]["signInDays"] = 1
	oneDay := fake.run(t, "oauth-client", "update", "--app", "app-a-000", "--id", "oauth-client-1", "--name", "Web app two")
	if oneDay.exit != exitOK || !strings.Contains(oneDay.stdout, "sign-ins last 1 day\n") {
		t.Fatalf("update exit %d: %s", oneDay.exit, oneDay.stdout)
	}
}

func TestOAuthClientHumanOutputShowsAlwaysAllowChanges(t *testing.T) {
	fake := projectFake(t)
	fake.oauthClients = []map[string]any{{"id": "oauth-client-1", "name": "Web", "redirectUris": []any{"https://app.example.com/callback"}, "alwaysAllowChanges": true, "createdAt": "x"}}
	listed := fake.run(t, "oauth-client", "list", "--app", "app-a-000")
	if listed.exit != exitOK || !strings.Contains(listed.stdout, "ALWAYS ALLOW CHANGES") || !strings.Contains(listed.stdout, "true") {
		t.Fatalf("list exit %d: %s", listed.exit, listed.stdout)
	}
	updated := fake.run(t, "oauth-client", "update", "--app", "app-a-000", "--id", "oauth-client-1", "--name", "Web app")
	if updated.exit != exitOK || !strings.Contains(updated.stdout, "always allows changes") {
		t.Fatalf("update exit %d: %s", updated.exit, updated.stdout)
	}
}

func TestOAuthClientCreateSkipApprovalSendsItAndShowsIt(t *testing.T) {
	fake := projectFake(t)
	got := fake.run(t, "oauth-client", "create", "--app", "app-a-000", "--name", "Web", "--redirect-uri", "https://app.example.com/callback",
		"--skip-approval", "--json")
	if got.exit != exitOK {
		t.Fatalf("exit %d: %s", got.exit, got.stdout)
	}
	want := map[string]any{"input": map[string]any{"name": "Web", "redirectUris": []any{"https://app.example.com/callback"}, "skipApproval": true}}
	if !reflect.DeepEqual(fake.mutations[0], want) {
		t.Fatalf("sent %v, want %v", fake.mutations[0], want)
	}
	if !strings.Contains(got.stdout, `"skipApproval": true`) {
		t.Fatalf("--json output does not show skipApproval on: %s", got.stdout)
	}
}

func TestOAuthClientUpdateSkipApprovalFalseTurnsItOffAndKeepsTheRest(t *testing.T) {
	fake := projectFake(t)
	fake.oauthClients = []map[string]any{{"id": "oauth-client-1", "name": "Web", "redirectUris": []any{"https://app.example.com/callback"}, "alwaysAllowChanges": true, "skipApproval": true, "createdAt": "x"}}
	got := fake.run(t, "oauth-client", "update", "--app", "app-a-000", "--id", "oauth-client-1", "--skip-approval=false", "--json")
	if got.exit != exitOK {
		t.Fatalf("exit %d: %s", got.exit, got.stdout)
	}
	want := map[string]any{"input": map[string]any{"id": "oauth-client-1", "skipApproval": false}}
	if !reflect.DeepEqual(fake.mutations[0], want) {
		t.Fatalf("sent %v, want %v", fake.mutations[0], want)
	}
}

func TestOAuthClientUpdateWithoutTheFlagSendsNoSkipApproval(t *testing.T) {
	fake := projectFake(t)
	fake.oauthClients = []map[string]any{{"id": "oauth-client-1", "name": "Web", "redirectUris": []any{"https://app.example.com/callback"}, "alwaysAllowChanges": true, "skipApproval": true, "createdAt": "x"}}
	got := fake.run(t, "oauth-client", "update", "--app", "app-a-000", "--id", "oauth-client-1", "--name", "Web app", "--json")
	if got.exit != exitOK {
		t.Fatalf("exit %d: %s", got.exit, got.stdout)
	}
	want := map[string]any{"input": map[string]any{"id": "oauth-client-1", "name": "Web app"}}
	if !reflect.DeepEqual(fake.mutations[0], want) {
		t.Fatalf("sent %v, want %v", fake.mutations[0], want)
	}
}

func TestOAuthClientHumanOutputShowsSkipApproval(t *testing.T) {
	fake := projectFake(t)
	fake.oauthClients = []map[string]any{
		{"id": "oauth-client-1", "name": "Web", "redirectUris": []any{"https://app.example.com/callback"}, "alwaysAllowChanges": true, "skipApproval": true, "signInDays": 7, "createdAt": "x"},
		{"id": "oauth-client-2", "name": "Tool", "redirectUris": []any{"https://tool.example.com/callback"}, "alwaysAllowChanges": true, "skipApproval": false, "signInDays": 7, "createdAt": "x"},
	}
	listed := fake.run(t, "oauth-client", "list", "--app", "app-a-000")
	if listed.exit != exitOK || !regexp.MustCompile(`ALWAYS ALLOW CHANGES +SKIP APPROVAL`).MatchString(listed.stdout) ||
		!regexp.MustCompile(`oauth-client-1 +true +true +7`).MatchString(listed.stdout) ||
		!regexp.MustCompile(`oauth-client-2 +true +false +7`).MatchString(listed.stdout) {
		t.Fatalf("list exit %d: %s", listed.exit, listed.stdout)
	}
	line := "skips approval: people go straight back to your app, after picking an app-tenant if they have more than one; a sign-in that returns to their own computer, such as localhost, still asks for approval\n"
	kept := fake.run(t, "oauth-client", "update", "--app", "app-a-000", "--id", "oauth-client-2", "--name", "Tool two")
	if kept.exit != exitOK || strings.Contains(kept.stdout, "skips approval") {
		t.Fatalf("update of a client that asks, exit %d: %s", kept.exit, kept.stdout)
	}
	turnedOn := fake.run(t, "oauth-client", "update", "--app", "app-a-000", "--id", "oauth-client-2", "--skip-approval")
	if turnedOn.exit != exitOK || !strings.Contains(turnedOn.stdout, line) {
		t.Fatalf("update --skip-approval exit %d: %s", turnedOn.exit, turnedOn.stdout)
	}
}
