package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const actionDefinition = `{"key":"closeTicket","name":"Close ticket","description":"Closes a ticket","trigger":{"kind":"onDemand","inputs":[{"key":"ticketId","type":"ID","required":true}]},"runAs":{"kind":"starter"},"steps":[{"key":"find","name":"Find the ticket","description":"Looks the ticket up","kind":"find","entity":"Ticket"}]}`

func definitionFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "action.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestActionsCreateSendsTheDefinitionInTheApplicationScopeAndListShowsIt(t *testing.T) {
	fake := projectFake(t)
	created := fake.run(t, "actions", "create", "--app", "app-a-000", "--file", definitionFile(t, actionDefinition), "--json")
	if created.exit != exitOK {
		t.Fatalf("exit %d: %s %s", created.exit, created.stdout, created.stderr)
	}
	if len(fake.mutations) != 1 || fake.mutations[0]["definition"] == nil || len(fake.mutations[0]) != 1 {
		t.Fatalf("sent %v", fake.mutations)
	}
	if got := fake.mutations[0]["definition"].(map[string]any)["key"]; got != "closeTicket" {
		t.Fatalf("sent key %v", got)
	}
	if last := fake.scopes[len(fake.scopes)-1]; last != "client-a/app-a-000" {
		t.Fatalf("scope %q", last)
	}
	if !strings.Contains(compact(created.stdout), `"action":{"id":"action-1","key":"closeTicket","name":"Close ticket"`) {
		t.Fatalf("printed %s", created.stdout)
	}
	if strings.Contains(created.stdout, "dryRun") {
		t.Fatalf("a saved action's output names dryRun: %s", created.stdout)
	}

	listed := fake.run(t, "actions", "list", "--app", "app-a-000")
	for _, want := range []string{"KEY", "TRIGGER", "STEPS", "ID", "closeTicket", "Close ticket", "onDemand", "1", "action-1"} {
		if !strings.Contains(listed.stdout, want) {
			t.Fatalf("actions list lacks %q: %s", want, listed.stdout)
		}
	}
	if last := fake.actionReads[len(fake.actionReads)-1]; last["scope"] != "client-a/app-a-000" {
		t.Fatalf("list read %v", last)
	}
}

func TestActionsAreRefusedUnderTheirOldGroupName(t *testing.T) {
	fake := projectFake(t)
	got := fake.run(t, "workflows", "list")
	if got.exit != exitRefused || !strings.Contains(got.stderr, `unknown command "workflows"`) {
		t.Fatalf("exit %d: %s %s", got.exit, got.stdout, got.stderr)
	}
	if len(fake.actionReads) != 0 {
		t.Fatalf("read %v", fake.actionReads)
	}
}

func TestActionsCreateRefusedPrintsEachProblemAndKeepsThemInJSON(t *testing.T) {
	fake := projectFake(t)
	file := definitionFile(t, `{"key":"empty","name":"Empty","description":"","trigger":{"kind":"onDemand","inputs":[]},"runAs":{"kind":"starter"},"steps":[]}`)
	human := fake.run(t, "actions", "create", "--app", "app-a-000", "--file", file)
	if human.exit == exitOK || !strings.Contains(human.stderr, "ACTION_INVALID") || !strings.Contains(human.stderr, "\nsteps: Too small: expected array to have >=1 items") {
		t.Fatalf("exit %d: %s", human.exit, human.stderr)
	}
	machine := fake.run(t, "actions", "create", "--app", "app-a-000", "--file", file, "--json")
	var failure struct {
		Error cliError `json:"error"`
	}
	decode(t, machine.stdout, &failure)
	want := []problem{{Path: "steps", Message: "Too small: expected array to have >=1 items"}}
	if failure.Error.Code != "ACTION_INVALID" || !reflect.DeepEqual(failure.Error.Problems, want) {
		t.Fatalf("error %+v", failure.Error)
	}
}

func TestActionsCreateRefusedPrintsEachProblemOnce(t *testing.T) {
	fake := projectFake(t)
	file := definitionFile(t, `{"key":"empty","name":"Empty","description":"","trigger":{"kind":"onDemand","inputs":[]},"runAs":{"kind":"starter"},"steps":[]}`)
	got := fake.run(t, "actions", "create", "--app", "app-a-000", "--file", file)
	if got.exit == exitOK || strings.Count(got.stderr, "Too small: expected array to have >=1 items") != 1 || !strings.HasPrefix(got.stderr, "multipaas: this action is not valid (ACTION_INVALID)\nsteps: Too small") {
		t.Fatalf("exit %d: %s", got.exit, got.stderr)
	}
}

func TestActionsShowPrintsTheTriggerAndEachStep(t *testing.T) {
	fake := projectFake(t)
	fake.run(t, "actions", "create", "--app", "app-a-000", "--file", definitionFile(t, actionDefinition), "--json")
	got := fake.run(t, "actions", "show", "closeTicket", "--app", "app-a-000")
	for _, want := range []string{"Close ticket (closeTicket)", "Closes a ticket", "Trigger: onDemand with inputs ticketId (ID, required)", "ticketId", "Runs as the caller", "1. Find the ticket — Looks the ticket up"} {
		if !strings.Contains(got.stdout, want) {
			t.Fatalf("show lacks %q: %s", want, got.stdout)
		}
	}
	asJSON := fake.run(t, "actions", "show", "closeTicket", "--app", "app-a-000", "--json")
	if !strings.Contains(compact(asJSON.stdout), `"action":{"id":"action-1","key":"closeTicket"`) {
		t.Fatalf("printed %s", asJSON.stdout)
	}
	if last := fake.actionReads[len(fake.actionReads)-1]; last["scope"] != "client-a/app-a-000" || len(last) != 1 {
		t.Fatalf("show read %v", last)
	}

	missing := fake.run(t, "actions", "show", "nope", "--app", "app-a-000", "--json")
	var failure struct {
		Error cliError `json:"error"`
	}
	decode(t, missing.stdout, &failure)
	if missing.exit != exitRefused || failure.Error.Code != "NOT_FOUND" || failure.Error.Message != "no action nope" {
		t.Fatalf("exit %d: %s", missing.exit, missing.stdout)
	}
}

// scheduledDefinition runs as its own role on a schedule, in timeZone when one is given.
func scheduledDefinition(timeZone string) string {
	zone := ""
	if timeZone != "" {
		zone = `,"timeZone":"` + timeZone + `"`
	}
	return `{"key":"nightlyClose","name":"Nightly close","description":"","trigger":{"kind":"schedule","cron":"0 6 * * *"` + zone + `},"runAs":{"kind":"ownRole","role":"support","reach":"allTenants"},"steps":[{"key":"find","name":"Find the tickets","description":"Looks them up","kind":"find","entity":"Ticket"}]}`
}

func TestActionsShowPrintsAScheduleItsNextRunAndItsOwnRole(t *testing.T) {
	fake := projectFake(t)
	fake.environments["app-a-000"] = append(fake.environments["app-a-000"], fakeEnv{id: "env-two", name: "Staging"})
	fake.actionNextRunAt = "2026-12-26T06:00:00.000Z"
	fake.run(t, "actions", "create", "--app", "app-a-000", "--file", definitionFile(t, scheduledDefinition("")), "--json")

	got := fake.run(t, "actions", "show", "nightlyClose", "--app", "app-a-000", "--env", "env-two")
	want := "Trigger: schedule 0 6 * * * (UTC)\nNext run: 2026-12-26T06:00:00.000Z\nRuns as its own role, support, across every tenant\n"
	if got.exit != exitOK || !strings.Contains(got.stdout, want) {
		t.Fatalf("exit %d: show lacks %q: %s %s", got.exit, want, got.stdout, got.stderr)
	}
	if last := fake.actionReads[len(fake.actionReads)-1]; last["scope"] != "env:env-two" {
		t.Fatalf("show read %v", last)
	}
	asJSON := fake.run(t, "actions", "show", "nightlyClose", "--app", "app-a-000", "--env", "env-two", "--json")
	if !strings.Contains(compact(asJSON.stdout), `"nextRunAt":"2026-12-26T06:00:00.000Z"`) {
		t.Fatalf("printed %s", asJSON.stdout)
	}

	fake.actionNextRunAt = nil
	fake.run(t, "actions", "update", "nightlyClose", "--app", "app-a-000", "--file", definitionFile(t, scheduledDefinition("Europe/Paris")), "--json")
	unarmed := fake.run(t, "actions", "show", "nightlyClose", "--app", "app-a-000")
	want = "Trigger: schedule 0 6 * * * (Europe/Paris)\nNext run: not set yet\n"
	if !strings.Contains(unarmed.stdout, want) {
		t.Fatalf("show lacks %q: %s", want, unarmed.stdout)
	}
}

func TestActionsShowPrintsAnOwnRoleInTheRecordsTenantAndNoNextRun(t *testing.T) {
	fake := projectFake(t)
	definition := `{"key":"tagTicket","name":"Tag ticket","description":"","trigger":{"kind":"dataChange","entity":"Ticket","on":["create"]},"runAs":{"kind":"ownRole","role":"support","reach":"triggerTenant"},"steps":[{"key":"find","name":"Find the ticket","description":"Looks it up","kind":"find","entity":"Ticket"}]}`
	fake.run(t, "actions", "create", "--app", "app-a-000", "--file", definitionFile(t, definition), "--json")

	got := fake.run(t, "actions", "show", "tagTicket", "--app", "app-a-000")
	want := "Trigger: dataChange\nRuns as its own role, support, in the record's tenant\n"
	if !strings.Contains(got.stdout, want) || strings.Contains(got.stdout, "Next run") {
		t.Fatalf("show lacks %q or names a next run: %s", want, got.stdout)
	}
}

func TestActionsRunsNamesARunsUserThatHasNoEmail(t *testing.T) {
	fake := projectFake(t)
	fake.run(t, "actions", "create", "--app", "app-a-000", "--file", definitionFile(t, actionDefinition), "--json")
	fake.actionRuns = []map[string]any{
		{"actionId": "action-1", "id": "run-1", "status": "SUCCEEDED", "triggerKind": "schedule", "trigger": map[string]any{},
			"runAs": map[string]any{"id": "user-9", "email": nil, "name": "action closeTicket"}, "attempts": []map[string]any{}, "recordsChanged": 1, "createdAt": "2026-11-26T10:00:00Z", "finishedAt": "2026-11-26T10:00:01Z"},
	}

	got := fake.run(t, "actions", "runs", "closeTicket", "--app", "app-a-000")
	if got.exit != exitOK || !strings.Contains(got.stdout, "action closeTicket") {
		t.Fatalf("exit %d: %s %s", got.exit, got.stdout, got.stderr)
	}
}

func TestActionsUpdateReplacesTheDefinitionByTheStableId(t *testing.T) {
	fake := projectFake(t)
	fake.run(t, "actions", "create", "--app", "app-a-000", "--file", definitionFile(t, actionDefinition), "--json")
	fake.mutations = nil
	renamed := strings.Replace(actionDefinition, `"name":"Close ticket"`, `"name":"Close a ticket"`, 1)
	got := fake.run(t, "actions", "update", "closeTicket", "--app", "app-a-000", "--file", definitionFile(t, renamed), "--json")
	if got.exit != exitOK {
		t.Fatalf("exit %d: %s %s", got.exit, got.stdout, got.stderr)
	}
	if len(fake.mutations) != 1 || fake.mutations[0]["id"] != "action-1" || fake.mutations[0]["definition"].(map[string]any)["name"] != "Close a ticket" {
		t.Fatalf("sent %v", fake.mutations)
	}
	if !strings.Contains(compact(got.stdout), `"id":"action-1","key":"closeTicket","name":"Close a ticket"`) {
		t.Fatalf("printed %s", got.stdout)
	}
	if strings.Contains(got.stdout, "dryRun") {
		t.Fatalf("a saved action's output names dryRun: %s", got.stdout)
	}
}

func TestActionsCreateDryRunSendsDryRunSavesNothingAndSaysSo(t *testing.T) {
	fake := projectFake(t)
	got := fake.run(t, "actions", "create", "--app", "app-a-000", "--file", definitionFile(t, actionDefinition), "--dry-run")
	if got.exit != exitOK {
		t.Fatalf("exit %d: %s %s", got.exit, got.stdout, got.stderr)
	}
	if len(fake.mutations) != 1 || fake.mutations[0]["dryRun"] != true || fake.mutations[0]["definition"] == nil {
		t.Fatalf("sent %v", fake.mutations)
	}
	if strings.TrimSpace(got.stdout) != "Action closeTicket is valid (nothing was saved)" {
		t.Fatalf("printed %q", got.stdout)
	}
	if len(fake.actions) != 0 {
		t.Fatalf("saved %v", fake.actions)
	}

	asJSON := fake.run(t, "actions", "create", "--app", "app-a-000", "--file", definitionFile(t, actionDefinition), "--dry-run", "--json")
	if asJSON.exit != exitOK || !strings.Contains(compact(asJSON.stdout), `"dryRun":true`) || !strings.Contains(compact(asJSON.stdout), `"action":{"id":`) || !strings.Contains(compact(asJSON.stdout), `"key":"closeTicket"`) {
		t.Fatalf("exit %d: %s", asJSON.exit, asJSON.stdout)
	}

	refused := fake.run(t, "actions", "create", "--app", "app-a-000", "--file", definitionFile(t, `{"key":"empty","name":"Empty","description":"","trigger":{"kind":"onDemand","inputs":[]},"runAs":{"kind":"starter"},"steps":[]}`), "--dry-run")
	if refused.exit == exitOK || !strings.Contains(refused.stderr, "ACTION_INVALID") || strings.Contains(refused.stdout, "is valid") {
		t.Fatalf("exit %d: %s %s", refused.exit, refused.stdout, refused.stderr)
	}
}

func TestActionsUpdateDryRunSendsDryRunKeepsTheSavedActionAndSaysSo(t *testing.T) {
	fake := projectFake(t)
	fake.run(t, "actions", "create", "--app", "app-a-000", "--file", definitionFile(t, actionDefinition), "--json")
	fake.mutations = nil
	renamed := strings.Replace(actionDefinition, `"name":"Close ticket"`, `"name":"Close a ticket"`, 1)
	got := fake.run(t, "actions", "update", "closeTicket", "--app", "app-a-000", "--file", definitionFile(t, renamed), "--dry-run")
	if got.exit != exitOK {
		t.Fatalf("exit %d: %s %s", got.exit, got.stdout, got.stderr)
	}
	if len(fake.mutations) != 1 || fake.mutations[0]["dryRun"] != true || fake.mutations[0]["id"] != "action-1" {
		t.Fatalf("sent %v", fake.mutations)
	}
	if strings.TrimSpace(got.stdout) != "Action closeTicket is valid (nothing was saved)" {
		t.Fatalf("printed %q", got.stdout)
	}
	if len(fake.actions) != 1 || fake.actions[0]["name"] != "Close ticket" {
		t.Fatalf("saved %v", fake.actions)
	}

	asJSON := fake.run(t, "actions", "update", "closeTicket", "--app", "app-a-000", "--file", definitionFile(t, renamed), "--dry-run", "--json")
	if asJSON.exit != exitOK || !strings.Contains(compact(asJSON.stdout), `"dryRun":true`) || !strings.Contains(compact(asJSON.stdout), `"id":"action-1","key":"closeTicket","name":"Close a ticket"`) {
		t.Fatalf("exit %d: %s", asJSON.exit, asJSON.stdout)
	}
}

func TestActionsRunsListsEveryPageInTheEnvironmentWithTheFailedStepAndError(t *testing.T) {
	fake := projectFake(t)
	fake.environments["app-a-000"] = append(fake.environments["app-a-000"], fakeEnv{id: "env-two", name: "Staging"})
	fake.run(t, "actions", "create", "--app", "app-a-000", "--file", definitionFile(t, actionDefinition), "--json")
	run := func(id, status, createdAt string, records int, attempts []map[string]any) map[string]any {
		return map[string]any{"actionId": "action-1", "id": id, "status": status, "triggerKind": "onDemand", "trigger": map[string]any{"inputs": map[string]any{}},
			"runAs": map[string]any{"id": "user-1", "email": "dev@example.com", "name": nil}, "attempts": attempts,
			"recordsChanged": records, "createdAt": createdAt, "finishedAt": createdAt}
	}
	fake.actionRuns = []map[string]any{
		run("run-0", "FAILED", "2026-11-26T10:00:00Z", 0, []map[string]any{{"attempt": 1, "outcome": "failed_terminal", "failedStepKey": "find", "error": map[string]any{"code": "ACTION_RAN_OUT_OF_TIME", "message": "ran out of time"}, "startedAt": "2026-11-26T10:00:00Z", "finishedAt": nil}}),
	}
	for i := 1; i <= maxPageSize; i++ {
		fake.actionRuns = append(fake.actionRuns, run(fmt.Sprintf("run-%d", i), "SUCCEEDED", "2026-11-25T10:00:00Z", 3, []map[string]any{{"attempt": 1, "outcome": "succeeded", "failedStepKey": nil, "error": nil, "startedAt": "2026-11-25T10:00:00Z", "finishedAt": nil}}))
	}

	got := fake.run(t, "actions", "runs", "closeTicket", "--app", "app-a-000", "--env", "env-two")
	if got.exit != exitOK {
		t.Fatalf("exit %d: %s %s", got.exit, got.stdout, got.stderr)
	}
	for _, want := range []string{"WHEN", "FAILED STEP", "FAILED", "dev@example.com", "find", "ran out of time", "SUCCEEDED"} {
		if !strings.Contains(got.stdout, want) {
			t.Fatalf("runs lacks %q: %s", want, got.stdout)
		}
	}
	rows := strings.Split(strings.TrimSpace(got.stdout), "\n")
	if header := strings.Fields(rows[0]); header[0] != "WHEN" || header[1] != "TRIGGER" || header[2] != "STATUS" || strings.Fields(rows[1])[1] != "onDemand" {
		t.Fatalf("runs header %q, first row %q", rows[0], rows[1])
	}
	if last := fake.scopes[len(fake.scopes)-1]; last != "env:env-two" {
		t.Fatalf("scope %q", last)
	}
	sent := fake.actionReads[len(fake.actionReads)-1]
	if sent["actionId"] != "action-1" || !reflect.DeepEqual(sent["page"], map[string]any{"page": float64(1), "pageSize": float64(maxPageSize)}) {
		t.Fatalf("runs sent %v", sent)
	}
	var parsed struct{ Runs []actionRun }
	decode(t, fake.run(t, "actions", "runs", "closeTicket", "--app", "app-a-000", "--env", "env-two", "--json").stdout, &parsed)
	if len(parsed.Runs) != maxPageSize+1 || parsed.Runs[0].ID != "run-0" || parsed.Runs[0].FailedStep != "find" || parsed.Runs[0].Error != "ran out of time" || parsed.Runs[1].RecordsChanged != 3 {
		t.Fatalf("runs %d, first %+v", len(parsed.Runs), parsed.Runs[0])
	}
}

func TestActionsRunsShowsUnknownUserForARunWhoseUserIsGoneAndPassesTheNullThrough(t *testing.T) {
	fake := projectFake(t)
	fake.run(t, "actions", "create", "--app", "app-a-000", "--file", definitionFile(t, actionDefinition), "--json")
	fake.actionRuns = []map[string]any{
		{"actionId": "action-1", "id": "run-gone", "status": "SUCCEEDED", "triggerKind": "onDemand", "trigger": map[string]any{"inputs": map[string]any{}},
			"runAs": nil, "attempts": []map[string]any{}, "recordsChanged": 2, "createdAt": "2026-11-26T10:00:00Z", "finishedAt": "2026-11-26T10:00:01Z"},
		{"actionId": "action-1", "id": "run-known", "status": "SUCCEEDED", "triggerKind": "onDemand", "trigger": map[string]any{"inputs": map[string]any{}},
			"runAs": map[string]any{"id": "user-1", "email": "dev@example.com", "name": nil}, "attempts": []map[string]any{}, "recordsChanged": 1, "createdAt": "2026-11-25T10:00:00Z", "finishedAt": "2026-11-25T10:00:01Z"},
	}

	human := fake.run(t, "actions", "runs", "closeTicket", "--app", "app-a-000")
	lines := strings.Split(strings.TrimSpace(human.stdout), "\n")
	if human.exit != exitOK || len(lines) != 3 || !strings.Contains(lines[1], "unknown user") || !strings.Contains(lines[2], "dev@example.com") || strings.Contains(lines[2], "unknown user") {
		t.Fatalf("exit %d: %s", human.exit, human.stdout)
	}

	var parsed struct {
		Runs []struct {
			ID    string
			RunAs *runUser
		}
	}
	asJSON := fake.run(t, "actions", "runs", "closeTicket", "--app", "app-a-000", "--json")
	decode(t, asJSON.stdout, &parsed)
	if len(parsed.Runs) != 2 || parsed.Runs[0].ID != "run-gone" || parsed.Runs[0].RunAs != nil || parsed.Runs[1].RunAs == nil || parsed.Runs[1].RunAs.Email != "dev@example.com" {
		t.Fatalf("printed %s", asJSON.stdout)
	}
	if !strings.Contains(compact(asJSON.stdout), `"id":"run-gone"`) || !strings.Contains(compact(asJSON.stdout), `"runAs":null`) {
		t.Fatalf("the null is not passed through: %s", asJSON.stdout)
	}
}

func TestActionsRunsReadsTheFailureOfTheGreatestAttemptWhateverOrderTheyComeIn(t *testing.T) {
	fake := projectFake(t)
	fake.run(t, "actions", "create", "--app", "app-a-000", "--file", definitionFile(t, actionDefinition), "--json")
	attempt := func(n int, step, message string) map[string]any {
		return map[string]any{"attempt": n, "outcome": "failed_terminal", "failedStepKey": step, "error": map[string]any{"code": "ACTION_STOPPED", "message": message},
			"startedAt": "2026-11-26T10:00:00Z", "finishedAt": "2026-11-26T10:00:01Z"}
	}
	fake.actionRuns = []map[string]any{
		{"actionId": "action-1", "id": "run-retried", "status": "FAILED", "triggerKind": "onDemand", "trigger": map[string]any{"inputs": map[string]any{}},
			"runAs": map[string]any{"id": "user-1", "email": "dev@example.com", "name": nil}, "recordsChanged": 0, "createdAt": "2026-11-26T10:00:00Z", "finishedAt": "2026-11-26T10:00:01Z",
			"attempts": []map[string]any{attempt(2, "close", "second attempt"), attempt(3, "find", "third attempt"), attempt(1, "ticket", "first attempt")}},
	}

	var parsed struct{ Runs []actionRun }
	decode(t, fake.run(t, "actions", "runs", "closeTicket", "--app", "app-a-000", "--json").stdout, &parsed)
	if len(parsed.Runs) != 1 || parsed.Runs[0].FailedStep != "find" || parsed.Runs[0].Error != "third attempt" {
		t.Fatalf("runs %+v", parsed.Runs)
	}
}

func TestActionsRunsListsEveryAttemptInOrderInJSON(t *testing.T) {
	fake := projectFake(t)
	fake.run(t, "actions", "create", "--app", "app-a-000", "--file", definitionFile(t, actionDefinition), "--json")
	attempt := func(n int, outcome, message string) map[string]any {
		return map[string]any{"attempt": n, "outcome": outcome, "failedStepKey": "find", "error": map[string]any{"code": "ACTION_FAILED", "message": message},
			"startedAt": "2026-11-26T10:00:00Z", "finishedAt": "2026-11-26T10:00:01Z"}
	}
	fake.actionRuns = []map[string]any{
		{"actionId": "action-1", "id": "run-retried", "status": "FAILED", "triggerKind": "schedule", "trigger": map[string]any{"slot": "2026-11-26T10:00:00Z"},
			"runAs": map[string]any{"id": "user-1", "email": "dev@example.com", "name": nil}, "recordsChanged": 0, "createdAt": "2026-11-26T10:00:00Z", "finishedAt": "2026-11-26T10:00:01Z",
			"attempts": []map[string]any{attempt(2, "failed_terminal", "second message"), attempt(1, "failed_retryable", "first message")}},
	}

	var parsed struct{ Runs []actionRun }
	decode(t, fake.run(t, "actions", "runs", "closeTicket", "--app", "app-a-000", "--json").stdout, &parsed)
	finished := "2026-11-26T10:00:01Z"
	want := []runAttemptView{
		{Attempt: 1, Outcome: "failed_retryable", FailedStep: "find", Error: "first message", StartedAt: "2026-11-26T10:00:00Z", FinishedAt: &finished},
		{Attempt: 2, Outcome: "failed_terminal", FailedStep: "find", Error: "second message", StartedAt: "2026-11-26T10:00:00Z", FinishedAt: &finished},
	}
	if len(parsed.Runs) != 1 || !reflect.DeepEqual(parsed.Runs[0].Attempts, want) {
		t.Fatalf("runs %+v", parsed.Runs)
	}

	human := fake.run(t, "actions", "runs", "closeTicket", "--app", "app-a-000")
	lines := strings.Split(strings.TrimSpace(human.stdout), "\n")
	if len(lines) != 2 || strings.Fields(lines[0])[3] != "ATTEMPTS" || strings.Fields(lines[1])[3] != "2" {
		t.Fatalf("table %s", human.stdout)
	}
}

func TestActionsRunsShowsAQueuedRunAndPassesItsNullFinishTimeThrough(t *testing.T) {
	fake := projectFake(t)
	fake.run(t, "actions", "create", "--app", "app-a-000", "--file", definitionFile(t, actionDefinition), "--json")
	fake.actionRuns = []map[string]any{
		{"actionId": "action-1", "id": "run-queued", "status": "QUEUED", "triggerKind": "onDemand", "trigger": map[string]any{"inputs": map[string]any{}},
			"runAs": map[string]any{"id": "user-1", "email": "dev@example.com", "name": nil}, "attempts": []map[string]any{}, "recordsChanged": 0, "createdAt": "2026-11-27T10:00:00Z", "finishedAt": nil},
		{"actionId": "action-1", "id": "run-done", "status": "SUCCEEDED", "triggerKind": "onDemand", "trigger": map[string]any{"inputs": map[string]any{}},
			"runAs": map[string]any{"id": "user-1", "email": "dev@example.com", "name": nil}, "attempts": []map[string]any{}, "recordsChanged": 4, "createdAt": "2026-11-26T10:00:00Z", "finishedAt": "2026-11-26T10:00:01Z"},
	}

	human := fake.run(t, "actions", "runs", "closeTicket", "--app", "app-a-000")
	lines := strings.Split(strings.TrimSpace(human.stdout), "\n")
	if human.exit != exitOK || len(lines) != 3 || strings.Fields(lines[1])[1] != "onDemand" || strings.Fields(lines[1])[2] != "QUEUED" || strings.Fields(lines[2])[2] != "SUCCEEDED" ||
		strings.Index(lines[1], "QUEUED") != strings.Index(lines[2], "SUCCEEDED") || strings.Index(lines[1], "dev@example.com") != strings.Index(lines[2], "dev@example.com") {
		t.Fatalf("exit %d: %s", human.exit, human.stdout)
	}

	asJSON := fake.run(t, "actions", "runs", "closeTicket", "--app", "app-a-000", "--json")
	if !strings.Contains(compact(asJSON.stdout), `"status":"QUEUED"`) || !strings.Contains(compact(asJSON.stdout), `"finishedAt":null`) || !strings.Contains(compact(asJSON.stdout), `"finishedAt":"2026-11-26T10:00:01Z"`) {
		t.Fatalf("printed %s", asJSON.stdout)
	}
}

func TestActionsRunsDefaultsToTheEnvironmentInMultipaasJSON(t *testing.T) {
	fake := projectFake(t)
	fake.environments["app-a-000"] = append(fake.environments["app-a-000"], fakeEnv{id: "env-two", name: "Staging"})
	fake.run(t, "actions", "create", "--app", "app-a-000", "--file", definitionFile(t, actionDefinition), "--json")
	project := `{"applicationId":"app-a-000","testAppTenantId":"tenant-a","environmentId":"env-two","apiVersion":"rev-1"}`
	if err := os.WriteFile(projectFile, []byte(project), 0o600); err != nil {
		t.Fatal(err)
	}

	got := fake.run(t, "actions", "runs", "closeTicket", "--json")
	if got.exit != exitOK {
		t.Fatalf("exit %d: %s %s", got.exit, got.stdout, got.stderr)
	}
	if last := fake.scopes[len(fake.scopes)-1]; last != "env:env-two" {
		t.Fatalf("scope %q, want the project's environment", last)
	}
}

func TestActionsDeleteRemovesItFromTheList(t *testing.T) {
	fake := projectFake(t)
	fake.run(t, "actions", "create", "--app", "app-a-000", "--file", definitionFile(t, actionDefinition), "--json")
	fake.mutations = nil
	got := fake.run(t, "actions", "delete", "closeTicket", "--app", "app-a-000", "--json")
	if got.exit != exitOK {
		t.Fatalf("exit %d: %s %s", got.exit, got.stdout, got.stderr)
	}
	if want := []map[string]any{{"id": "action-1"}}; !reflect.DeepEqual(fake.mutations, want) {
		t.Fatalf("sent %v, want %v", fake.mutations, want)
	}
	if listed := fake.run(t, "actions", "list", "--app", "app-a-000", "--json"); compact(listed.stdout) != `{"actions":[]}` {
		t.Fatalf("listed %s", listed.stdout)
	}
}
