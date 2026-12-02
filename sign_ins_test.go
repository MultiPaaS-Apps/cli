package main

import (
	"reflect"
	"strings"
	"testing"
)

func signInsFake(t *testing.T) *fakeMultiPaaS {
	fake := projectFake(t)
	client := map[string]any{"id": "oauth-client-1", "name": "Web"}
	fake.signIns = []map[string]any{
		{"id": "token-3", "status": "active", "startedAt": "2026-12-02T10:00:00.000Z", "endedAt": nil, "endReason": nil, "oauthClient": client,
			"tokens": []any{
				map[string]any{"id": "token-3", "issuedAt": "2026-12-02T10:00:00.000Z", "expiresAt": "2026-12-09T10:00:00.000Z", "revokedAt": nil, "revokedReason": nil},
			}},
		{"id": "token-1", "status": "revoked", "startedAt": "2026-12-01T10:00:00.000Z", "endedAt": "2026-12-01T11:00:00.000Z", "endReason": "reuse_detected", "oauthClient": client,
			"tokens": []any{
				map[string]any{"id": "token-1", "issuedAt": "2026-12-01T10:00:00.000Z", "expiresAt": "2026-12-08T10:00:00.000Z", "revokedAt": "2026-12-01T10:30:00.000Z", "revokedReason": "rotated"},
				map[string]any{"id": "token-2", "issuedAt": "2026-12-01T10:30:00.000Z", "expiresAt": "2026-12-08T10:00:00.000Z", "revokedAt": "2026-12-01T11:00:00.000Z", "revokedReason": "reuse_detected"},
			}},
	}
	return fake
}

func TestSignInsSendsTheTenantAndEmailAndPrintsEachChainWithWhyItEnded(t *testing.T) {
	fake := signInsFake(t)
	got := fake.run(t, "sign-ins", "--app", "app-a-000", "--tenant", "tenant-a", "--email", "ann@example.com")
	if got.exit != exitOK {
		t.Fatalf("exit %d: %s", got.exit, got.stdout)
	}
	want := map[string]any{"appTenantId": "tenant-a", "email": "ann@example.com"}
	if len(fake.signInVariables) != 1 || !reflect.DeepEqual(fake.signInVariables[0], want) {
		t.Fatalf("sent %v, want %v", fake.signInVariables, want)
	}
	if last := fake.scopes[len(fake.scopes)-1]; last != "client-a/app-a-000" {
		t.Fatalf("scope %q", last)
	}
	for _, line := range []string{
		`sign-in token-3 through "Web" (oauth-client-1)`,
		"started 2026-12-02T10:00:00.000Z, active\n",
		`sign-in token-1 through "Web" (oauth-client-1)`,
		"started 2026-12-01T10:00:00.000Z, revoked at 2026-12-01T11:00:00.000Z: reuse_detected\n",
		"TOKEN",
	} {
		if !strings.Contains(got.stdout, line) {
			t.Fatalf("output lacks %q:\n%s", line, got.stdout)
		}
	}
	for _, token := range [][]string{{"token-1", "2026-12-01T10:30:00.000Z", "rotated"}, {"token-2", "2026-12-01T11:00:00.000Z", "reuse_detected"}} {
		if !rowHas(got.stdout, token) {
			t.Fatalf("no token row with %v:\n%s", token, got.stdout)
		}
	}
	if strings.Index(got.stdout, "token-3") > strings.Index(got.stdout, "sign-in token-1") {
		t.Fatalf("not in the order the server gave:\n%s", got.stdout)
	}
}

func TestSignInsTakesTheTenantFromTheProjectAndJSONPrintsTheQueryResult(t *testing.T) {
	fake := signInsFake(t)
	fake.run(t, "init", "--app", "app-a-000", "--tenant", "tenant-a", "--json")
	got := fake.run(t, "sign-ins", "--email", "ann@example.com", "--json")
	if got.exit != exitOK {
		t.Fatalf("exit %d: %s", got.exit, got.stdout)
	}
	if tenant := fake.signInVariables[len(fake.signInVariables)-1]["appTenantId"]; tenant != "tenant-a" {
		t.Fatalf("appTenantId %v", tenant)
	}
	var printed map[string][]map[string]any
	decode(t, got.stdout, &printed)
	if len(printed["signIns"]) != 2 || printed["signIns"][1]["endReason"] != "reuse_detected" {
		t.Fatalf("printed %v", printed)
	}
	active, token := printed["signIns"][0], printed["signIns"][0]["tokens"].([]any)[0].(map[string]any)
	for field, value := range map[string]any{"endedAt": active["endedAt"], "endReason": active["endReason"], "revokedAt": token["revokedAt"], "revokedReason": token["revokedReason"]} {
		if value != nil {
			t.Fatalf("%s printed %#v, want null", field, value)
		}
	}
}

func TestASignInRevokedBeforeReasonsWereRecordedSaysSo(t *testing.T) {
	fake := signInsFake(t)
	fake.signIns[1]["endReason"] = nil
	fake.signIns[1]["tokens"].([]any)[1].(map[string]any)["revokedReason"] = nil
	got := fake.run(t, "sign-ins", "--app", "app-a-000", "--tenant", "tenant-a", "--email", "ann@example.com")
	if got.exit != exitOK || !strings.Contains(got.stdout, "revoked at 2026-12-01T11:00:00.000Z: reason not recorded\n") ||
		!rowHas(got.stdout, []string{"token-2", "reason not recorded"}) {
		t.Fatalf("exit %d:\n%s", got.exit, got.stdout)
	}
}

func TestSignInsWithNoneSaysSo(t *testing.T) {
	fake := signInsFake(t)
	fake.signIns = nil
	got := fake.run(t, "sign-ins", "--app", "app-a-000", "--tenant", "tenant-a", "--email", "ann@example.com")
	if got.exit != exitOK || got.stdout != "no sign-ins\n" {
		t.Fatalf("exit %d: %q", got.exit, got.stdout)
	}
}

func TestSignInsWithoutManageOAuthIsRefusedUnauthorized(t *testing.T) {
	fake := signInsFake(t)
	fake.noManageOAuth = true
	got := fake.run(t, "sign-ins", "--app", "app-a-000", "--tenant", "tenant-a", "--email", "ann@example.com", "--json")
	assertFailure(t, got, exitRefused, "UNAUTHORIZED")
}

// rowHas reports whether one line of out carries every one of cells.
func rowHas(out string, cells []string) bool {
	for _, line := range strings.Split(out, "\n") {
		found := true
		for _, cell := range cells {
			found = found && strings.Contains(line, cell)
		}
		if found {
			return true
		}
	}
	return false
}
