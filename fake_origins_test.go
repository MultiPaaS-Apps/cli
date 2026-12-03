package main

import (
	"fmt"
	"net/http"
	"slices"
)

// fakeRefusal is a GraphQL error as the API sends it: HTTP 200, `data: null`, and one error whose extensions hold the
// UserError's code and clientDetails() (`map-user-error.ts`).
type fakeRefusal struct {
	code, message string
	extensions    map[string]any
}

// manageOrigins answers the allowed-origin operations with canned bodies. It keeps the origins a set sends, as sent.
// Of the API's origin rules it applies only the precondition: a set whose expectedOrigins differs from the stored list
// is refused with ORIGINS_CHANGED, after originsWriter, when set, has changed that list. A test that wants any other
// refusal sets originsRefusal.
func (f *fakeMultiPaaS) manageOrigins(w http.ResponseWriter, operation, client, app string, variables map[string]any) {
	shown := func(e fakeEnv) map[string]any {
		effective := []map[string]any{{"origin": f.siteURL(client, app, e), "source": "HOSTED_SITE"}}
		custom := []any{}
		for _, origin := range e.origins {
			custom = append(custom, origin)
			effective = append(effective, map[string]any{"origin": origin, "source": "CUSTOM"})
		}
		observed := f.observedOrigins[e.id]
		if observed == nil {
			observed = []map[string]any{}
		}
		return map[string]any{"id": e.id, "allowedOrigins": custom, "allowedOriginsEnforced": f.originsEnforced, "effectiveAllowedOrigins": effective, "observedOrigins": observed}
	}
	switch operation {
	case "EnvironmentAllowedOrigins":
		listed := []map[string]any{}
		for _, e := range f.environments[app] {
			listed = append(listed, shown(e))
		}
		writeData(w, map[string]any{"me": map[string]any{"application": map[string]any{"environments": listed}}})
	case "SetEnvironmentAllowedOrigins":
		f.mutations = append(f.mutations, variables)
		if f.originsRefusal != nil {
			graphQLRefusalWith(w, f.originsRefusal.code, f.originsRefusal.message, f.originsRefusal.extensions)
			return
		}
		input, _ := variables["input"].(map[string]any)
		i := slices.IndexFunc(f.environments[app], func(e fakeEnv) bool { return e.id == input["id"] })
		if i < 0 {
			graphQLRefusal(w, "NOT_FOUND", "environment not found")
			return
		}
		if f.originsWriter != nil {
			f.environments[app][i].origins = f.originsWriter(f.environments[app][i].origins)
		}
		if expected, given := input["expectedOrigins"].([]any); given && fmt.Sprint(expected) != fmt.Sprint(f.environments[app][i].origins) {
			graphQLRefusal(w, "ORIGINS_CHANGED", "This environment's custom origins changed since they were read. Read them again and resend the whole list.")
			return
		}
		f.environments[app][i].origins, _ = input["origins"].([]any)
		writeData(w, map[string]any{"setEnvironmentAllowedOrigins": shown(f.environments[app][i])})
	}
}
