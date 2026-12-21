package main

import (
	"reflect"
	"strings"
	"testing"
)

func TestAppsMCPSignInShowsTheLengthThenSetsIt(t *testing.T) {
	fake := projectFake(t)
	shown := fake.run(t, "apps", "mcp-sign-in", "--app", "app-a-000")
	if shown.exit != exitOK {
		t.Fatalf("show exit %d: %s", shown.exit, shown.stdout)
	}
	if !strings.Contains(shown.stdout, "agents stay signed in to application app-a-000 for 7 days\n") {
		t.Fatalf("show printed %s", shown.stdout)
	}
	if len(fake.mutations) != 0 {
		t.Fatalf("showing the length sent %v", fake.mutations)
	}

	set := fake.run(t, "apps", "mcp-sign-in", "--app", "app-a-000", "--days", "60", "--json")
	if set.exit != exitOK {
		t.Fatalf("set exit %d: %s", set.exit, set.stdout)
	}
	want := map[string]any{"input": map[string]any{"signInDays": float64(60)}}
	if len(fake.mutations) != 1 || !reflect.DeepEqual(fake.mutations[0], want) {
		t.Fatalf("sent %v, want %v", fake.mutations, want)
	}
	if last := fake.scopes[len(fake.scopes)-1]; last != "client-a/app-a-000" {
		t.Fatalf("scope %q", last)
	}
	var out mcpSignIn
	decode(t, set.stdout, &out)
	if out != (mcpSignIn{ApplicationID: "app-a-000", MCPSignInDays: 60}) {
		t.Fatalf("--json printed %+v", out)
	}

	one := fake.run(t, "apps", "mcp-sign-in", "--app", "app-a-000", "--days", "1")
	if one.exit != exitOK || !strings.Contains(one.stdout, "agents stay signed in to application app-a-000 for 1 day\n") {
		t.Fatalf("set 1 exit %d: %s", one.exit, one.stdout)
	}
}

func TestAppsMCPSignInForAnApplicationTheServerAnswersNullIsNotFound(t *testing.T) {
	fake := projectFake(t)
	fake.mcpApplicationNull = true
	got := fake.run(t, "apps", "mcp-sign-in", "--app", "app-a-000", "--json")
	assertFailure(t, got, exitRefused, "NOT_FOUND")
	if !strings.Contains(got.stdout, "no application app-a-000 that you can reach") {
		t.Fatalf("message: %s", got.stdout)
	}
}

func TestWithoutManageOAuthSettingTheMCPSignInLengthIsRefusedUnauthorized(t *testing.T) {
	fake := projectFake(t)
	fake.noManageOAuth = true
	got := fake.run(t, "apps", "mcp-sign-in", "--app", "app-a-000", "--days", "60", "--json")
	assertFailure(t, got, exitRefused, "UNAUTHORIZED")
}
