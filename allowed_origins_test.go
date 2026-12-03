package main

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

func TestOriginsListShowsEachSourceAndTheCallsNotAllowed(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "test", "--json")
	fake.observedOrigins = map[string][]map[string]any{"env-new-2": {
		{"origin": "https://shop.example.org", "allowed": false, "cannotAddReason": nil, "lastSeenAt": "2026-11-29T12:00:00.000Z", "requestCount": 7},
		{"origin": "http://legacy.example.org", "allowed": false, "cannotAddReason": "An allowed origin is https, or http on localhost or 127.0.0.1.", "lastSeenAt": "2026-11-28T12:00:00.000Z", "requestCount": 1},
		{"origin": "https://added.example.org", "allowed": true, "cannotAddReason": nil, "lastSeenAt": "2026-11-27T12:00:00.000Z", "requestCount": 2},
	}}
	fake.run(t, "origins", "add", "--app", "app-a-000", "--env", "env-new-2", "--origin", "http://localhost:5173")

	got := fake.run(t, "origins", "list", "--app", "app-a-000", "--env", "env-new-2")

	if got.exit != exitOK {
		t.Fatalf("exit %d: %s", got.exit, got.stdout)
	}
	for _, line := range []string{
		`https://test--app-a-000--acme-co\.example\.test\s+HOSTED_SITE`,
		`http://localhost:5173\s+CUSTOM`,
		`Calls from origins not on the list \(not refused yet\):`,
		`https://shop\.example\.org\s+7\s+2026-11-29T12:00:00\.000Z\s*\n`,
		`http://legacy\.example\.org\s+1\s+2026-11-28T12:00:00\.000Z\s+An allowed origin is https, or http on localhost or 127\.0\.0\.1\.`,
	} {
		if !regexp.MustCompile(line).MatchString(got.stdout) {
			t.Fatalf("no %q in %s", line, got.stdout)
		}
	}
	if strings.Contains(got.stdout, "added.example.org") {
		t.Fatalf("an allowed observed origin is listed: %s", got.stdout)
	}
}

func TestOriginsAddSendsTheWholeListAndRemoveMatchesTheStoredSpelling(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "test", "--json")

	fake.run(t, "origins", "add", "--app", "app-a-000", "--env", "env-new-2", "--origin", "https://a.example.com")
	added := fake.run(t, "origins", "add", "--app", "app-a-000", "--env", "env-new-2", "--origin", "https://b.example.com", "--json")
	removed := fake.run(t, "origins", "remove", "--app", "app-a-000", "--env", "env-new-2", "--origin", "HTTPS://A.Example.com:443/", "--json")

	if added.exit != exitOK || removed.exit != exitOK {
		t.Fatalf("exits %d %d: %s %s", added.exit, removed.exit, added.stdout, removed.stdout)
	}
	sent := []string{}
	for _, mutation := range fake.mutations[len(fake.mutations)-3:] {
		sent = append(sent, fmt.Sprint(mutation["input"]))
	}
	if strings.Join(sent, "\n") != "map[expectedOrigins:[] id:env-new-2 origins:[https://a.example.com]]\n"+
		"map[expectedOrigins:[https://a.example.com] id:env-new-2 origins:[https://a.example.com https://b.example.com]]\n"+
		"map[expectedOrigins:[https://a.example.com https://b.example.com] id:env-new-2 origins:[https://b.example.com]]" {
		t.Fatalf("sent\n%s", strings.Join(sent, "\n"))
	}
	if !strings.Contains(compact(removed.stdout), `"allowedOrigins":["https://b.example.com"]`) {
		t.Fatalf("removed %s", removed.stdout)
	}
}

func TestOriginsAnInvalidOriginIsRefusedNamingIt(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "test", "--json")
	fake.originsRefusal = &fakeRefusal{
		code:       "ORIGIN_INVALID",
		message:    "Not a valid origin: https://a.example.com/app. An origin is https://host or https://host:port, or http on localhost or 127.0.0.1, with no path, query or fragment.",
		extensions: map[string]any{"origins": []any{"https://a.example.com/app"}},
	}

	got := fake.run(t, "origins", "add", "--app", "app-a-000", "--env", "env-new-2", "--origin", "https://a.example.com/app", "--json")

	assertFailure(t, got, exitRefused, "ORIGIN_INVALID")
	var failure struct{ Error cliError }
	decode(t, got.stdout, &failure)
	if strings.Join(failure.Error.Origins, ",") != "https://a.example.com/app" {
		t.Fatalf("origins %v: %s", failure.Error.Origins, got.stdout)
	}
}

func TestOriginsTooManyNamesTheLimit(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "test", "--json")
	fake.originsRefusal = &fakeRefusal{
		code:       "ORIGINS_TOO_MANY",
		message:    "An environment takes at most 20 custom origins.",
		extensions: map[string]any{"max": 20},
	}

	got := fake.run(t, "origins", "add", "--app", "app-a-000", "--env", "env-new-2", "--origin", "https://a.example.com")

	if got.exit != exitRefused || !strings.Contains(got.stdout+got.stderr, "An environment takes at most 20 custom origins: remove one first.") {
		t.Fatalf("exit %d: %s %s", got.exit, got.stdout, got.stderr)
	}
}

func TestOriginsRemovingAnOriginThatIsntCustomIsRefusedAndSendsNothing(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "test", "--json")
	sent := len(fake.mutations)

	got := fake.run(t, "origins", "remove", "--app", "app-a-000", "--env", "env-new-2", "--origin", "https://test--app-a-000--acme-co.example.test", "--json")

	assertFailure(t, got, exitRefused, "NOT_FOUND")
	if len(fake.mutations) != sent {
		t.Fatalf("sent %v", fake.mutations[sent:])
	}
}

func TestOriginsRemoveRefusesAnOriginWithMoreThanAnOrigin(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "test", "--json")
	fake.run(t, "origins", "add", "--app", "app-a-000", "--env", "env-new-2", "--origin", "https://a.example.com")
	sent := len(fake.mutations)

	for _, origin := range []string{"https://a.example.com/app", "https://a.example.com/?x=1", "https://a.example.com/#top", "https://user@a.example.com", "https://a.example.com#", "HTTPS://A.Example.com:443/#"} {
		got := fake.run(t, "origins", "remove", "--app", "app-a-000", "--env", "env-new-2", "--origin", origin, "--json")
		assertFailure(t, got, exitRefused, "NOT_FOUND")
	}
	if len(fake.mutations) != sent {
		t.Fatalf("sent %v", fake.mutations[sent:])
	}
}

func TestOriginsNeedAnEnvironment(t *testing.T) {
	fake := signedInFake(t, fresh)

	got := fake.run(t, "origins", "list", "--app", "app-a-000")

	if got.exit == exitOK || !strings.Contains(got.stdout+got.stderr, `"env" not set`) {
		t.Fatalf("exit %d: %s %s", got.exit, got.stdout, got.stderr)
	}
}

func TestOriginsAddKeepsAnOriginAnotherWriterAddedFirst(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "test", "--json")
	sent := len(fake.mutations)
	raced := false
	fake.originsWriter = func(origins []any) []any {
		if raced {
			return origins
		}
		raced = true
		return append(origins, "https://other.example.com")
	}

	got := fake.run(t, "origins", "add", "--app", "app-a-000", "--env", "env-new-2", "--origin", "https://a.example.com", "--json")

	if got.exit != exitOK || !strings.Contains(compact(got.stdout), `"allowedOrigins":["https://other.example.com","https://a.example.com"]`) {
		t.Fatalf("exit %d: %s %s", got.exit, got.stdout, got.stderr)
	}
	if sets := fake.mutations[sent:]; len(sets) != 2 {
		t.Fatalf("sent %d sets, want 2: %v", len(sets), sets)
	}
}

func TestOriginsGivesUpWhenTheListKeepsChanging(t *testing.T) {
	fake := signedInFake(t, fresh)
	fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "test", "--json")
	sent := len(fake.mutations)
	writes := 0
	fake.originsWriter = func(origins []any) []any {
		writes++
		return append(origins, fmt.Sprintf("https://w%d.example.com", writes))
	}

	got := fake.run(t, "origins", "add", "--app", "app-a-000", "--env", "env-new-2", "--origin", "https://a.example.com", "--json")

	assertFailure(t, got, exitRefused, "ORIGINS_CHANGED")
	if sets := fake.mutations[sent:]; len(sets) != 3 {
		t.Fatalf("sent %d sets, want 3: %v", len(sets), sets)
	}
}

func TestOriginsListHeadsTheCallsByWhetherTheyAreRefused(t *testing.T) {
	for _, enforced := range []bool{false, true} {
		fake := signedInFake(t, fresh)
		fake.run(t, "envs", "create", "--app", "app-a-000", "--name", "test", "--json")
		fake.observedOrigins = map[string][]map[string]any{"env-new-2": {
			{"origin": "https://shop.example.org", "allowed": false, "cannotAddReason": nil, "lastSeenAt": "2026-12-01T00:00:00.000Z", "requestCount": 2},
		}}
		fake.originsEnforced = enforced

		got := fake.run(t, "origins", "list", "--app", "app-a-000", "--env", "env-new-2")

		want := map[bool]string{false: "Calls from origins not on the list (not refused yet):", true: "Origins not on the list, refused now:"}[enforced]
		if got.exit != exitOK || !strings.Contains(got.stdout, want) {
			t.Fatalf("enforced %v, exit %d: %s", enforced, got.exit, got.stdout)
		}
	}
}
