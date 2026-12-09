package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	signInTimeout = 10 * time.Second // a login the test never completes fails fast
	os.Exit(m.Run())
}

func TestLoginSavesDeveloperTokensForTheAPIURL(t *testing.T) {
	fake := signedOutFake(t)
	result := fake.run(t, "login", "--json")
	if result.exit != exitOK {
		t.Fatalf("exit %d, stdout %s, stderr %s", result.exit, result.stdout, result.stderr)
	}
	var who signedIn
	decode(t, result.stdout, &who)
	if strings.Contains(result.stdout, "stage") || who.User.Email != "dev@example.com" {
		t.Fatalf("login reported %+v", who)
	}
	info, err := os.Stat(credentialsPath(t))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("credentials file: %v, mode %v", err, info.Mode().Perm())
	}
	saved := readCredentials(t)[fake.server.URL]
	if saved.AccessToken == "" || saved.RefreshToken == "" || time.Until(saved.ExpiresAt) < 59*time.Minute {
		t.Fatalf("saved %+v", saved)
	}
}

func TestLoginPrintsTheURLWhenNoBrowserOpens(t *testing.T) {
	fake := signedOutFake(t)
	result := fake.runWith(t, func(url string) error { return errors.New("no browser") }, "login", "--json")
	if result.exit != exitOK || readCredentials(t)[fake.server.URL].AccessToken == "" {
		t.Fatalf("exit %d, stderr %s", result.exit, result.stderr)
	}
}

func TestLoginRefusedAtConsentIsNotSignedIn(t *testing.T) {
	fake := signedOutFake(t)
	fake.deny = true
	result := fake.run(t, "login", "--json")
	assertFailure(t, result, exitSignedOut, "SIGN_IN_REFUSED")
	if _, err := os.Stat(credentialsPath(t)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("credentials written after a refused sign-in: %v", err)
	}
}

func TestWhoamiWithoutSigningInExitsTwoWithoutCallingTheServer(t *testing.T) {
	fake := signedOutFake(t)
	assertFailure(t, fake.run(t, "whoami", "--json"), exitSignedOut, "NOT_SIGNED_IN")
	if len(fake.scopes) != 0 || fake.refreshes != 0 {
		t.Fatalf("server called: %d GraphQL, %d refresh", len(fake.scopes), fake.refreshes)
	}
}

func TestAnExpiredAccessTokenIsRefreshedAndTheRotatedPairSaved(t *testing.T) {
	fake := signedInFake(t, expired)
	before := readCredentials(t)[fake.server.URL]
	result := fake.run(t, "whoami", "--json")
	after := readCredentials(t)[fake.server.URL]
	if result.exit != exitOK || fake.refreshes != 1 || after.RefreshToken == before.RefreshToken {
		t.Fatalf("exit %d, %d refreshes, refresh token rotated: %v", result.exit, fake.refreshes, after.RefreshToken != before.RefreshToken)
	}
}

func TestATokenTheServerRefusesEarlyIsRefreshedOnceAndRetried(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.chains[readCredentials(t)[fake.server.URL].AccessToken].deadAccess = true
	result := fake.run(t, "whoami", "--json")
	if result.exit != exitOK || fake.refreshes != 1 {
		t.Fatalf("exit %d after %d refreshes: %s", result.exit, fake.refreshes, result.stdout)
	}
}

func TestARefusedRefreshSignsOut(t *testing.T) {
	fake := signedInFake(t, expired)
	fake.chains[readCredentials(t)[fake.server.URL].RefreshToken].revoked = true
	assertFailure(t, fake.run(t, "whoami", "--json"), exitSignedOut, "NOT_SIGNED_IN")
	if _, ok := readCredentials(t)[fake.server.URL]; ok {
		t.Fatal("a dead chain stayed in the credentials file")
	}
}

func TestConcurrentCommandsRefreshAnExpiredTokenOnlyOnce(t *testing.T) {
	fake := signedInFake(t, expired)
	results := make([]result, 4)
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() { results[i] = fake.run(t, "whoami", "--json") })
	}
	wg.Wait()
	for _, got := range results {
		if got.exit != exitOK {
			t.Fatalf("a concurrent whoami exited %d: %s", got.exit, got.stdout)
		}
	}
	if fake.refreshes != 1 {
		t.Fatalf("%d refresh grants for one expired token", fake.refreshes)
	}
}

func TestAnOldOrUnstampedCLIIsToldToUpgrade(t *testing.T) {
	fake := signedInFake(t, fresh)
	outcomes := []string{}
	for _, version := range []string{"0.0.9", "dev", "0.1.0", "0.1.0-rc.1"} {
		got := fake.runAs(t, version, "whoami", "--json")
		outcomes = append(outcomes, fmt.Sprintf("%s:%d", version, got.exit))
		if got.exit == exitUpgrade && !strings.Contains(got.stdout, `"message": "upgrade the multipaas CLI"`) {
			t.Fatalf("exit 3 without the server's message: %s", got.stdout)
		}
	}
	if want := "0.0.9:3 dev:3 0.1.0:0 0.1.0-rc.1:0"; strings.Join(outcomes, " ") != want {
		t.Fatalf("got %v, want %s", outcomes, want)
	}
}

func TestAppsListCoversEveryEntitlementInItsOwnScope(t *testing.T) {
	fake := signedInFake(t, fresh)
	result := fake.run(t, "apps", "list", "--json")
	var apps []app
	decode(t, result.stdout, &apps)
	if result.exit != exitOK || len(apps) != 102 || strings.Contains(result.stdout, `"key"`) {
		t.Fatalf("exit %d, %d apps", result.exit, len(apps))
	}
	if last := apps[len(apps)-1]; last != (app{ClientID: "client-b", ClientName: "Beta", ID: "app-b", Name: "Orders"}) {
		t.Fatalf("app-tenant-level entitlement read as %+v", last)
	}
	if want := []string{"", "client-a", "client-a", "client-b/app-b/tenant-b"}; strings.Join(fake.scopes, ",") != strings.Join(want, ",") {
		t.Fatalf("scopes sent %q, want %q", fake.scopes, want)
	}
}

func TestTenantsListReadsTheAppsTenantsInTheAppsScope(t *testing.T) {
	fake := signedInFake(t, fresh)
	outcomes := []string{}
	for _, appID := range []string{"app-a-000", "app-b", "app-unknown"} {
		got := fake.run(t, "tenants", "list", "--app", appID, "--json")
		outcomes = append(outcomes, fmt.Sprintf("%s:%d:%s", appID, got.exit, compact(got.stdout)))
	}
	want := []string{
		`app-a-000:0:[{"id":"tenant-a","name":"Test"},{"id":"tenant-e","name":"Env tenant"}]`,
		`app-b:0:[{"id":"tenant-b","name":"Beta test"}]`,
		`app-unknown:1:{"error":{"code":"NOT_FOUND","message":"no application app-unknown that you can reach"}}`,
	}
	if strings.Join(outcomes, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(outcomes, "\n"), strings.Join(want, "\n"))
	}
}

func TestTenantsCreateMakesOneInTheAppsScopeAndListShowsIt(t *testing.T) {
	fake := signedInFake(t, fresh)
	got := fake.run(t, "tenants", "create", "--app", "app-a-000", "--name", "Dev test", "--json")
	if got.exit != exitOK {
		t.Fatalf("exit %d: %s", got.exit, got.stdout)
	}
	if compact(got.stdout) != `{"appTenant":{"id":"tenant-new-2","name":"Dev test"}}` {
		t.Fatalf("stdout %s", got.stdout)
	}
	want := map[string]any{"input": map[string]any{"name": "Dev test"}}
	if len(fake.mutations) != 1 || !reflect.DeepEqual(fake.mutations[0], want) {
		t.Fatalf("sent %v, want %v", fake.mutations, want)
	}
	if last := fake.scopes[len(fake.scopes)-1]; last != "client-a/app-a-000" {
		t.Fatalf("scope %q", last)
	}
	listed := fake.run(t, "tenants", "list", "--app", "app-a-000", "--json")
	if compact(listed.stdout) != `[{"id":"tenant-a","name":"Test"},{"id":"tenant-new-2","name":"Dev test"},{"id":"tenant-e","name":"Env tenant"}]` {
		t.Fatalf("list %s", listed.stdout)
	}
}

func TestEnvsCreateThenListShowsIt(t *testing.T) {
	fake := signedInFake(t, fresh)
	got := fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "test", "--json")
	if got.exit != exitOK {
		t.Fatalf("exit %d: %s", got.exit, got.stdout)
	}
	if compact(got.stdout) != `{"environment":{"id":"env-new-2","name":"test","isDefault":false,"deletionProtected":false}}` {
		t.Fatalf("stdout %s", got.stdout)
	}
	want := map[string]any{"input": map[string]any{"name": "test"}}
	if len(fake.mutations) != 1 || !reflect.DeepEqual(fake.mutations[0], want) {
		t.Fatalf("sent %v, want %v", fake.mutations, want)
	}
	if last := fake.scopes[len(fake.scopes)-1]; last != "client-a/app-a-000" {
		t.Fatalf("scope %q", last)
	}
	listed := fake.run(t, "envs", "list", "--app", "app-a-000", "--json")
	if compact(listed.stdout) != `[{"id":"env-default","name":"Default","isDefault":true,"deletionProtected":true,"siteUrl":"https://app-a-000--acme-co.example.test","sitePublishers":[]},{"id":"env-new-2","name":"test","isDefault":false,"deletionProtected":false,"siteUrl":"https://test--app-a-000--acme-co.example.test","sitePublishers":[]}]` {
		t.Fatalf("list %s", listed.stdout)
	}
	renamed := fake.run(t, "envs", "rename", "--app", "app-a-000", "--env", "env-new-2", "--name", "staging", "--json")
	if compact(renamed.stdout) != `{"environment":{"id":"env-new-2","name":"staging","isDefault":false,"deletionProtected":false}}` {
		t.Fatalf("rename %s", renamed.stdout)
	}
	assertFailure(t, fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "staging", "--json"), exitRefused, "VALIDATION")
}

func TestEnvsCreateRedirectURIs(t *testing.T) {
	fake := signedInFake(t, fresh)
	got := fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "pr-42", "--sign-in-client", "client-web",
		"--redirect-uri", "https://pr42.example.com/callback", "--redirect-uri", "https://pr42.example.com/other", "--json")
	if got.exit != exitOK {
		t.Fatalf("exit %d: %s", got.exit, got.stdout)
	}
	want := map[string]any{"input": map[string]any{"name": "pr-42", "redirectUris": []any{
		map[string]any{"oauthClientId": "client-web", "uris": []any{"https://pr42.example.com/callback", "https://pr42.example.com/other"}},
	}}}
	if len(fake.mutations) != 1 || !reflect.DeepEqual(fake.mutations[0], want) {
		t.Fatalf("sent %v, want %v", fake.mutations, want)
	}
	fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "plain", "--json")
	if plain := fake.mutations[len(fake.mutations)-1]; !reflect.DeepEqual(plain, map[string]any{"input": map[string]any{"name": "plain"}}) {
		t.Fatalf("a create without the flags sent %v", plain)
	}
}

func TestEnvsCreateRedirectURIRequiresClient(t *testing.T) {
	fake := signedInFake(t, fresh)
	for _, args := range [][]string{
		{"--redirect-uri", "https://pr42.example.com/callback"},
		{"--sign-in-client", "client-web"},
	} {
		got := fake.run(t, append([]string{"envs", "create", "--app", "app-a-000", "--name", "pr-42"}, args...)...)
		if got.exit == exitOK || !strings.Contains(got.stderr, "sign-in-client") || !strings.Contains(got.stderr, "redirect-uri") {
			t.Fatalf("%v: exit %d, stderr %q", args, got.exit, got.stderr)
		}
	}
	if len(fake.mutations) != 0 {
		t.Fatalf("sent %v", fake.mutations)
	}
}

func TestEnvsRedirectURIsSetReplacesAndClears(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "pr-42", "--json")
	set := fake.run(t, "envs", "redirect-uris", "set", "--app", "app-a-000", "--env", "env-new-2", "--sign-in-client", "client-web",
		"--redirect-uri", "https://pr42.example.com/callback")
	if set.exit != exitOK || set.stdout != "https://pr42.example.com/callback\n" {
		t.Fatalf("exit %d: %q", set.exit, set.stdout)
	}
	want := map[string]any{"input": map[string]any{"id": "env-new-2", "oauthClientId": "client-web", "uris": []any{"https://pr42.example.com/callback"}}}
	if sent := fake.mutations[len(fake.mutations)-1]; !reflect.DeepEqual(sent, want) {
		t.Fatalf("sent %v, want %v", sent, want)
	}
	cleared := fake.run(t, "envs", "redirect-uris", "set", "--app", "app-a-000", "--env", "env-new-2", "--sign-in-client", "client-web")
	if cleared.exit != exitOK || cleared.stdout != "no redirect URIs\n" {
		t.Fatalf("exit %d: %q", cleared.exit, cleared.stdout)
	}
	want = map[string]any{"input": map[string]any{"id": "env-new-2", "oauthClientId": "client-web", "uris": []any{}}}
	if sent := fake.mutations[len(fake.mutations)-1]; !reflect.DeepEqual(sent, want) {
		t.Fatalf("sent %v, want %v", sent, want)
	}
	assertFailure(t, fake.run(t, "envs", "redirect-uris", "set", "--app", "app-a-000", "--env", "env-missing", "--sign-in-client", "client-web", "--json"), exitRefused, "NOT_FOUND")
}

func TestEnvsRedirectURIsList(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "pr-42", "--sign-in-client", "client-web",
		"--redirect-uri", "https://pr42.example.com/callback", "--redirect-uri", "https://pr42.example.com/other")
	fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "pr-43", "--sign-in-client", "client-web",
		"--redirect-uri", "https://pr43.example.com/callback")
	got := fake.run(t, "envs", "redirect-uris", "list", "--app", "app-a-000", "--env", "env-new-2")
	if got.exit != exitOK || got.stdout != "client-web\thttps://pr42.example.com/callback\nclient-web\thttps://pr42.example.com/other\n" {
		t.Fatalf("exit %d: %q", got.exit, got.stdout)
	}
	asJSON := fake.run(t, "envs", "redirect-uris", "list", "--app", "app-a-000", "--env", "env-new-3", "--json")
	if compact(asJSON.stdout) != `[{"oauthClientId":"client-web","uris":["https://pr43.example.com/callback"]}]` {
		t.Fatalf("json %s", asJSON.stdout)
	}
}

func TestEnvsRedirectURIsListUnknownEnvironmentIsNotFound(t *testing.T) {
	fake := signedInFake(t, fresh)
	got := fake.run(t, "envs", "redirect-uris", "list", "--app", "app-a-000", "--env", "env-missing", "--json")
	assertFailure(t, got, exitRefused, "NOT_FOUND")
	if !strings.Contains(got.stdout+got.stderr, "environment not found") {
		t.Fatalf("output %q %q", got.stdout, got.stderr)
	}
}

func TestEnvsRedirectURIsSetAsDeployer(t *testing.T) {
	fake := deployerFake(t)
	got := fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "pr-9", "--json")
	if got.exit != exitOK {
		t.Fatalf("exit %d: %s %s", got.exit, got.stdout, got.stderr)
	}
	set := fake.run(t, "envs", "redirect-uris", "set", "--app", "app-a-000", "--env", "env-new-2", "--sign-in-client", "client-web",
		"--redirect-uri", "https://pr9.example.com/callback", "--json")
	if set.exit != exitOK {
		t.Fatalf("exit %d: %s %s", set.exit, set.stdout, set.stderr)
	}
	if fake.scopes[len(fake.scopes)-1] != "app:app-a-000" || fake.deployerMints == 0 {
		t.Fatalf("scopes %v, mints %d", fake.scopes, fake.deployerMints)
	}
	if _, err := os.Stat(credentialsPath(t)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("credentials file: %v", err)
	}
}

func TestEnvsProtectUnprotectAndRemoveAnEnvironment(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "test", "--json")
	fake.mutations = nil

	protected := fake.run(t, "envs", "protect", "--app", "app-a-000", "--env", "env-new-2", "--json")
	if compact(protected.stdout) != `{"environment":{"id":"env-new-2","name":"test","isDefault":false,"deletionProtected":true}}` {
		t.Fatalf("protect %s", protected.stdout)
	}
	want := map[string]any{"input": map[string]any{"id": "env-new-2", "protected": true}}
	if len(fake.mutations) != 1 || !reflect.DeepEqual(fake.mutations[0], want) {
		t.Fatalf("sent %v, want %v", fake.mutations, want)
	}
	if text := fake.run(t, "envs", "protect", "--app", "app-a-000", "--env", "env-new-2"); text.stdout != "environment env-new-2 \"test\" is protected\n" {
		t.Fatalf("protect text %q", text.stdout)
	}
	listed := fake.run(t, "envs", "list", "--app", "app-a-000")
	if !strings.Contains(listed.stdout, "PROTECTED") || !regexp.MustCompile(`test\s+env-new-2\s+false\s+true`).MatchString(listed.stdout) {
		t.Fatalf("list %s", listed.stdout)
	}

	refused := fake.run(t, "envs", "remove", "--app", "app-a-000", "--env", "env-new-2", "--json")
	assertFailure(t, refused, exitRefused, "FORBIDDEN")
	assertReason(t, refused, "environment_protected")

	unprotected := fake.run(t, "envs", "unprotect", "--app", "app-a-000", "--env", "env-new-2")
	if unprotected.stdout != "environment env-new-2 \"test\" is not protected\n" {
		t.Fatalf("unprotect text %q", unprotected.stdout)
	}
	want = map[string]any{"input": map[string]any{"id": "env-new-2", "protected": false}}
	if last := fake.mutations[len(fake.mutations)-1]; !reflect.DeepEqual(last, want) {
		t.Fatalf("sent %v, want %v", last, want)
	}

	removed := fake.run(t, "envs", "remove", "--app", "app-a-000", "--env", "env-new-2", "--json")
	if compact(removed.stdout) != `{"removed":true,"id":"env-new-2"}` {
		t.Fatalf("remove %s", removed.stdout)
	}
	assertFailure(t, fake.run(t, "envs", "remove", "--app", "app-a-000", "--env", "env-new-2", "--json"), exitRefused, "NOT_FOUND")
	again := fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "test", "--json")
	if !strings.Contains(compact(again.stdout), `"id":"env-new-3"`) {
		t.Fatalf("a removed environment's id was reused: %s", again.stdout)
	}

	fake.run(t, "envs", "unprotect", "--app", "app-a-000", "--env", "env-default")
	defaultRefused := fake.run(t, "envs", "remove", "--app", "app-a-000", "--env", "env-default", "--json")
	assertFailure(t, defaultRefused, exitRefused, "FORBIDDEN")
	assertReason(t, defaultRefused, "environment_default")
	if text := fake.run(t, "envs", "remove", "--app", "app-a-000", "--env", "env-default"); text.exit != exitRefused {
		t.Fatalf("default remove exit %d", text.exit)
	}
}

func TestEnvsRemoveSaysTheDataWillBeErased(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "test", "--json")
	got := fake.run(t, "envs", "remove", "--app", "app-a-000", "--env", "env-new-2")
	if got.exit != exitOK || got.stdout != "environment env-new-2 is being removed; its data will be erased\n" {
		t.Fatalf("exit %d: %q", got.exit, got.stdout)
	}
}

func TestEnvsRemoveFailsWhenTheAnswerNamesNoEnvironment(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "test", "--json")
	fake.removeNoData = true
	for _, args := range [][]string{{"--json"}, {}} {
		got := fake.run(t, append([]string{"envs", "remove", "--app", "app-a-000", "--env", "env-new-2"}, args...)...)
		if got.exit != exitRefused || strings.Contains(got.stdout, `"removed":true`) || strings.Contains(got.stdout, "is being removed") {
			t.Fatalf("%v: exit %d, want %d with no success output: %q", args, got.exit, exitRefused, got.stdout)
		}
	}
	var failure struct{ Error struct{ Code string } }
	decode(t, fake.run(t, "envs", "remove", "--app", "app-a-000", "--env", "env-new-2", "--json").stdout, &failure)
	if failure.Error.Code != "CLI_ERROR" {
		t.Fatalf("code %q, want CLI_ERROR", failure.Error.Code)
	}
}

func TestEnvsDeleteSaysWhenTheDataIsErased(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "test", "--json")
	got := fake.run(t, "envs", "delete", "--app", "app-a-000", "--env", "env-new-2", "--json")
	if got.exit != exitOK || compact(got.stdout) != `{"deleted":true,"id":"env-new-2","destroysAt":"2026-11-21T12:00:00.000Z"}` {
		t.Fatalf("exit %d: %q", got.exit, got.stdout)
	}
	assertFailure(t, fake.run(t, "envs", "delete", "--app", "app-a-000", "--env", "env-new-2", "--json"), exitRefused, "NOT_FOUND")
}

func TestEnvsDeletePrintsTheEraseDate(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "test", "--json")
	got := fake.run(t, "envs", "delete", "--app", "app-a-000", "--env", "env-new-2")
	if got.exit != exitOK || got.stdout != "environment env-new-2 is deleted and stops working now; its data is erased on 2026-11-21\n" {
		t.Fatalf("exit %d: %q", got.exit, got.stdout)
	}
}

func TestEnvsDeleteRefusesTheDefaultAndProtected(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "test", "--json")
	fake.run(t, "envs", "protect", "--app", "app-a-000", "--env", "env-new-2")
	protected := fake.run(t, "envs", "delete", "--app", "app-a-000", "--env", "env-new-2", "--json")
	assertFailure(t, protected, exitRefused, "FORBIDDEN")
	assertReason(t, protected, "environment_protected")

	fake.run(t, "envs", "unprotect", "--app", "app-a-000", "--env", "env-default")
	refused := fake.run(t, "envs", "delete", "--app", "app-a-000", "--env", "env-default", "--json")
	assertFailure(t, refused, exitRefused, "FORBIDDEN")
	assertReason(t, refused, "environment_default")
}

func TestEnvsDeleteFailsWhenTheAnswerNamesNoEnvironment(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "test", "--json")
	fake.removeNoData = true
	for _, args := range [][]string{{"--json"}, {}} {
		got := fake.run(t, append([]string{"envs", "delete", "--app", "app-a-000", "--env", "env-new-2"}, args...)...)
		if got.exit != exitRefused || strings.Contains(got.stdout, `"deleted":true`) || strings.Contains(got.stdout, "is deleted") {
			t.Fatalf("%v: exit %d, want %d with no success output: %q", args, got.exit, exitRefused, got.stdout)
		}
	}
	var failure struct{ Error struct{ Code string } }
	decode(t, fake.run(t, "envs", "delete", "--app", "app-a-000", "--env", "env-new-2", "--json").stdout, &failure)
	if failure.Error.Code != "CLI_ERROR" {
		t.Fatalf("code %q, want CLI_ERROR", failure.Error.Code)
	}
}

func TestEnvsDeleteSaysWhenTheEraseDateIsUnknown(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "test", "--json")
	fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "second", "--json")
	fake.deleteNoDate = true
	asJSON := fake.run(t, "envs", "delete", "--app", "app-a-000", "--env", "env-new-2", "--json")
	if asJSON.exit != exitOK || compact(asJSON.stdout) != `{"deleted":true,"id":"env-new-2","destroysAt":null}` {
		t.Fatalf("exit %d: %q", asJSON.exit, asJSON.stdout)
	}
	human := fake.run(t, "envs", "delete", "--app", "app-a-000", "--env", "env-new-3")
	if human.exit != exitOK || human.stdout != "environment env-new-3 is deleted and stops working now; the server did not say when its data is erased\n" {
		t.Fatalf("exit %d: %q", human.exit, human.stdout)
	}
}

func TestEnvsRemoveIsDeprecatedButUnchanged(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "test", "--json")
	got := fake.run(t, "envs", "remove", "--app", "app-a-000", "--env", "env-new-2", "--json")
	if got.exit != exitOK || compact(got.stdout) != `{"removed":true,"id":"env-new-2"}` {
		t.Fatalf("exit %d: %q", got.exit, got.stdout)
	}
	if !strings.Contains(got.stderr, `"envs remove" is deprecated: use "envs delete" instead`) {
		t.Fatalf("stderr %q", got.stderr)
	}
	help := fake.run(t, "envs", "--help")
	if strings.Contains(help.stdout, "remove") || !strings.Contains(help.stdout, "delete") {
		t.Fatalf("help %q", help.stdout)
	}
}

func assertReason(t *testing.T, got result, reason string) {
	t.Helper()
	var failure struct{ Error struct{ Reason string } }
	decode(t, got.stdout, &failure)
	if failure.Error.Reason != reason {
		t.Fatalf("reason %q, want %q: %s", failure.Error.Reason, reason, got.stdout)
	}
}

func TestTenantsListWithEnvSendsTheEnvScope(t *testing.T) {
	fake := signedInFake(t, fresh)
	listed := fake.run(t, "tenants", "list", "--app", "app-a-000", "--env", "env-default", "--json")
	if compact(listed.stdout) != `[{"id":"tenant-a","name":"Test"},{"id":"tenant-e","name":"Env tenant"}]` {
		t.Fatalf("list %s", listed.stdout)
	}
	if fake.scopes[len(fake.scopes)-1] != "env:env-default" {
		t.Fatalf("scopes %v", fake.scopes)
	}
	created := fake.run(t, "tenants", "create", "--app", "app-a-000", "--env", "env-default", "--name", "Second", "--json")
	if compact(created.stdout) != `{"appTenant":{"id":"tenant-env-2","name":"Second"}}` {
		t.Fatalf("create %s", created.stdout)
	}
	if fake.scopes[len(fake.scopes)-1] != "env:env-default" {
		t.Fatalf("scopes %v", fake.scopes)
	}
	if got := fake.run(t, "records", "list", "--app", "app-a-000", "--env", "env-default", "--app-wide", "--entity", "entity-1", "--json"); got.exit != exitOK {
		t.Fatalf("records list failed: exit %d: %s", got.exit, got.stdout)
	}
	if fake.scopes[len(fake.scopes)-1] != "env:env-default" {
		t.Fatalf("scopes %v", fake.scopes)
	}
}

func TestTenantsCreatedInTheDefaultEnvironmentAreListedBothWays(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.run(t, "tenants", "create", "--app", "app-a-000", "--env", "env-default", "--name", "Second", "--json")
	want := `[{"id":"tenant-a","name":"Test"},{"id":"tenant-e","name":"Env tenant"},{"id":"tenant-env-2","name":"Second"}]`
	for _, args := range [][]string{{"--app", "app-a-000"}, {"--app", "app-a-000", "--env", "env-default"}} {
		listed := fake.run(t, append([]string{"tenants", "list", "--json"}, args...)...)
		var items []map[string]any
		decode(t, listed.stdout, &items)
		got := []string{}
		for _, item := range items {
			got = append(got, item["id"].(string))
		}
		slices.Sort(got)
		if strings.Join(got, ",") != "tenant-a,tenant-e,tenant-env-2" {
			t.Fatalf("tenants list %v: %s, want ids of %s", args, listed.stdout, want)
		}
	}
}

func TestTenantsListOfAnApplicationWithoutEnvironmentsLeaksNoOtherApplicationsTenants(t *testing.T) {
	fake := signedInFake(t, fresh)
	listed := fake.run(t, "tenants", "list", "--app", "app-a-001", "--json")
	if compact(listed.stdout) != `[]` {
		t.Fatalf("list %s", listed.stdout)
	}
	assertFailure(t, fake.run(t, "init", "--app", "app-a-001", "--tenant", "tenant-e", "--json"), exitRefused, "NOT_FOUND")
}

func TestEnvAndTenantTogetherAreRefused(t *testing.T) {
	fake := signedInFake(t, fresh)
	got := fake.run(t, "records", "list", "--app", "app-a-000", "--env", "env-default", "--tenant", "tenant-a", "--entity", "entity-1", "--json")
	assertFailure(t, got, exitRefused, "CLI_ERROR")
	if !strings.Contains(got.stdout, "--env and --tenant: choose one") {
		t.Fatalf("stdout %s", got.stdout)
	}
	if len(fake.scopes) != 0 {
		t.Fatalf("sent %v", fake.scopes)
	}
}

func TestScopedCommandsHelpSaysTheTenantDecidesTheEnvironment(t *testing.T) {
	fake := signedInFake(t, fresh)
	tenant := "the app-tenant's id (from tenants list; default: multipaas.json's testAppTenantId for the same application); the app-tenant decides the environment, so leave --env off"
	for subject, commands := range map[string][][]string{
		"records": {{"records", "create"}, {"records", "delete"}, {"records", "get"}, {"records", "list"}, {"records", "update"}, {"records", "upload"}},
		"roles":   {{"app-identity", "role", "add"}, {"app-identity", "role", "list"}, {"app-identity", "role", "remove"}},
	} {
		env := "only with --app-wide: the environment whose app-wide " + subject + " to reach (from envs list; default: multipaas.json's environmentId for the same application, else the application's default environment); refused without --app-wide, with or without --tenant, since an app-tenant already belongs to one environment"
		for _, command := range commands {
			help := fake.run(t, append(command, "--help")...)
			if help.exit != exitOK ||
				!regexp.MustCompile(`(?m)--env string\s+`+regexp.QuoteMeta(env)+`$`).MatchString(help.stdout) ||
				!regexp.MustCompile(`(?m)--tenant string\s+`+regexp.QuoteMeta(tenant)+`$`).MatchString(help.stdout) {
				t.Fatalf("%v --help: exit %d:\n%s", command, help.exit, help.stdout)
			}
		}
	}
}

func TestEnvHelpNamesMultipaasJSONsEnvironmentAsTheDefault(t *testing.T) {
	fake := signedInFake(t, fresh)
	env := "the environment's id (from envs list; default: multipaas.json's environmentId for the same application, else the application's default environment)"
	help := fake.run(t, "app-identity", "list", "--help")
	if help.exit != exitOK || !regexp.MustCompile(`(?m)--env string\s+`+regexp.QuoteMeta(env)+`$`).MatchString(help.stdout) {
		t.Fatalf("exit %d:\n%s", help.exit, help.stdout)
	}
}

func TestEnvWithoutAppWideIsRefusedNamingTheCommandsSubject(t *testing.T) {
	fake := signedInFake(t, fresh)
	for subject, args := range map[string][]string{
		"records": {"records", "list", "--app", "app-a-000", "--env", "env-default", "--entity", "entity-1", "--json"},
		"roles":   {"app-identity", "role", "add", "cid", "--role", "r", "--app", "app-a-000", "--env", "env-default", "--json"},
	} {
		got := fake.run(t, args...)
		assertFailure(t, got, exitRefused, "CLI_ERROR")
		if !strings.Contains(got.stdout, "--env needs --app-wide: an app-tenant's "+subject+" are reached with --tenant") {
			t.Fatalf("%s: stdout %s", subject, got.stdout)
		}
	}
	if len(fake.scopes) != 0 {
		t.Fatalf("sent %v", fake.scopes)
	}
}

func TestEmptyEnvRefusalDoesNotNameADefault(t *testing.T) {
	fake := signedInFake(t, fresh)
	got := fake.run(t, "app-identity", "list", "--app", "app-a-000", "--env", "", "--json")
	assertFailure(t, got, exitRefused, "CLI_ERROR")
	if !strings.Contains(got.stdout, "leave --env off for its default") {
		t.Fatalf("stdout %s", got.stdout)
	}
}

func TestEmptyEnvIsRefusedNotTheDefault(t *testing.T) {
	fake := signedInFake(t, fresh)
	commands := [][]string{
		{"tenants", "list", "--app", "app-a-000", "--env", "", "--json"},
		{"tenants", "create", "--app", "app-a-000", "--env", "", "--name", "Second", "--json"},
		{"records", "create", "--app", "app-a-000", "--env", "", "--app-wide", "--entity", "entity-1", "--data", "{}", "--json"},
		{"import", "create", "--app", "app-a-000", "--env", "", "--json"},
	}
	for _, args := range commands {
		got := fake.run(t, args...)
		assertFailure(t, got, exitRefused, "CLI_ERROR")
		if !strings.Contains(got.stdout, "--env is empty") {
			t.Fatalf("%v: stdout %s", args, got.stdout)
		}
	}
	if len(fake.scopes) != 0 || len(fake.mutations) != 0 {
		t.Fatalf("sent scopes %v, mutations %v", fake.scopes, fake.mutations)
	}
}

func TestEnvOfAnotherApplicationIsRefused(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.environments["app-a-001"] = []fakeEnv{{id: "env-other", name: "Default", isDefault: true}}
	commands := [][]string{
		{"tenants", "list", "--app", "app-a-000", "--env", "env-other", "--json"},
		{"tenants", "create", "--app", "app-a-000", "--env", "env-other", "--name", "Second", "--json"},
		{"records", "list", "--app", "app-a-000", "--env", "env-other", "--app-wide", "--entity", "entity-1", "--json"},
		{"import", "status", "--app", "app-a-000", "--env", "env-other", "--import", "import-1", "--json"},
	}
	for _, args := range commands {
		got := fake.run(t, args...)
		assertFailure(t, got, exitRefused, "NOT_FOUND")
		if !strings.Contains(got.stdout, "environment env-other is not an environment of application app-a-000") {
			t.Fatalf("%v: stdout %s", args, got.stdout)
		}
	}
	for _, scope := range fake.scopes {
		if strings.HasPrefix(scope, "env:") {
			t.Fatalf("sent %v", fake.scopes)
		}
	}
}

func TestTenantsCreateWithoutManageApplicationIsRefusedUnauthorized(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.noManageApp = true
	assertFailure(t, fake.run(t, "tenants", "create", "--app", "app-a-000", "--name", "Dev test", "--json"), exitRefused, "UNAUTHORIZED")
	if got := fake.run(t, "tenants", "list", "--app", "app-a-000", "--json"); compact(got.stdout) != `[{"id":"tenant-a","name":"Test"},{"id":"tenant-e","name":"Env tenant"}]` {
		t.Fatalf("a refused create changed the list: %s", got.stdout)
	}
}

func TestTenantsRetireRetiresOneAndListShowsItOnlyWhenAsked(t *testing.T) {
	fake := signedInFake(t, fresh)
	var created struct{ AppTenant appTenant }
	decode(t, fake.run(t, "tenants", "create", "--app", "app-a-000", "--env", "env-default", "--name", "Doomed", "--json").stdout, &created)
	id := created.AppTenant.ID
	fake.mutations = nil

	got := fake.run(t, "tenants", "retire", id, "--app", "app-a-000", "--env", "env-default", "--json")
	if compact(got.stdout) != `{"retired":true,"id":"`+id+`"}` {
		t.Fatalf("retire %d: %s", got.exit, got.stdout)
	}
	want := map[string]any{"input": map[string]any{"id": id}}
	if len(fake.mutations) != 1 || !reflect.DeepEqual(fake.mutations[0], want) {
		t.Fatalf("sent %v, want %v", fake.mutations, want)
	}
	if last := fake.scopes[len(fake.scopes)-1]; last != "env:env-default" {
		t.Fatalf("scope %q", last)
	}

	live := fake.run(t, "tenants", "list", "--app", "app-a-000", "--env", "env-default", "--json")
	if strings.Contains(live.stdout, id) {
		t.Fatalf("a retired app-tenant is listed: %s", live.stdout)
	}
	all := fake.run(t, "tenants", "list", "--app", "app-a-000", "--env", "env-default", "--include-retired", "--json")
	want2 := `[{"id":"tenant-a","name":"Test"},{"id":"tenant-e","name":"Env tenant"},{"id":"` + id + `","name":"Doomed","retiredAt":"2026-11-13T00:00:00Z"}]`
	if compact(all.stdout) != want2 {
		t.Fatalf("list --include-retired %s, want %s", all.stdout, want2)
	}
}

func TestTenantsRetireOfAMissingOrAlreadyRetiredTenantIsNotFound(t *testing.T) {
	fake := signedInFake(t, fresh)
	assertFailure(t, fake.run(t, "tenants", "retire", "tenant-unknown", "--app", "app-a-000", "--env", "env-default", "--json"), exitRefused, "NOT_FOUND")
	if got := fake.run(t, "tenants", "retire", "tenant-e", "--app", "app-a-000", "--env", "env-default", "--json"); got.exit != exitOK {
		t.Fatalf("first retire %d: %s", got.exit, got.stdout)
	}
	assertFailure(t, fake.run(t, "tenants", "retire", "tenant-e", "--app", "app-a-000", "--env", "env-default", "--json"), exitRefused, "NOT_FOUND")
}

func TestTenantsRetireWithoutManageIsUnauthorized(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.noManageApp = true
	assertFailure(t, fake.run(t, "tenants", "retire", "tenant-e", "--app", "app-a-000", "--env", "env-default", "--json"), exitRefused, "UNAUTHORIZED")
	if got := fake.run(t, "tenants", "list", "--app", "app-a-000", "--json"); !strings.Contains(got.stdout, "tenant-e") {
		t.Fatalf("a refused retire changed the list: %s", got.stdout)
	}
}

func TestTenantsDeleteSaysWhenTheDataIsDestroyed(t *testing.T) {
	fake := signedInFake(t, fresh)
	got := fake.run(t, "tenants", "delete", "tenant-e", "--app", "app-a-000", "--env", "env-default", "--json")
	if got.exit != exitOK || compact(got.stdout) != `{"deleted":true,"id":"tenant-e","destroysAt":"2026-12-15T12:00:00.000Z"}` {
		t.Fatalf("exit %d: %q", got.exit, got.stdout)
	}
	if got.stderr != "" {
		t.Fatalf("stderr %q", got.stderr)
	}
	assertFailure(t, fake.run(t, "tenants", "delete", "tenant-e", "--app", "app-a-000", "--env", "env-default", "--json"), exitRefused, "NOT_FOUND")
}

func TestTenantsDeletePrintsTheDestroyDate(t *testing.T) {
	fake := signedInFake(t, fresh)
	got := fake.run(t, "tenants", "delete", "tenant-e", "--app", "app-a-000", "--env", "env-default")
	if got.exit != exitOK || got.stdout != "app-tenant tenant-e is deleted; its members and tokens stop working now. Its data is destroyed on 2026-12-15\n" {
		t.Fatalf("exit %d: %q", got.exit, got.stdout)
	}
}

func TestTenantsDeleteSaysWhenTheDestroyDateIsUnknown(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.deleteNoDate = true
	asJSON := fake.run(t, "tenants", "delete", "tenant-e", "--app", "app-a-000", "--env", "env-default", "--json")
	if asJSON.exit != exitOK || compact(asJSON.stdout) != `{"deleted":true,"id":"tenant-e","destroysAt":null}` {
		t.Fatalf("exit %d: %q", asJSON.exit, asJSON.stdout)
	}
	human := fake.run(t, "tenants", "delete", "tenant-a", "--app", "app-a-000", "--env", "env-default")
	if human.exit != exitOK || human.stdout != "app-tenant tenant-a is deleted; its members and tokens stop working now. The server did not say when its data is destroyed\n" {
		t.Fatalf("exit %d: %q", human.exit, human.stdout)
	}
}

func TestTenantsDeleteFailsWhenTheAnswerNamesNoTenant(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.removeNoData = true
	for _, args := range [][]string{{"--json"}, {}} {
		got := fake.run(t, append([]string{"tenants", "delete", "tenant-e", "--app", "app-a-000", "--env", "env-default"}, args...)...)
		if got.exit != exitRefused || strings.Contains(got.stdout, `"deleted":true`) || strings.Contains(got.stdout, "is deleted") {
			t.Fatalf("%v: exit %d, want %d with no success output: %q", args, got.exit, exitRefused, got.stdout)
		}
	}
	var failure struct{ Error struct{ Code string } }
	decode(t, fake.run(t, "tenants", "delete", "tenant-e", "--app", "app-a-000", "--env", "env-default", "--json").stdout, &failure)
	if failure.Error.Code != "CLI_ERROR" {
		t.Fatalf("code %q, want CLI_ERROR", failure.Error.Code)
	}
}

func TestTenantsDeleteOfAMissingTenantIsNotFound(t *testing.T) {
	fake := signedInFake(t, fresh)
	assertFailure(t, fake.run(t, "tenants", "delete", "tenant-unknown", "--app", "app-a-000", "--env", "env-default", "--json"), exitRefused, "NOT_FOUND")
}

func TestTenantsDeleteWithoutManageIsUnauthorized(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.noManageApp = true
	assertFailure(t, fake.run(t, "tenants", "delete", "tenant-e", "--app", "app-a-000", "--env", "env-default", "--json"), exitRefused, "UNAUTHORIZED")
	if got := fake.run(t, "tenants", "list", "--app", "app-a-000", "--json"); !strings.Contains(got.stdout, "tenant-e") {
		t.Fatalf("a refused delete changed the list: %s", got.stdout)
	}
}

func TestTenantsListIncludeDeletedShowsBothDates(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.run(t, "tenants", "delete", "tenant-e", "--app", "app-a-000", "--env", "env-default", "--json")
	asJSON := fake.run(t, "tenants", "list", "--app", "app-a-000", "--env", "env-default", "--include-deleted", "--json")
	want := `[{"id":"tenant-a","name":"Test"},{"id":"tenant-e","name":"Env tenant","deletedAt":"2026-11-15T12:00:00.000Z","destroysAt":"2026-12-15T12:00:00.000Z"}]`
	if asJSON.exit != exitOK || compact(asJSON.stdout) != want || asJSON.stderr != "" {
		t.Fatalf("exit %d, stdout %s, stderr %q, want %s", asJSON.exit, asJSON.stdout, asJSON.stderr, want)
	}
	human := fake.run(t, "tenants", "list", "--app", "app-a-000", "--env", "env-default", "--include-deleted")
	for _, line := range []string{"NAME", "DELETED", "DESTROYED ON", "Env tenant", "2026-11-15", "2026-12-15"} {
		if !strings.Contains(human.stdout, line) {
			t.Fatalf("table lacks %q: %q", line, human.stdout)
		}
	}
	live := fake.run(t, "tenants", "list", "--app", "app-a-000", "--env", "env-default", "--json")
	if strings.Contains(live.stdout, "tenant-e") {
		t.Fatalf("a deleted app-tenant is listed without the flag: %s", live.stdout)
	}
}

func TestTenantsRetireIsDeprecatedButUnchanged(t *testing.T) {
	fake := signedInFake(t, fresh)
	got := fake.run(t, "tenants", "retire", "tenant-e", "--app", "app-a-000", "--env", "env-default", "--json")
	if got.exit != exitOK || compact(got.stdout) != `{"retired":true,"id":"tenant-e"}` {
		t.Fatalf("exit %d: %q", got.exit, got.stdout)
	}
	if !strings.Contains(got.stderr, `"tenants retire" is deprecated: use "tenants delete" instead`) {
		t.Fatalf("stderr %q", got.stderr)
	}
	help := fake.run(t, "tenants", "--help")
	if strings.Contains(help.stdout, "retire") || !strings.Contains(help.stdout, "delete") {
		t.Fatalf("help %q", help.stdout)
	}
}

func TestTenantsListIncludeRetiredIsDeprecatedButUnchanged(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.run(t, "tenants", "delete", "tenant-e", "--app", "app-a-000", "--env", "env-default", "--json")
	got := fake.run(t, "tenants", "list", "--app", "app-a-000", "--env", "env-default", "--include-retired", "--json")
	want := `[{"id":"tenant-a","name":"Test"},{"id":"tenant-e","name":"Env tenant","retiredAt":"2026-11-15T12:00:00.000Z"}]`
	if got.exit != exitOK || compact(got.stdout) != want {
		t.Fatalf("exit %d: %s, want %s", got.exit, got.stdout, want)
	}
	if !strings.Contains(got.stderr, `"--include-retired" is deprecated: use "--include-deleted" instead`) {
		t.Fatalf("stderr %q", got.stderr)
	}
}

func TestTenantsCreateForAnApplicationYouCannotReachIsNotFoundAndSendsNothing(t *testing.T) {
	fake := signedInFake(t, fresh)
	assertFailure(t, fake.run(t, "tenants", "create", "--app", "app-unknown", "--name", "Dev test", "--json"), exitRefused, "NOT_FOUND")
	if len(fake.mutations) != 0 {
		t.Fatalf("sent %v", fake.mutations)
	}
}

func TestAppsCreateMakesOneInYourOnlyClientsScopeAndListShowsIt(t *testing.T) {
	fake := signedInFake(t, fresh)
	got := fake.run(t, "apps", "create", "--name", "Orders", "--json")
	if got.exit != exitOK {
		t.Fatalf("exit %d: %s", got.exit, got.stdout)
	}
	if compact(got.stdout) != `{"application":{"clientId":"client-a","clientName":"Acme","id":"app-new-102","name":"Orders"}}` {
		t.Fatalf("stdout %s", got.stdout)
	}
	want := map[string]any{"input": map[string]any{"name": "Orders"}}
	if len(fake.mutations) != 1 || !reflect.DeepEqual(fake.mutations[0], want) {
		t.Fatalf("sent %v, want %v", fake.mutations, want)
	}
	if last := fake.scopes[len(fake.scopes)-1]; last != "client-a" {
		t.Fatalf("scope %q", last)
	}
	var apps []app
	decode(t, fake.run(t, "apps", "list", "--json").stdout, &apps)
	if !slices.Contains(apps, app{ClientID: "client-a", ClientName: "Acme", ID: "app-new-102", Name: "Orders"}) {
		t.Fatalf("apps list does not show the new application: %d apps", len(apps))
	}
}

func TestAppsCreateWithMoreThanOneClientNeedsClientAndThenUsesIt(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.entitlements = append(fake.entitlements, entitlement{clientID: "client-c", clientName: "Gamma"})
	refused := fake.run(t, "apps", "create", "--name", "Orders", "--json")
	assertFailure(t, refused, exitRefused, "CLIENT_REQUIRED")
	if !strings.Contains(refused.stdout, "client-a (Acme)") || !strings.Contains(refused.stdout, "client-c (Gamma)") || strings.Contains(refused.stdout, "client-b") {
		t.Fatalf("the refusal should name exactly the client-level clients: %s", refused.stdout)
	}
	if len(fake.mutations) != 0 {
		t.Fatalf("sent %v", fake.mutations)
	}
	got := fake.run(t, "apps", "create", "--client", "client-c", "--name", "Orders")
	if got.exit != exitOK || got.stdout != "application app-new-1 \"Orders\" in Gamma\n" {
		t.Fatalf("exit %d, stdout %q, stderr %s", got.exit, got.stdout, got.stderr)
	}
	if last := fake.scopes[len(fake.scopes)-1]; last != "client-c" {
		t.Fatalf("scope %q", last)
	}
}

func TestAppsCreateInAClientYouCannotCreateInIsNotFoundAndSendsNothing(t *testing.T) {
	fake := signedInFake(t, fresh)
	outcomes := []string{}
	for _, clientID := range []string{"client-b", "client-unknown"} {
		got := fake.run(t, "apps", "create", "--client", clientID, "--name", "Orders", "--json")
		outcomes = append(outcomes, fmt.Sprintf("%s:%d:%s", clientID, got.exit, compact(got.stdout)))
	}
	fake.entitlements = fake.entitlements[1:]
	got := fake.run(t, "apps", "create", "--name", "Orders", "--json")
	outcomes = append(outcomes, fmt.Sprintf("none:%d:%s", got.exit, compact(got.stdout)))
	want := []string{
		`client-b:1:{"error":{"code":"NOT_FOUND","message":"no client client-b you can create applications in"}}`,
		`client-unknown:1:{"error":{"code":"NOT_FOUND","message":"no client client-unknown you can create applications in"}}`,
		`none:1:{"error":{"code":"NOT_FOUND","message":"no client you can create applications in"}}`,
	}
	if strings.Join(outcomes, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(outcomes, "\n"), strings.Join(want, "\n"))
	}
	if len(fake.mutations) != 0 {
		t.Fatalf("sent %v", fake.mutations)
	}
}

func TestAppsCreateWithoutCreatePermissionIsRefusedUnauthorized(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.noCreateApp = true
	assertFailure(t, fake.run(t, "apps", "create", "--name", "Orders", "--json"), exitRefused, "UNAUTHORIZED")
	var apps []app
	decode(t, fake.run(t, "apps", "list", "--json").stdout, &apps)
	if len(apps) != 102 {
		t.Fatalf("a refused create changed the list: %d apps", len(apps))
	}
}

func TestAppsDeleteSendsItInItsClientsScopeAndListDropsIt(t *testing.T) {
	fake := signedInFake(t, fresh)
	got := fake.run(t, "apps", "delete", "app-a-000", "--json")
	if got.exit != exitOK || compact(got.stdout) != `{"deleted":true,"id":"app-a-000","destroysAt":"2026-12-15T12:00:00.000Z"}` {
		t.Fatalf("exit %d: %q", got.exit, got.stdout)
	}
	want := map[string]any{"input": map[string]any{"id": "app-a-000"}}
	if len(fake.mutations) != 1 || !reflect.DeepEqual(fake.mutations[0], want) {
		t.Fatalf("sent %v, want %v", fake.mutations, want)
	}
	if last := fake.scopes[len(fake.scopes)-1]; last != "client-a" {
		t.Fatalf("scope %q, want client-a", last)
	}
	var apps []app
	decode(t, fake.run(t, "apps", "list", "--json").stdout, &apps)
	if slices.ContainsFunc(apps, func(a app) bool { return a.ID == "app-a-000" }) {
		t.Fatalf("apps list still shows the deleted application")
	}
	assertFailure(t, fake.run(t, "apps", "delete", "app-a-000", "--json"), exitRefused, "NOT_FOUND")
	if len(fake.mutations) != 1 {
		t.Fatalf("a second delete sent %d more mutations, want none", len(fake.mutations)-1)
	}
}

func TestAppsDeleteOfAnAppInAnotherClientUsesThatClientsScope(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.entitlements = append(fake.entitlements, entitlement{clientID: "client-c", clientName: "Gamma"})
	fake.apps["client-c"] = []fakeRow{{id: "app-c", name: "Ledger"}}
	got := fake.run(t, "apps", "delete", "app-c", "--json")
	if got.exit != exitOK || compact(got.stdout) != `{"deleted":true,"id":"app-c","destroysAt":"2026-12-15T12:00:00.000Z"}` {
		t.Fatalf("exit %d: %q", got.exit, got.stdout)
	}
	if last := fake.scopes[len(fake.scopes)-1]; last != "client-c" {
		t.Fatalf("scope %q, want client-c", last)
	}
}

func TestAppsDeletePrintsTheDestroyDateOrSaysItIsUnknown(t *testing.T) {
	fake := signedInFake(t, fresh)
	dated := fake.run(t, "apps", "delete", "app-a-000")
	if dated.exit != exitOK || dated.stdout != "application app-a-000 is deleted, with its app-tenants and their members. Its data is destroyed on 2026-12-15\n" {
		t.Fatalf("exit %d: %q", dated.exit, dated.stdout)
	}
	fake.deleteNoDate = true
	asJSON := fake.run(t, "apps", "delete", "app-a-001", "--json")
	if asJSON.exit != exitOK || compact(asJSON.stdout) != `{"deleted":true,"id":"app-a-001","destroysAt":null}` {
		t.Fatalf("exit %d: %q", asJSON.exit, asJSON.stdout)
	}
	human := fake.run(t, "apps", "delete", "app-a-002")
	if human.exit != exitOK || human.stdout != "application app-a-002 is deleted, with its app-tenants and their members. The server did not say when its data is destroyed\n" {
		t.Fatalf("exit %d: %q", human.exit, human.stdout)
	}
}

func TestAppsDeleteOfAnAppYouCannotReachIsNotFoundAndSendsNothing(t *testing.T) {
	fake := signedInFake(t, fresh)
	assertFailure(t, fake.run(t, "apps", "delete", "app-unknown", "--json"), exitRefused, "NOT_FOUND")
	if len(fake.mutations) != 0 {
		t.Fatalf("sent %v for an application no entitlement reaches", fake.mutations)
	}
}

func TestAppsDeleteWithoutManageIsUnauthorizedAndKeepsTheApp(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.noManageApp = true
	assertFailure(t, fake.run(t, "apps", "delete", "app-a-000", "--json"), exitRefused, "UNAUTHORIZED")
	var apps []app
	decode(t, fake.run(t, "apps", "list", "--json").stdout, &apps)
	if !slices.ContainsFunc(apps, func(a app) bool { return a.ID == "app-a-000" }) {
		t.Fatalf("a refused delete removed the application from the list")
	}
}

func TestAppsDeleteFailsWhenTheAnswerNamesNoApplication(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.removeNoData = true
	for _, args := range [][]string{{"--json"}, {}} {
		got := fake.run(t, append([]string{"apps", "delete", "app-a-000"}, args...)...)
		if got.exit != exitRefused || strings.Contains(got.stdout, `"deleted":true`) || strings.Contains(got.stdout, "is deleted") {
			t.Fatalf("%v: exit %d, want %d with no success output: %q", args, got.exit, exitRefused, got.stdout)
		}
	}
	var failure struct{ Error struct{ Code string } }
	decode(t, fake.run(t, "apps", "delete", "app-a-000", "--json").stdout, &failure)
	if failure.Error.Code != "CLI_ERROR" {
		t.Fatalf("code %q, want CLI_ERROR", failure.Error.Code)
	}
}

func TestAScopeTheServerRefusesIsExitOneWithItsCode(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.entitlements = append(fake.entitlements, entitlement{clientID: "client-gone", clientName: "Gone"})
	fake.refused["client-gone"] = true
	assertFailure(t, fake.run(t, "apps", "list", "--json"), exitRefused, "UNAUTHORIZED")
	if fake.refreshes != 1 {
		t.Fatalf("%d refreshes; an UNAUTHORIZED is retried once after a refresh", fake.refreshes)
	}
}

func TestLogoutRevokesTheChainAndForgetsOnlyThatAPIURL(t *testing.T) {
	fake := signedInFake(t, fresh)
	writeCredentialsForTest(t, "https://api.other.example", credential{AccessToken: "a", RefreshToken: "r", ExpiresAt: time.Now().Add(time.Hour)})
	refresh := readCredentials(t)[fake.server.URL].RefreshToken
	result := fake.run(t, "logout", "--json")
	if result.exit != exitOK || compact(result.stdout) != `{"profile":null,"signedOut":true}` {
		t.Fatalf("exit %d: %s", result.exit, result.stdout)
	}
	if len(fake.revokes) != 1 || fake.revokes[0].Get("token") != refresh || fake.revokes[0].Get("client_id") != developerClientID {
		t.Fatalf("revokes %v", fake.revokes)
	}
	if creds := readCredentials(t); len(creds) != 1 || creds["https://api.other.example"].AccessToken != "a" {
		t.Fatalf("credentials after logout: %+v", creds)
	}
	assertFailure(t, fake.run(t, "whoami", "--json"), exitSignedOut, "NOT_SIGNED_IN")
	if again := fake.run(t, "logout", "--json"); again.exit != exitOK || len(fake.revokes) != 1 {
		t.Fatalf("second logout: exit %d, %d revokes", again.exit, len(fake.revokes))
	}
}

func TestARequestTheServerNeverAnswersTimesOut(t *testing.T) {
	fake := signedInFake(t, expired)
	fake.hangToken = true
	defer func(was time.Duration) { requestTimeout = was }(requestTimeout)
	requestTimeout = 200 * time.Millisecond
	done := make(chan result, 1)
	go func() { done <- fake.run(t, "whoami", "--json") }()
	select {
	case got := <-done:
		assertFailure(t, got, exitRefused, "CLI_ERROR")
	case <-time.After(10 * time.Second):
		t.Fatal("whoami was still waiting for a server that never answers")
	}
	if _, ok := readCredentials(t)[fake.server.URL]; !ok {
		t.Fatal("a refresh that timed out removed the tokens")
	}
}

func TestAUserWithoutANameIsReportedWithANullName(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.nameless = true
	got := fake.run(t, "whoami", "--json")
	if got.exit != exitOK || compact(got.stdout) != `{"user":{"id":"user-1","email":"dev@example.com","name":null},"profile":null}` {
		t.Fatalf("exit %d: %s", got.exit, got.stdout)
	}
	fake.nameless = false
	if named := fake.run(t, "whoami", "--json"); compact(named.stdout) != `{"user":{"id":"user-1","email":"dev@example.com","name":"Dev"},"profile":null}` {
		t.Fatalf("a named user: %s", named.stdout)
	}
}

func TestARedirectIsNeverFollowed(t *testing.T) {
	fake := signedInFake(t, expired)
	var received atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { received.Add(1) }))
	defer target.Close()
	fake.redirectTo = target.URL
	assertFailure(t, fake.run(t, "whoami", "--json"), exitRefused, "CLI_ERROR")
	if received.Load() != 0 {
		t.Fatalf("the redirect target received %d requests", received.Load())
	}
	if _, ok := readCredentials(t)[fake.server.URL]; !ok {
		t.Fatal("a refused redirect removed the tokens")
	}
}

func TestACallbackWithAnotherStateIsRefused(t *testing.T) {
	fake := signedOutFake(t)
	foreign := make(chan int, 1)
	open := func(authorize string) error {
		go func() {
			parsed, _ := url.Parse(authorize)
			status := 0
			response, err := http.Get(parsed.Query().Get("redirect_uri") + "?code=forged&state=not-this-sign-in")
			if err == nil {
				status = response.StatusCode
				_ = response.Body.Close()
			}
			foreign <- status
			_ = browse(authorize)
		}()
		return nil
	}
	got := fake.runWith(t, open, "login", "--json")
	if got.exit != exitOK || readCredentials(t)[fake.server.URL].AccessToken == "" {
		t.Fatalf("a forged callback broke the sign-in: exit %d: %s", got.exit, got.stdout)
	}
	if status := <-foreign; status != http.StatusNotFound {
		t.Fatalf("a callback with another state got HTTP %d, want 404", status)
	}
}

func TestTheSignedInPageIsDeliveredBeforeTheListenerStops(t *testing.T) {
	fake := signedOutFake(t)
	pages := make(chan string, 1)
	open := func(authorize string) error {
		go func() {
			body := ""
			response, err := http.Get(authorize)
			if err == nil {
				data, _ := io.ReadAll(response.Body)
				body = string(data)
				_ = response.Body.Close()
			}
			pages <- body
		}()
		return nil
	}
	got := fake.runWith(t, open, "login", "--json")
	if got.exit != exitOK {
		t.Fatalf("exit %d: %s", got.exit, got.stdout)
	}
	if page := <-pages; !strings.Contains(page, "Signed in to MultiPaaS. You can close this tab.") {
		t.Fatalf("the browser was left with %q", page)
	}
}

func TestLogoutForgetsTheTokensEvenWhenTheServerCannotRevokeThem(t *testing.T) {
	fake := signedInFake(t, fresh)
	writeCredentialsForTest(t, "https://api.other.example", credential{AccessToken: "a", RefreshToken: "r", ExpiresAt: time.Now().Add(time.Hour)})
	fake.failRevoke = true
	got := fake.run(t, "logout", "--json")
	assertFailure(t, got, exitRefused, "REVOKE_FAILED")
	if !strings.Contains(got.stdout, "signed out on this machine") {
		t.Fatalf("the error does not say the tokens were forgotten locally: %s", got.stdout)
	}
	if creds := readCredentials(t); len(creds) != 1 || creds["https://api.other.example"].AccessToken != "a" {
		t.Fatalf("credentials after a failed revoke: %+v", creds)
	}
}

func TestAnAPIURLThatIsNotAnAPIHostIsRefusedBeforeAnyRequest(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var stdout, stderr bytes.Buffer
	exit := run([]string{"whoami", "--json"}, environment{
		stdout: &stdout, stderr: &stderr, version: "0.1.0", apiURL: "http://api.example.test", origins: originsFor, openBrowser: openBrowser,
	})
	assertFailure(t, result{exit: exit, stdout: stdout.String()}, exitRefused, "INVALID_API_URL")
}

func TestOriginsForDerivesWebappAPIFromTheAPIURL(t *testing.T) {
	outcomes := []string{}
	for _, apiURL := range []string{
		"", "https://api.example.test", "https://api.example.test/", "https://api.a.b.example.test",
		"http://api.example.test", "https://example.test", "https://webapp-api.example.test", "https://api.", "https://apix.example.test",
		"https://api.example.test/graphql", "https://api.example.test:8443", "https://api.example.test:", "https://api.example.test/#", "https://api.example.test#", "https://api..example.test", "https://api.example.test.", "https://api.example.test..", "https://api.example.test?x=1", "https://api.example.test?", "https://api.example.test#x",
		"https://user:pass@api.example.test", "api.example.test", "https://api.example.test:notaport", "%",
	} {
		hosts, err := originsFor(apiURL)
		outcomes = append(outcomes, fmt.Sprintf("%s=%s %s %v", apiURL, hosts.api, hosts.webappAPI, err != nil))
	}
	want := []string{
		"=https://api.multipaas.com https://webapp-api.multipaas.com false",
		"https://api.example.test=https://api.example.test https://webapp-api.example.test false",
		"https://api.example.test/=https://api.example.test https://webapp-api.example.test false",
		"https://api.a.b.example.test=https://api.a.b.example.test https://webapp-api.a.b.example.test false",
		"http://api.example.test=  true", "https://example.test=  true", "https://webapp-api.example.test=  true",
		"https://api.=  true", "https://apix.example.test=  true", "https://api.example.test/graphql=  true",
		"https://api.example.test:8443=  true", "https://api.example.test:=  true", "https://api.example.test/#=  true", "https://api.example.test#=  true",
		"https://api..example.test=  true", "https://api.example.test.=  true", "https://api.example.test..=  true",
		"https://api.example.test?x=1=  true", "https://api.example.test?=  true", "https://api.example.test#x=  true",
		"https://user:pass@api.example.test=  true", "api.example.test=  true", "https://api.example.test:notaport=  true", "%=  true",
	}
	if strings.Join(outcomes, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s", strings.Join(outcomes, "\n"))
	}
}

func TestCredentialsForOneAPIURLAreNotUsedForAnother(t *testing.T) {
	signedIn := signedInFake(t, fresh)
	other := newFakeMultiPaaS(t)
	assertFailure(t, other.run(t, "whoami", "--json"), exitSignedOut, "NOT_SIGNED_IN")
	if len(other.scopes) != 0 || other.refreshes != 0 || len(other.revokes) != 0 {
		t.Fatalf("the other URL was sent a token: %d GraphQL, %d refresh, %d revoke", len(other.scopes), other.refreshes, len(other.revokes))
	}
	if got := signedIn.run(t, "whoami", "--json"); got.exit != exitOK {
		t.Fatalf("the signed-in URL lost its sign-in: %d %s", got.exit, got.stdout)
	}
}

func TestAppsListPrintsATableWithoutJSON(t *testing.T) {
	fake := signedInFake(t, fresh)
	result := fake.run(t, "apps", "list")
	if result.exit != exitOK || !regexp.MustCompile(`(?m)^CLIENT\s+NAME\s+ID$`).MatchString(result.stdout) ||
		!regexp.MustCompile(`(?m)^Beta\s+Orders\s+app-b$`).MatchString(result.stdout) {
		t.Fatalf("exit %d:\n%s", result.exit, result.stdout)
	}
}

type result struct {
	exit           int
	stdout, stderr string
}

// run drives the real entry point against the fake, with a browser that follows every redirect.
func (f *fakeMultiPaaS) run(t *testing.T, args ...string) result {
	return f.runWith(t, browse, args...)
}

func (f *fakeMultiPaaS) runAs(t *testing.T, version string, args ...string) result {
	return f.drive(t, version, browse, "", args)
}

// runWithStdin is run with stdin as the command's standard input.
func (f *fakeMultiPaaS) runWithStdin(t *testing.T, stdin string, args ...string) result {
	return f.drive(t, "0.1.0", browse, stdin, args)
}

// runWith uses open as the browser; when it fails the test opens the URL login printed, as a person would.
func (f *fakeMultiPaaS) runWith(t *testing.T, open func(string) error, args ...string) result {
	return f.drive(t, "0.1.0", open, "", args)
}

func (f *fakeMultiPaaS) drive(t *testing.T, version string, open func(string) error, stdin string, args []string) result {
	t.Helper()
	var stdout bytes.Buffer
	stderr := &urlWatcher{}
	exit := run(args, environment{
		stdout: &stdout, stderr: stderr, stdin: strings.NewReader(stdin), version: version, origins: f.origins, profile: f.profile,
		clientID: f.envClientID, clientSecret: f.envClientSecret,
		openBrowser: func(url string) error {
			if err := open(url); err != nil {
				return browse(stderr.printedURL())
			}
			return nil
		},
	})
	return result{exit: exit, stdout: stdout.String(), stderr: stderr.String()}
}

// browse is the person at the browser: it follows authorize to the loopback callback.
func browse(url string) error {
	go func() {
		response, err := http.Get(url)
		if err == nil {
			_ = response.Body.Close()
		}
	}()
	return nil
}

// urlWatcher is stderr, remembering the authorize URL login prints.
type urlWatcher struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (w *urlWatcher) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *urlWatcher) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func (w *urlWatcher) printedURL() string {
	return regexp.MustCompile(`http://\S+/oauth/authorize\?\S+`).FindString(w.String())
}

func signedOutFake(t *testing.T) *fakeMultiPaaS {
	t.Setenv("HOME", t.TempDir())
	return newFakeMultiPaaS(t)
}

const (
	fresh   = false
	expired = true
)

// signedInFake is a fake with one client-level and one app-tenant-level entitlement, signed in to
// the fake, with the saved access token already past its expiry when expiredToken is set.
func signedInFake(t *testing.T, expiredToken bool) *fakeMultiPaaS {
	fake := signedOutFake(t)
	seedEntitlements(fake)
	if got := fake.run(t, "login", "--json"); got.exit != exitOK {
		t.Fatalf("sign-in for the test failed: %d %s", got.exit, got.stdout)
	}
	if expiredToken {
		saved := readCredentials(t)[fake.server.URL]
		saved.ExpiresAt = time.Now().Add(-time.Second)
		writeCredentialsForTest(t, fake.server.URL, saved)
	}
	fake.scopes, fake.refreshes = nil, 0
	return fake
}

// seedEntitlements gives fake one client-level and one app-tenant-level entitlement and the apps, tenants and
// environments they reach.
func seedEntitlements(fake *fakeMultiPaaS) {
	fake.entitlements = []entitlement{
		{clientID: "client-a", clientName: "Acme"},
		{clientID: "client-b", clientName: "Beta", applicationID: "app-b", appTenantID: "tenant-b"},
	}
	for i := range 101 {
		id := fmt.Sprintf("app-a-%03d", i)
		fake.apps["client-a"] = append(fake.apps["client-a"], fakeRow{id: id, name: "App " + id})
	}
	fake.tenants["app-a-000"] = []fakeRow{{id: "tenant-a", name: "Test"}}
	fake.environments["app-a-000"] = []fakeEnv{{id: "env-default", name: "Default", isDefault: true}}
	fake.envTenants["env-default"] = []fakeRow{{id: "tenant-e", name: "Env tenant"}}
	fake.tenants["app-b"] = []fakeRow{{id: "tenant-b", name: "Beta test"}}
	fake.scopedApps["tenant-b"] = fakeRow{id: "app-b", name: "Orders"}
}

// deployerFake is signedInFake's data with no one signed in, and a deployer the CLI runs as.
func deployerFake(t *testing.T) *fakeMultiPaaS {
	fake := signedOutFake(t)
	seedEntitlements(fake)
	fake.deployerID, fake.deployerSecret = "deployer-1", "deployer-secret"
	fake.envClientID, fake.envClientSecret = fake.deployerID, fake.deployerSecret
	return fake
}

func TestDeployerCreatesAnEnvironmentWithoutASavedSignIn(t *testing.T) {
	fake := deployerFake(t)
	got := fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "pr-7", "--json")
	if got.exit != exitOK {
		t.Fatalf("exit %d: %s %s", got.exit, got.stdout, got.stderr)
	}
	if fake.scopes[len(fake.scopes)-1] != "app:app-a-000" || fake.deployerMints != 1 {
		t.Fatalf("scopes %v, mints %d", fake.scopes, fake.deployerMints)
	}
	if _, err := os.Stat(credentialsPath(t)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("credentials file: %v", err)
	}
}

func TestDeployerMintsAgainOnceWhenItsTokenIsRefused(t *testing.T) {
	fake := deployerFake(t)
	fake.refuseFirstDeployerToken = true
	if got := fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "pr-8", "--json"); got.exit != exitOK {
		t.Fatalf("exit %d: %s", got.exit, got.stdout)
	}
	if fake.deployerMints != 2 {
		t.Fatalf("mints %d", fake.deployerMints)
	}
}

func TestDeployerNeedsBothVariables(t *testing.T) {
	fake := deployerFake(t)
	fake.envClientSecret = ""
	assertFailure(t, fake.run(t, "envs", "list", "--app", "app-a-000", "--json"), exitRefused, "DEPLOYER_CREDENTIALS_INCOMPLETE")
}

func TestLoginAndLogoutAreRefusedForADeployer(t *testing.T) {
	fake := deployerFake(t)
	assertFailure(t, fake.run(t, "login", "--json"), exitRefused, "DEPLOYER")
	assertFailure(t, fake.run(t, "logout", "--json"), exitRefused, "DEPLOYER")
}

func TestDeployerWithAWrongSecretIsRefused(t *testing.T) {
	fake := deployerFake(t)
	fake.envClientSecret = "wrong"
	assertFailure(t, fake.run(t, "envs", "list", "--app", "app-a-000", "--json"), exitRefused, "invalid_client")
}

func assertFailure(t *testing.T, got result, exit int, code string) {
	t.Helper()
	var failure struct{ Error cliError }
	decode(t, got.stdout, &failure)
	if got.exit != exit || failure.Error.Code != code {
		t.Fatalf("exit %d code %q, want %d %q: %s", got.exit, failure.Error.Code, exit, code, got.stdout)
	}
}

func decode(t *testing.T, stdout string, into any) {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(stdout))
	if err := decoder.Decode(into); err != nil || decoder.More() {
		t.Fatalf("stdout is not exactly one JSON document (%v): %s", err, stdout)
	}
}

func compact(stdout string) string {
	var out bytes.Buffer
	_ = json.Compact(&out, []byte(stdout))
	return out.String()
}

func credentialsPath(t *testing.T) string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "multipaas", "credentials.json")
}

func readCredentials(t *testing.T) credentialFile {
	t.Helper()
	creds := credentialFile{}
	data, err := os.ReadFile(credentialsPath(t))
	if err == nil {
		err = json.Unmarshal(data, &creds)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return creds
}

func writeCredentialsForTest(t *testing.T, apiURL string, saved credential) {
	t.Helper()
	if err := updateCredentials(func(creds credentialFile) error { creds[apiURL] = saved; return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestDeployersCreateListThenRetire(t *testing.T) {
	fake := signedInFake(t, fresh)
	created := fake.run(t, "deployers", "create", "--app", "app-a-000", "--name", "CI", "--json")
	if compact(created.stdout) != `{"deployer":{"id":"deployer-1","name":"CI","lastFour":"abcd","createdAt":"2026-11-08T00:00:00Z","lastUsedAt":null},"secret":"secret-abcd"}` {
		t.Fatalf("create %d %s", created.exit, created.stdout)
	}
	listed := fake.run(t, "deployers", "list", "--app", "app-a-000", "--json")
	if !strings.Contains(listed.stdout, `"id": "deployer-1"`) || strings.Contains(listed.stdout, "secret-abcd") {
		t.Fatalf("list %s", listed.stdout)
	}
	if got := fake.run(t, "deployers", "retire", "--app", "app-a-000", "--id", "deployer-1", "--json"); compact(got.stdout) != `{"id":"deployer-1","retired":true}` {
		t.Fatalf("retire %d %s", got.exit, got.stdout)
	}
	assertFailure(t, fake.run(t, "deployers", "retire", "--app", "app-a-000", "--id", "deployer-1", "--json"), exitRefused, "NOT_FOUND")
}

func TestDeployerGivesAnAppIdentityARoleInAnAppTenantByItsNamedScope(t *testing.T) {
	fake := projectFake(t)
	fake.run(t, "app-identity", "create", "--app", "app-a-000", "--name", "nightly sync", "--json")
	fake.run(t, "roles", "create", "--app", "app-a-000", "--key", "sync", "--name", "Sync job", "--json")
	fake.deployerID, fake.deployerSecret = "deployer-1", "deployer-secret"
	fake.envClientID, fake.envClientSecret = fake.deployerID, fake.deployerSecret
	fake.scopes = nil

	got := fake.run(t, "app-identity", "role", "add", "app-identity-1", "--role", "sync", "--app", "app-a-000", "--tenant", "tenant-a", "--json")

	if got.exit != exitOK {
		t.Fatalf("exit %d: %s %s", got.exit, got.stdout, got.stderr)
	}
	if len(fake.scopes) == 0 || slices.Compact(slices.Clone(fake.scopes))[0] != "tenant:tenant-a" || len(slices.Compact(slices.Clone(fake.scopes))) != 1 {
		t.Fatalf("scopes %v", fake.scopes)
	}
}

func TestDeployerNotFoundCarriesNoProfileHint(t *testing.T) {
	fake := deployerFake(t)

	got := fake.run(t, "envs", "remove", "--app", "app-a-000", "--env", "env-missing", "--profile", "work", "--json")

	assertFailure(t, got, exitRefused, "NOT_FOUND")
	if strings.Contains(got.stdout, "profile") {
		t.Fatalf("hint on a deployer: %s", got.stdout)
	}
}
