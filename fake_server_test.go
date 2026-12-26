package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeMultiPaaS stands in for MultiPaaS's OAuth server and webapp-api. It matches the server along the
// dimensions the CLI's defects live in: the authorize, token and revoke rules, and the order of
// webapp-api's checks.
type fakeMultiPaaS struct {
	t      *testing.T
	server *httptest.Server

	mu              sync.Mutex
	deny            bool                        // authorize redirects with error=access_denied
	accessTTL       int                         // expires_in for every minted pair
	nextVersion     int                         // last version minted for a created record
	nextRecordID    int                         // last id minted for a created record
	codes           map[string]pendingCode      // code -> what it was issued for
	chains          map[string]*chain           // any token ever minted -> its chain
	refreshes       int                         // refresh grants answered
	unlisted        []string                    // app-tenant ids AppTenants leaves out though a client-level caller can still enter them
	revokes         []url.Values                // revoke forms received
	entitlements    []entitlement               // what myTenants answers
	apps            map[string][]fakeRow        // client id -> its apps
	tenants         map[string][]fakeRow        // app id -> its app-tenants
	scopedApps      map[string]fakeRow          // app-tenant id -> its app
	environments    map[string][]fakeEnv        // app id -> its environments, the default first
	observedOrigins map[string][]map[string]any // environment id -> the origins calls came from that it didn't allow
	originsRefusal  *fakeRefusal                // the refusal the next allowed-origins set gets, as the API words it
	originsWriter   func(origins []any) []any   // another writer's change, applied to an environment's stored origins just before each set lands
	originsEnforced bool                        // whether the stage refuses origins off an environment's list
	envTenants      map[string][]fakeRow        // environment id -> its app-tenants
	envsMinted      map[string]int              // app id -> environment ids handed out, so a removal never frees one
	urlNames        map[string][]map[string]any // "client:<id>", "app:<id>" or "env:<id>" -> its URL names, newest first
	retiredAppNames map[string]map[string]any   // an app URL name another app held before -> that app's {id, name}
	clientRenamed   bool                        // the client's URL name changed once; another rename is too soon
	sites           *fakeSites                  // the site operations' state and the stand-in for S3 and the sites edge; set by siteFake
	refuseOperation map[string]string           // operation -> the site refusal code it answers, with the server's message
	scopes          []string                    // X-MultiPaaS-Scope per GraphQL request ("" when absent)
	refused         map[string]bool             // client ids myTenants lists but the scope check refuses
	nameless        bool                        // the signed-in user has no name
	hangToken       bool                        // the token endpoint never answers
	redirectTo      string                      // the token endpoint answers 307 to this URL
	failRevoke      bool                        // the revoke endpoint answers HTTP 500
	profile         string                      // MULTIPAAS_PROFILE for every command run against the fake
	onGraphQL       func(operation string)      // runs on each GraphQL request, before it is answered
	release         chan struct{}               // closed at cleanup, to free handlers that never answer
	accessTokens    map[string]bool             // every access token minted, so a refresh grant can refuse one

	entities                     map[string][]map[string]any // app id -> its entities, as model show reads them
	fields                       map[string][]map[string]any // entity id -> its fields
	enumTypes                    map[string][]map[string]any // app id -> its enum types
	constraints                  map[string][]map[string]any // entity id -> its constraints
	revisions                    map[string]int              // app id -> how many revisions its model has
	operations                   []string                    // the name of every operation received, in order
	generators                   map[string][]int            // app id -> the generator of rev-1..rev-N; a missing entry means 10 for every revision
	latestGenerator              int                         // the newest generator the platform has; 0 means 10
	mutations                    []map[string]any            // the variables of every model mutation received
	noModelEdit                  bool                        // the signed-in user lacks model.edit
	refuseChange                 [2]string                   // a model mutation is refused with this code and message
	failVersion                  bool                        // LatestModelRevision answers HTTP 500
	records                      map[string][]map[string]any // entity id -> its live records, newest first; appWide marks the application's own
	recordScopes                 []string                    // the scope variable of every Records read ("" when absent)
	recordReads                  []recordRead                // every Records, RecordsCount, RecordsAggregate and RecordsGroups request received
	aggregate                    json.RawMessage             // what RecordsAggregate answers as the aggregate
	groups                       json.RawMessage             // what RecordsGroups answers as the groups
	refuseRecords                []map[string]any            // when set, one field error, and every records read is refused as VALIDATION with it
	afterRecordsPage             func(f *fakeMultiPaaS)      // when set, runs after each Records page is answered
	omitNextCursor               bool                        // Records pages carry no nextCursor
	cursorCycle                  []string                    // when set, the nth Records page's nextCursor is cursorCycle[n mod len] and the sixth page ends the list
	lastQuery                    string                      // the query text of the GraphQL request being answered
	oauthClients                 []map[string]any            // the application's sign-in clients
	signIns                      []map[string]any            // the sign-ins SignIns answers
	signInVariables              []map[string]any            // the variables of every SignIns query, in order
	endSignInAnswer              map[string]any              // when set, the data EndSignIn answers with
	appIdentities                []map[string]any            // the application's app identities
	identitySeq                  int                         // app identities created so far; ids are never reused
	appsMinted                   map[string]int              // client id -> application ids handed out, so a delete never frees one
	deployers                    []map[string]any            // the application's deployers
	deployerSeq                  int                         // deployers created so far; ids are never reused
	secretSeq                    int                         // app identity secrets created so far; ids are never reused
	noManageOAuth                bool                        // the signed-in user lacks application.manage_oauth
	mcpSignInDays                map[string]int              // application id -> how long agents stay signed in to its MCP server; absent means 7
	mcpApplicationNull           bool                        // McpSignIn answers application: null, as the server does for an application the caller cannot see
	scopedEnvNull                bool                        // an app-tenant-level read returns the app-tenant's environment as null
	removeNoData                 bool                        // removeEnvironment, deleteAppTenant and deleteApplication answer HTTP 200 with {"data":null} and no errors
	deleteNoDate                 bool                        // deleteEnvironment, deleteAppTenant and deleteApplication answer without destroysAt
	deployerID, deployerSecret   string                      // the deployer the fake knows; empty for none
	envClientID, envClientSecret string                      // MULTIPAAS_CLIENT_ID and _SECRET the CLI runs with
	deployerTokens               map[string]bool             // access tokens minted by the client-credentials grant
	deployerMints                int                         // client-credentials grants answered
	refuseFirstDeployerToken     bool                        // the first deployer token is refused, as an expired one is
	noManageApp                  bool                        // the signed-in user lacks access.manage.application
	noCreateApp                  bool                        // the signed-in user lacks client.applications.create
	roles                        []map[string]any            // the application's roles; appTenant is nil for an application role
	assignments                  []map[string]any            // role assignments: id, roleId, userId, appTenant
	roleSeq                      int                         // roles created so far; ids are never reused
	assignmentSeq                int                         // assignments created so far; ids are never reused
	actions                      []map[string]any            // the application's live actions, as the API shows them
	actionSeq                    int                         // actions created so far; ids are never reused
	actionReads                  []map[string]any            // the variables of each Actions and ActionRuns query, with the scope it was sent in
	actionRuns                   []map[string]any            // runs of every action, each with an actionId; newest first, as the API lists them
	actionNextRunAt              any                         // the nextRunAt of an action saved from now on; null unless set

	imports          map[string]*fakeImport // import id -> its state
	uploads          map[string]fakeUpload  // File id -> what its PUT received
	importReads      int                    // DataImport reads answered
	refuseUpload     bool                   // the presigned PUT answers 403
	refuseImport     [2]string              // an import mutation is refused with this code and message
	refuseRead       [2]string              // a DataImport read is refused with this code and message
	refuseReadFields []map[string]any       // when set, a refused DataImport read is a VALIDATION refusal naming these fields
	invitationRows   []map[string]any       // the invitations ImportInvitations and TenantInvitations list, filtered by the where it is sent
	invitationWheres []map[string]any       // the where of every ImportInvitations and TenantInvitations read
	reissued         map[string]any         // what ReissueImportInvitations answers: reissued and skipped
	failReport       bool                   // GET /report answers HTTP 500
	reportLines      []map[string]any       // GET /report serves these, one JSON line each
	statusQueue      map[string][]string    // import id -> the statuses its later DataImport reads answer
	fileCount        int                    // files registered so far, for part-N and file-N

	members          map[string][]map[string]any // app-tenant id -> its members, newest first
	refuseInvitation [2]string                   // InviteMember and UpdateInvitation are refused with this code and message
	refuseTenantRead [2]string                   // TenantInvitations is refused with this code and message
	invitationSeq    int                         // invitations created so far; ids are never reused
	emailed          []string                    // the address of every invitation the server would have emailed, in order

	feedback   []map[string]any // the reports submitted, newest last
	cliVersion string           // X-MultiPaaS-Cli-Version of the latest GraphQL request
	autoSend   bool             // the signed-in user's feedback auto-send setting

	rawAnswers  []map[string]any // what the server answers each api command document, in order
	rawRequests []map[string]any // the query and variables of each api command document received
	rawStatus   int              // HTTP status of rawAnswers; 200 when zero
}

type pendingCode struct{ redirectURI, challenge string }

// chain is one sign-in's rotation chain: the live pair, every refresh token already used, and whether it is revoked.
type chain struct {
	access, refresh string
	used            map[string]bool
	revoked         bool
	deadAccess      bool // the access token is refused although the chain is live
}

type entitlement struct{ clientID, clientName, applicationID, appTenantID string }

// env is the environment an app-tenant lives in; the empty string reads as the default environment.
type fakeRow struct{ id, name, env, retiredAt string }

type fakeEnv struct {
	id, name  string
	isDefault bool
	// protectionSet says a protect or unprotect has run; until then the default environment is protected and the rest are not.
	protectionSet, protected bool
	// redirects is each sign-in client's callback URLs in this environment, by oauth client id.
	redirects map[string][]any
	// origins is the environment's custom allowed origins, as last set.
	origins []any
	// publishers is the deployers allowed to publish the environment's site.
	publishers []map[string]any
}

// redirectSets lists the non-empty callback sets, as the API does.
func (e fakeEnv) redirectSets() []map[string]any {
	sets := []map[string]any{}
	for _, client := range slices.Sorted(maps.Keys(e.redirects)) {
		if len(e.redirects[client]) > 0 {
			sets = append(sets, map[string]any{"oauthClientId": client, "uris": e.redirects[client]})
		}
	}
	return sets
}

func (e fakeEnv) deletionProtected() bool {
	if e.protectionSet {
		return e.protected
	}
	return e.isDefault
}

func newFakeMultiPaaS(t *testing.T) *fakeMultiPaaS {
	fake := &fakeMultiPaaS{
		t: t, accessTTL: 3600,
		codes: map[string]pendingCode{}, chains: map[string]*chain{},
		apps: map[string][]fakeRow{}, tenants: map[string][]fakeRow{}, scopedApps: map[string]fakeRow{}, environments: map[string][]fakeEnv{}, envsMinted: map[string]int{}, urlNames: map[string][]map[string]any{}, retiredAppNames: map[string]map[string]any{}, appsMinted: map[string]int{}, envTenants: map[string][]fakeRow{}, refused: map[string]bool{},
		release: make(chan struct{}), accessTokens: map[string]bool{}, deployerTokens: map[string]bool{},
		entities: map[string][]map[string]any{}, fields: map[string][]map[string]any{}, enumTypes: map[string][]map[string]any{}, constraints: map[string][]map[string]any{}, revisions: map[string]int{}, generators: map[string][]int{},
		records: map[string][]map[string]any{},
		imports: map[string]*fakeImport{}, uploads: map[string]fakeUpload{}, statusQueue: map[string][]string{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /oauth/authorize", fake.authorize)
	mux.HandleFunc("POST /oauth/token", fake.token)
	mux.HandleFunc("POST /oauth/revoke", fake.revoke)
	mux.HandleFunc("POST /graphql", fake.graphql)
	mux.HandleFunc("PUT /upload/{id}", fake.receiveUpload)
	mux.HandleFunc("GET /report", fake.serveReport)
	fake.server = httptest.NewServer(mux)
	t.Cleanup(fake.server.Close)
	t.Cleanup(func() { close(fake.release) })
	return fake
}

func (f *fakeMultiPaaS) origins(string) (origins, error) {
	return origins{api: f.server.URL, webappAPI: f.server.URL}, nil
}

// authorize mirrors the server's authorize endpoint plus an instant consent: a bad client or redirect is a 400 with no
// redirect; otherwise the browser is sent back to the loopback with a code (or access_denied) and the state.
func (f *fakeMultiPaaS) authorize(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	redirectURI := query.Get("redirect_uri")
	if query.Get("client_id") != developerClientID || !developerRedirect.MatchString(redirectURI) {
		http.Error(w, "Invalid client_id or redirect_uri.", http.StatusBadRequest)
		return
	}
	back, _ := url.Parse(redirectURI)
	answer := url.Values{"state": {query.Get("state")}}
	f.mu.Lock()
	switch {
	case query.Get("response_type") != "code":
		answer.Set("error", "unsupported_response_type")
	case !codeChallenge.MatchString(query.Get("code_challenge")) || query.Get("code_challenge_method") != "S256":
		answer.Set("error", "invalid_request")
	case f.deny:
		answer.Set("error", "access_denied")
	default:
		code := randomToken()
		f.codes[code] = pendingCode{redirectURI: redirectURI, challenge: query.Get("code_challenge")}
		answer.Set("code", code)
	}
	f.mu.Unlock()
	back.RawQuery = answer.Encode()
	http.Redirect(w, r, back.String(), http.StatusFound)
}

// token mirrors the server's token endpoint: form-encoded only; a code is single-use and bound to its redirect and
// verifier; a refresh rotates the pair, and a reused refresh token revokes the whole chain.
func (f *fakeMultiPaaS) token(w http.ResponseWriter, r *http.Request) {
	form, ok := f.form(w, r)
	if !ok {
		return
	}
	f.mu.Lock()
	if f.hangToken {
		f.mu.Unlock()
		<-f.release
		return
	}
	if f.redirectTo != "" {
		f.mu.Unlock()
		http.Redirect(w, r, f.redirectTo, http.StatusTemporaryRedirect)
		return
	}
	defer f.mu.Unlock()
	switch form.Get("grant_type") {
	case "authorization_code":
		pending, ok := f.codes[form.Get("code")]
		delete(f.codes, form.Get("code"))
		if !ok || pending.redirectURI != form.Get("redirect_uri") || challengeFor(form.Get("code_verifier")) != pending.challenge {
			oauthRefusal(w, "invalid_grant", "The authorization code is invalid.")
			return
		}
		f.mint(w, &chain{used: map[string]bool{}})
	case "refresh_token":
		f.refreshes++
		presented := form.Get("refresh_token")
		if f.accessTokens[presented] {
			oauthRefusal(w, "invalid_grant", "The refresh token is invalid.")
			return
		}
		current, ok := f.chains[presented]
		if ok && current.used[presented] {
			current.revoked = true
		}
		if !ok || current.revoked || current.used[presented] {
			oauthRefusal(w, "invalid_grant", "The refresh token is invalid.")
			return
		}
		time.Sleep(20 * time.Millisecond) // widen the window two unlocked refreshes would race in
		current.used[presented] = true
		current.deadAccess = false
		f.mint(w, current)
	case "client_credentials":
		if form.Get("client_id") != f.deployerID || form.Get("client_secret") != f.deployerSecret {
			writeJSONResponse(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client", "error_description": "Unknown client, or a wrong or revoked secret."})
			return
		}
		f.deployerMints++
		current := &chain{used: map[string]bool{}, access: randomToken()}
		current.deadAccess = f.refuseFirstDeployerToken && f.deployerMints == 1
		f.chains[current.access], f.deployerTokens[current.access] = current, true
		writeJSONResponse(w, http.StatusOK, map[string]any{"access_token": current.access, "token_type": "Bearer", "expires_in": f.accessTTL})
	default:
		oauthRefusal(w, "unsupported_grant_type", "grant_type must be authorization_code or refresh_token.")
	}
}

// revoke mirrors the server's revoke endpoint: 200 whatever the token, and the developer client's token loses its chain.
func (f *fakeMultiPaaS) revoke(w http.ResponseWriter, r *http.Request) {
	form, ok := f.form(w, r)
	if !ok {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revokes = append(f.revokes, form)
	if f.failRevoke {
		http.Error(w, "revoke failed", http.StatusInternalServerError)
		return
	}
	if current, ok := f.chains[form.Get("token")]; ok {
		current.revoked = true
	}
	w.WriteHeader(http.StatusOK)
}

// graphql mirrors the server's bearer path in its order: cookie, CLI version, bearer, scope. Every
// refusal is HTTP 200 with errors[0].extensions.code.
func (f *fakeMultiPaaS) graphql(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Query         string         `json:"query"`
		OperationName string         `json:"operationName"`
		Variables     map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	scope := r.Header.Get("X-MultiPaaS-Scope")
	f.scopes = append(f.scopes, scope)
	if f.onGraphQL != nil {
		f.onGraphQL(request.OperationName)
	}
	f.cliVersion = r.Header.Get("X-MultiPaaS-Cli-Version")
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if f.deployerTokens[token] {
		scope = f.deployerSlashScope(scope)
	}
	current, known := f.chains[token]
	switch {
	case r.Header.Get("Cookie") != "":
		graphQLRefusal(w, "UNAUTHORIZED", "unauthorized")
	case !supportedCLIVersion(r.Header.Get("X-MultiPaaS-Cli-Version")):
		graphQLRefusal(w, "UNSUPPORTED_CLI_VERSION", "upgrade the multipaas CLI")
	case !known || current.access != token || current.revoked || current.deadAccess:
		graphQLRefusal(w, "UNAUTHORIZED", "unauthorized")
	case scope != "" && !f.entitled(scope):
		graphQLRefusal(w, "UNAUTHORIZED", "unauthorized")
	case request.OperationName == "" && len(f.rawAnswers) > 0:
		f.answerRaw(w, request.Query, request.Variables)
	default:
		f.lastQuery = request.Query
		f.answer(w, request.OperationName, scope, request.Variables)
	}
}

// deployerSlashScope is the slash form the fake answers a deployer's app: or tenant: scope in, so the rest of the fake serves it.
func (f *fakeMultiPaaS) deployerSlashScope(scope string) string {
	if tenant, ok := strings.CutPrefix(scope, "tenant:"); ok {
		for app, rows := range f.tenants {
			if slices.ContainsFunc(rows, func(r fakeRow) bool { return r.id == tenant }) {
				if slashed := f.deployerSlashScope("app:" + app); slashed != "app:"+app {
					return slashed + "/" + tenant
				}
			}
		}
		return scope
	}
	app, ok := strings.CutPrefix(scope, "app:")
	if !ok {
		return scope
	}
	for client, apps := range f.apps {
		if slices.ContainsFunc(apps, func(a fakeRow) bool { return a.id == app }) {
			return client + "/" + app
		}
	}
	return scope
}

// recordRead is one Records or RecordsCount request: its operation, query text and variables.
type recordRead struct {
	operation, query string
	variables        map[string]any
}

// answerRaw answers an api command document: each gets the next of rawAnswers, as the server would send it, and is
// kept in rawRequests. It runs after the token and scope checks, as a resolver would.
func (f *fakeMultiPaaS) answerRaw(w http.ResponseWriter, query string, variables map[string]any) {
	f.rawRequests = append(f.rawRequests, map[string]any{"query": query, "variables": variables})
	answer := f.rawAnswers[0]
	f.rawAnswers = f.rawAnswers[1:]
	status := f.rawStatus
	if status == 0 {
		status = http.StatusOK
	}
	writeJSONResponse(w, status, answer)
}

// answer serves the operations the CLI sends, shaped as the schema shapes them.
func (f *fakeMultiPaaS) answer(w http.ResponseWriter, operation, scope string, variables map[string]any) {
	parts := strings.Split(scope, "/")
	f.operations = append(f.operations, operation)
	if code, ok := f.refuseOperation[operation]; ok {
		graphQLRefusal(w, code, siteRefusalMessages[code])
		return
	}
	switch operation {
	case "Me":
		var name any = "Dev"
		if f.nameless {
			name = nil
		}
		writeData(w, map[string]any{"me": map[string]any{"id": "user-1", "email": "dev@example.com", "name": name}})
	case "MyTenants":
		options := []map[string]any{}
		for _, e := range f.entitlements {
			options = append(options, map[string]any{
				"client":        map[string]any{"id": e.clientID, "name": e.clientName},
				"applicationId": nullable(e.applicationID),
				"appTenantId":   nullable(e.appTenantID),
			})
		}
		writeData(w, map[string]any{"myTenants": options})
	case "Applications":
		if scope == "" {
			graphQLRefusal(w, "UNAUTHORIZED", "unauthorized") // requireTenant: no client selected
			return
		}
		writeData(w, map[string]any{"applications": page(f.apps[parts[0]], variables)})
	case "CreateApplication":
		f.createApplication(w, parts, variables)
	case "DeleteApplication":
		f.deleteApplication(w, parts, variables)
	case "CreateAppTenant":
		f.createAppTenant(w, parts, variables)
	case "AppTenants":
		apps := []fakeRow{}
		if inEnv, scoped := strings.CutPrefix(scope, "env:"); scoped {
			for app, envs := range f.environments {
				if slices.ContainsFunc(envs, func(e fakeEnv) bool { return e.id == inEnv }) {
					apps = f.tenantsInEnvironment(app, inEnv)
				}
			}
		} else if len(parts) >= 2 {
			apps = f.tenantsInEnvironment(parts[1], f.defaultEnvironment(parts[1]))
		}
		apps = slices.DeleteFunc(apps, func(row fakeRow) bool { return slices.Contains(f.unlisted, row.id) })
		includeDeleted, _ := variables["includeDeleted"].(bool)
		if includeRetired, _ := variables["includeRetired"].(bool); !includeRetired && !includeDeleted {
			apps = slices.DeleteFunc(apps, func(row fakeRow) bool { return row.retiredAt != "" })
		}
		writeData(w, map[string]any{"appTenants": page(apps, variables)})
	case "DeactivateAppTenant", "DeleteAppTenant":
		f.deactivateAppTenant(w, operation, parts, variables)
	case "Environments", "EnvironmentRedirectUriSets", "CreateEnvironment", "RenameEnvironment", "SetEnvironmentDeletionProtection", "SetEnvironmentRedirectUris", "RemoveEnvironment", "DeleteEnvironment":
		f.manageEnvironments(w, operation, parts[0], appOf(parts), variables)
	case "AllowDeployerSitePublishing", "RevokeDeployerSitePublishing":
		f.manageSitePublishers(w, operation, variables)
	case "ClientUrlName", "RenameClientUrlName", "ApplicationUrlName", "RenameApplicationUrlName", "EnvironmentUrlNames", "RenameEnvironmentUrlName":
		f.manageURLNames(w, operation, parts, variables)
	case "EnvironmentAllowedOrigins", "SetEnvironmentAllowedOrigins":
		f.manageOrigins(w, operation, parts[0], appOf(parts), variables)
	case "Sites", "CreateSiteDeployment", "PublishSiteDeployment", "RemoveEnvironmentSite", "DeleteApplicationSite":
		f.manageSites(w, operation, parts, variables)
	case "ScopedAppTenant":
		scopedApp := f.scopedApps[parts[len(parts)-1]]
		tenant, _ := f.tenantRow(scopedApp.id, parts[len(parts)-1])
		if f.scopedEnvNull {
			tenant.env = noEnvironment
		}
		writeData(w, map[string]any{"me": map[string]any{
			"application": map[string]any{"id": scopedApp.id, "name": scopedApp.name},
			"appTenant":   map[string]any{"id": tenant.id, "name": tenant.name, "environment": fakeEnvironment(cmp.Or(tenant.env, f.defaultEnvironment(scopedApp.id)))},
		}})
	case "Entities":
		writeData(w, map[string]any{"entities": pageOf(f.entities[appOf(parts)], variables)})
	case "EnumTypes":
		writeData(w, map[string]any{"enumTypes": pageOf(f.enumTypes[appOf(parts)], variables)})
	case "Field":
		writeData(w, map[string]any{"field": f.fieldByID(variables["id"].(string))})
	case "Fields":
		writeData(w, map[string]any{"fields": pageOf(f.fields[variables["entityId"].(string)], variables)})
	case "Constraints":
		writeData(w, map[string]any{"constraints": pageOf(f.constraints[variables["entityId"].(string)], variables)})
	case "LatestModelRevision":
		if f.failVersion {
			http.Error(w, "unavailable", http.StatusInternalServerError)
			return
		}
		items := []map[string]any{}
		if n := f.revisions[appOf(parts)]; n > 0 {
			items = append(items, map[string]any{"id": fmt.Sprintf("rev-%d", n)})
		}
		writeData(w, map[string]any{"modelRevisions": map[string]any{"items": items}})
	case "CreateEntity", "UpdateEntity", "RetireEntity", "DeleteEntity", "CreateEnumType", "UpdateEnumType", "RetireEnumType", "DeleteEnumType", "CreateField", "UpdateField", "RetireField", "DeleteField", "CreateConstraint", "RetireConstraint", "DeleteConstraint":
		f.mutateModel(w, operation, parts, variables)
	case "ModelRevisions":
		if appOf(parts) == "" {
			graphQLRefusal(w, "UNAUTHORIZED", "unauthorized")
			return
		}
		writeData(w, map[string]any{"modelRevisions": pageOf(f.revisionRows(appOf(parts)), variables)})
	case "LatestGeneratorVersion":
		if appOf(parts) == "" {
			graphQLRefusal(w, "UNAUTHORIZED", "unauthorized")
			return
		}
		writeData(w, map[string]any{"latestGeneratorVersion": cmp.Or(f.latestGenerator, 10)})
	case "CreateModelRevision":
		f.createRevision(w, appOf(parts))
	case "ApiSchema":
		var n int
		revisionID, _ := variables["revisionId"].(string)
		switch _, err := fmt.Sscanf(revisionID, "rev-%d", &n); {
		case appOf(parts) == "":
			graphQLRefusal(w, "UNAUTHORIZED", "unauthorized")
		case err != nil || n < 1 || n > f.revisions[appOf(parts)]:
			graphQLRefusal(w, "NOT_FOUND", "modelRevision not found")
		default:
			writeData(w, map[string]any{"apiSchema": "type Query {\n  me: String\n}\n# " + revisionID + "\n"})
		}
	case "ApiSchemaDiff":
		from, _ := variables["fromRevisionId"].(string)
		to, _ := variables["toRevisionId"].(string)
		switch {
		case appOf(parts) == "":
			graphQLRefusal(w, "UNAUTHORIZED", "unauthorized")
		case !f.hasRevision(appOf(parts), from) || !f.hasRevision(appOf(parts), to):
			graphQLRefusal(w, "NOT_FOUND", "modelRevision not found")
		default:
			change := func(kind string) []map[string]any {
				return []map[string]any{{"type": kind, "description": from + " to " + to}}
			}
			lists := map[string][]map[string]any{
				"breaking":  change("FIELD_REMOVED"),
				"dangerous": {},
				"added":     change("FIELD_ADDED"),
				"changed":   change("DESCRIPTION_CHANGED"),
			}
			selected := map[string]any{}
			for name, list := range lists {
				if regexp.MustCompile(`\b` + name + `\s*\{`).MatchString(f.lastQuery) {
					selected[name] = list
				}
			}
			writeData(w, map[string]any{"apiSchemaDiff": selected})
		}
	case "Records", "RecordsCount", "RecordsAggregate", "RecordsGroups":
		scope, _ := variables["scope"].(string)
		f.recordScopes = append(f.recordScopes, scope)
		f.recordReads = append(f.recordReads, recordRead{operation: operation, query: f.lastQuery, variables: variables})
		if f.refuseRecords != nil {
			graphQLValidation(w, fmt.Sprintf("validation failed for field: %s", f.refuseRecords[0]["field"]), f.refuseRecords)
			return
		}
		rows := slices.DeleteFunc(slices.Clone(f.records[variables["entityId"].(string)]), func(r map[string]any) bool {
			appWide := r["appWide"] == true
			return (scope == "APP_WIDE" && !appWide) || (scope == "TENANT" && appWide)
		})
		if reference, ok := variables["reference"].(map[string]any); ok {
			rows = slices.DeleteFunc(slices.Clone(rows), func(r map[string]any) bool {
				return r["data"].(map[string]any)[reference["fieldId"].(string)] != reference["recordId"]
			})
		}
		if operation == "RecordsAggregate" {
			page := map[string]any{"aggregate": f.aggregate}
			if variables["count"] == true {
				page["totalCount"] = len(rows)
			}
			writeData(w, map[string]any{"records": page})
			return
		}
		if operation == "RecordsGroups" {
			writeData(w, map[string]any{"records": map[string]any{"groups": f.groups}})
			return
		}
		if operation == "RecordsCount" {
			writeData(w, map[string]any{"records": map[string]any{"totalCount": len(rows)}})
			return
		}
		for i, row := range rows {
			rows[i] = withFiles(row)
		}
		page := recordPage(rows, variables)
		if len(f.cursorCycle) > 0 {
			n := len(f.recordReads) - 1
			info := page["pageInfo"].(map[string]any)
			info["nextCursor"] = f.cursorCycle[n%len(f.cursorCycle)]
			info["hasMore"] = n < 5
		}
		if f.omitNextCursor {
			page["pageInfo"].(map[string]any)["nextCursor"] = nil
		}
		writeData(w, map[string]any{"records": page})
		if f.afterRecordsPage != nil {
			f.afterRecordsPage(f)
		}
	case "Record":
		i := slices.IndexFunc(f.records[variables["entityId"].(string)], func(r map[string]any) bool {
			return r["id"] == variables["id"] && recordInScope(r, parts, false)
		})
		if i < 0 {
			writeData(w, map[string]any{"record": nil})
			return
		}
		writeData(w, map[string]any{"record": withFiles(f.records[variables["entityId"].(string)][i])})
	case "CreateRecord", "UpdateRecord", "RetireRecord", "DeleteRecord":
		f.writeRecord(w, operation, parts, variables)
	case "RequestRecordFileUpload":
		f.requestRecordFileUpload(w, variables)
	case "OAuthClients", "CreateOAuthClient", "UpdateOAuthClient":
		f.manageOAuth(w, operation, parts, variables)
	case "McpSignIn", "UpdateMcpSignIn":
		f.manageMCPSignIn(w, operation, parts, variables)
	case "SignIns":
		f.signInVariables = append(f.signInVariables, variables)
		if appOf(parts) == "" || f.noManageOAuth {
			graphQLRefusal(w, "UNAUTHORIZED", "unauthorized")
			return
		}
		writeData(w, map[string]any{"signIns": append([]map[string]any{}, f.signIns...)})
	case "EndSignIn":
		f.mutations = append(f.mutations, variables)
		if appOf(parts) == "" || f.noManageOAuth {
			graphQLRefusal(w, "UNAUTHORIZED", "unauthorized")
			return
		}
		if f.endSignInAnswer != nil {
			writeData(w, f.endSignInAnswer)
			return
		}
		input, _ := variables["input"].(map[string]any)
		i := slices.IndexFunc(f.signIns, func(signIn map[string]any) bool { return signIn["id"] == input["id"] })
		if i < 0 {
			graphQLRefusal(w, "NOT_FOUND", "signIn not found")
			return
		}
		if f.signIns[i]["status"] == "active" {
			f.signIns[i]["status"], f.signIns[i]["endedAt"], f.signIns[i]["endReason"] = "revoked", "2026-12-03T10:00:00.000Z", "ended_by_manager"
		}
		writeData(w, map[string]any{"endSignIn": f.signIns[i]})
	case "AppIdentities", "CreateAppIdentity", "CreateAppIdentitySecret", "RevokeAppIdentitySecret", "RetireAppIdentity", "DeleteAppIdentity":
		f.manageAppIdentity(w, operation, parts, variables)
	case "Deployers", "CreateDeployer", "RetireDeployer", "DeleteDeployer":
		f.manageDeployers(w, operation, variables)
	case "Roles", "PermissionCatalog", "CreateRole", "UpdateRole", "RoleAssignments", "AssignRole", "UnassignRole":
		f.manageRoles(w, operation, parts, variables)
	case "Actions", "CreateAction", "UpdateAction", "DeleteAction", "ActionRuns":
		f.manageActions(w, operation, parts, variables)
	case "CreateDataImport", "AddDataImportFile", "RemoveDataImportFile", "CheckDataImport", "RunDataImport", "DeleteDataImport", "DataImport":
		f.dataImport(w, operation, parts, variables)
	case "ImportInvitations", "TenantInvitations", "ReissueImportInvitations":
		f.importInvitations(w, operation, parts, variables)
	case "InviteMember", "UpdateInvitation":
		f.manageInvitations(w, operation, parts, variables)
	case "TenantMembers":
		if scope == "" {
			graphQLRefusal(w, "UNAUTHORIZED", "unauthorized") // requireTenant: no client selected
			return
		}
		writeData(w, map[string]any{"members": pageOf(f.members[fmt.Sprint(variables["appTenantId"])], variables)})
	case "SubmitFeedback":
		f.submitFeedback(w, parts, variables)
	case "FeedbackSetting":
		writeData(w, map[string]any{"feedbackSetting": map[string]any{"autoSend": f.autoSend}})
	case "SetFeedbackSetting":
		f.mutations = append(f.mutations, variables)
		f.autoSend, _ = variables["autoSend"].(bool)
		writeData(w, map[string]any{"setFeedbackSetting": map[string]any{"autoSend": f.autoSend}})
	case "MyFeedback":
		newestFirst := slices.Clone(f.feedback)
		slices.Reverse(newestFirst)
		writeData(w, map[string]any{"myFeedback": pageOf(newestFirst, variables)})
	case "MyFeedbackReport":
		i := slices.IndexFunc(f.feedback, func(r map[string]any) bool { return r["id"] == variables["id"] })
		if i < 0 {
			writeData(w, map[string]any{"myFeedbackReport": nil})
			return
		}
		writeData(w, map[string]any{"myFeedbackReport": f.feedback[i]})
	case "AddMyFeedbackNote":
		f.addMyFeedbackNote(w, variables)
	default:
		http.Error(w, "unknown operation "+operation, http.StatusBadRequest)
	}
}

// entitled mirrors the server's scope check: a client-level entitlement covers any app and app-tenant
// under its client; an app-tenant-level one covers exactly its own application and app-tenant.
func (f *fakeMultiPaaS) entitled(scope string) bool {
	if env, ok := strings.CutPrefix(scope, "env:"); ok {
		return f.entitledToEnvironment(env)
	}
	parts := strings.Split(scope, "/")
	if len(parts) > 3 || slices.Contains(parts, "") || f.refused[parts[0]] {
		return false
	}
	parts = append(parts, "", "")
	for _, e := range f.entitlements {
		if e.clientID == parts[0] && e.appTenantID == "" && f.enterable(parts[1], parts[2]) {
			return true
		}
		if e.clientID == parts[0] && e.appTenantID != "" && e.appTenantID == parts[2] && e.applicationID == parts[1] {
			return true
		}
	}
	return false
}

// watchScope records the operation of every request sent in scope, in a slice it returns a pointer to.
func (f *fakeMultiPaaS) watchScope(scope string) *[]string {
	var seen []string
	f.onGraphQL = func(operation string) {
		if f.scopes[len(f.scopes)-1] == scope {
			seen = append(seen, operation)
		}
	}
	return &seen
}

// enterable is whether a client-level caller may enter an app-tenant of app: none named is the application itself, else
// one that exists, in a live environment of that application, and isn't deleted.
func (f *fakeMultiPaaS) enterable(app, tenant string) bool {
	if tenant == "" {
		return true
	}
	row, found := f.tenantRow(app, tenant)
	if !found || row.retiredAt != "" {
		return false
	}
	if len(f.environments[app]) == 0 {
		return row.env == f.defaultEnvironment(app)
	}
	return slices.ContainsFunc(f.environments[app], func(e fakeEnv) bool { return e.id == row.env })
}

func (f *fakeMultiPaaS) mint(w http.ResponseWriter, current *chain) {
	current.access, current.refresh = randomToken(), randomToken()
	f.chains[current.access], f.chains[current.refresh] = current, current
	f.accessTokens[current.access] = true
	writeJSONResponse(w, http.StatusOK, map[string]any{
		"access_token": current.access, "refresh_token": current.refresh, "token_type": "Bearer", "expires_in": f.accessTTL,
	})
}

// knownClient is the developer client, or the deployer the fake knows.
func (f *fakeMultiPaaS) knownClient(id string) bool {
	return id == developerClientID || (f.deployerID != "" && id == f.deployerID)
}

func (f *fakeMultiPaaS) form(w http.ResponseWriter, r *http.Request) (url.Values, bool) {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		oauthRefusal(w, "invalid_request", "The body must be application/x-www-form-urlencoded.")
		return nil, false
	}
	if err := r.ParseForm(); err != nil || !f.knownClient(r.PostForm.Get("client_id")) {
		writeJSONResponse(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client", "error_description": "Unknown client_id."})
		return nil, false
	}
	return r.PostForm, true
}

// The server's own shapes: a loopback callback URL and a 43-character base64url S256 challenge.
var (
	developerRedirect = regexp.MustCompile(`^http://(?:127\.0\.0\.1|localhost):([1-9]\d{0,4})/callback$`)
	codeChallenge     = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
	cliVersion        = regexp.MustCompile(`^(\d{1,9})\.(\d{1,9})\.(\d{1,9})(?:[-+][0-9A-Za-z.+-]*)?$`)
)

// supportedCLIVersion accepts versions from 0.1.0 up, the oldest CLI the server accepts; a pre-release counts as its release.
func supportedCLIVersion(presented string) bool {
	match := cliVersion.FindStringSubmatch(presented)
	if match == nil {
		return false
	}
	have := [3]int{}
	for i := range have {
		have[i], _ = strconv.Atoi(match[i+1])
	}
	minimum := [3]int{0, 1, 0}
	for i := range have {
		if have[i] != minimum[i] {
			return have[i] > minimum[i]
		}
	}
	return true
}

func page(rows []fakeRow, variables map[string]any) map[string]any {
	input, _ := variables["page"].(map[string]any)
	number, _ := input["page"].(float64)
	size, _ := input["pageSize"].(float64)
	start, end := min(int(number*size), len(rows)), min(int((number+1)*size), len(rows))
	items := []map[string]any{}
	for _, row := range rows[start:end] {
		item := map[string]any{"id": row.id, "name": row.name}
		if row.env != "" {
			item["environment"] = fakeEnvironment(row.env)
		}
		if row.retiredAt != "" {
			item["retiredAt"] = row.retiredAt
			item["deletedAt"] = row.retiredAt
			if deleted, err := time.Parse(time.RFC3339, row.retiredAt); err == nil {
				item["destroysAt"] = deleted.AddDate(0, 0, 30).UTC().Format("2006-01-02T15:04:05.000Z")
			}
		}
		items = append(items, item)
	}
	return map[string]any{"items": items, "pageInfo": map[string]any{"hasMore": end < len(rows)}}
}

// fakeEnvironment is an app-tenant's environment as the server prints it: null outside the caller's scope,
// which a row's env of noEnvironment stands for.
func fakeEnvironment(id string) any {
	if id == noEnvironment {
		return nil
	}
	return map[string]any{"id": id}
}

const noEnvironment = "none"

// manageSitePublishers allows or revokes one deployer on one environment, as the server does.
func (f *fakeMultiPaaS) manageSitePublishers(w http.ResponseWriter, operation string, variables map[string]any) {
	f.mutations = append(f.mutations, variables)
	app, _ := variables["applicationId"].(string)
	e := slices.IndexFunc(f.environments[app], func(e fakeEnv) bool { return e.id == variables["environmentId"] })
	d := slices.IndexFunc(f.deployers, func(d map[string]any) bool { return d["id"] == variables["deployerId"] })
	if e < 0 || d < 0 {
		graphQLRefusal(w, "NOT_FOUND", "not found")
		return
	}
	environment := &f.environments[app][e]
	granted := slices.IndexFunc(environment.publishers, func(p map[string]any) bool { return p["deployerId"] == variables["deployerId"] })
	switch {
	case operation == "RevokeDeployerSitePublishing" && granted < 0:
		graphQLRefusal(w, "NOT_FOUND", "site publisher not found")
		return
	case operation == "RevokeDeployerSitePublishing":
		environment.publishers = slices.Delete(environment.publishers, granted, granted+1)
	case granted < 0:
		environment.publishers = append(environment.publishers, map[string]any{"deployerId": f.deployers[d]["id"], "deployerName": f.deployers[d]["name"], "addedAt": "2026-12-07T00:00:00Z"})
	}
	writeData(w, map[string]any{strings.ToLower(operation[:1]) + operation[1:]: map[string]any{
		"id": environment.id, "name": environment.name, "sitePublishers": append([]map[string]any{}, environment.publishers...),
	}})
}

// manageDeployers answers the deployer operations; a retired deployer leaves the list.
func (f *fakeMultiPaaS) manageDeployers(w http.ResponseWriter, operation string, variables map[string]any) {
	switch operation {
	case "CreateDeployer":
		f.deployerSeq++
		created := map[string]any{"id": fmt.Sprintf("deployer-%d", f.deployerSeq), "name": variables["input"].(map[string]any)["name"], "lastFour": "abcd", "createdAt": "2026-11-08T00:00:00Z", "lastUsedAt": nil}
		f.deployers = append(f.deployers, created)
		writeData(w, map[string]any{"createDeployer": map[string]any{"deployer": created, "secret": "secret-abcd"}})
	case "RetireDeployer", "DeleteDeployer":
		i := slices.IndexFunc(f.deployers, func(d map[string]any) bool { return d["id"] == variables["id"] })
		if i < 0 {
			graphQLRefusal(w, "NOT_FOUND", "deployer not found")
			return
		}
		retired := f.deployers[i]
		f.deployers = slices.Delete(f.deployers, i, i+1)
		writeData(w, map[string]any{strings.ToLower(operation[:1]) + operation[1:]: map[string]any{"id": retired["id"]}})
	default:
		writeData(w, map[string]any{"application": map[string]any{"deployers": f.deployers}})
	}
}

func nullable(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func writeData(w http.ResponseWriter, data any) {
	writeJSONResponse(w, http.StatusOK, map[string]any{"data": data})
}

func graphQLRefusal(w http.ResponseWriter, code, message string) {
	writeJSONResponse(w, http.StatusOK, map[string]any{
		"data":   nil,
		"errors": []map[string]any{{"message": message, "extensions": map[string]any{"code": code}}},
	})
}

// graphQLRefusalWith is a refusal whose extensions carry more than the code.
func graphQLRefusalWith(w http.ResponseWriter, code, message string, extensions map[string]any) {
	merged := map[string]any{"code": code}
	maps.Copy(merged, extensions)
	writeJSONResponse(w, http.StatusOK, map[string]any{
		"data":   nil,
		"errors": []map[string]any{{"message": message, "extensions": merged}},
	})
}

// graphQLValidation is a VALIDATION refusal naming the fields that failed, as the server's extensions carry them.
func graphQLValidation(w http.ResponseWriter, message string, fieldErrors []map[string]any) {
	writeJSONResponse(w, http.StatusOK, map[string]any{
		"data":   nil,
		"errors": []map[string]any{{"message": message, "extensions": map[string]any{"code": "VALIDATION", "fieldErrors": fieldErrors}}},
	})
}

func oauthRefusal(w http.ResponseWriter, code, description string) {
	writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": code, "error_description": description})
}

func writeJSONResponse(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// mutateModel shares these steps with the server, in order: an application in scope (requireApplication),
// model.edit, then the change, which mints one revision. It does not check the input or that the entity
// exists, which the server does before model.edit. The changed row echoes the input with its id. A field input
// naming enumValues fails variable coercion, so it is answered HTTP 400 with no error code, before any of those steps.
func (f *fakeMultiPaaS) mutateModel(w http.ResponseWriter, operation string, parts []string, variables map[string]any) {
	f.mutations = append(f.mutations, variables)
	if input, ok := variables["input"].(map[string]any); ok && strings.HasSuffix(operation, "Field") {
		if _, named := input["enumValues"]; named {
			writeJSONResponse(w, http.StatusBadRequest, map[string]any{"errors": []map[string]any{{
				"message": "Variable \"$input\" got invalid value; Field \"enumValues\" is not defined by type \"" + operation + "Input\".",
			}}})
			return
		}
	}
	switch {
	case appOf(parts) == "":
		graphQLRefusal(w, "UNAUTHORIZED", "unauthorized")
		return
	case f.noModelEdit:
		graphQLRefusal(w, "UNAUTHORIZED", "unauthorized")
		return
	case f.refuseChange[0] != "":
		graphQLRefusal(w, f.refuseChange[0], f.refuseChange[1])
		return
	}
	changed := map[string]any{"id": "new-1"}
	if input, ok := variables["input"].(map[string]any); ok {
		for key, value := range input {
			changed[key] = value
		}
	}
	for _, id := range []string{"entityId", "fieldId", "constraintId", "enumTypeId"} {
		if value, ok := variables[id]; ok {
			changed["id"] = value
		}
	}
	if input, ok := variables["input"].(map[string]any); ok && strings.HasPrefix(operation, "Update") {
		changed["id"] = input[map[string]string{"UpdateEntity": "entityId", "UpdateField": "fieldId", "UpdateEnumType": "enumTypeId"}[operation]]
	}
	f.revisions[appOf(parts)]++
	writeData(w, map[string]any{strings.ToLower(operation[:1]) + operation[1:]: changed})
}

// appOf is the application a scope names, or "" for a client-only or empty scope.
func appOf(parts []string) string {
	if len(parts) < 2 {
		return ""
	}
	return parts[1]
}

// fieldByID is the field with id on any entity, or nil.
func (f *fakeMultiPaaS) fieldByID(id string) map[string]any {
	for _, fields := range f.fields {
		for _, field := range fields {
			if field["id"] == id {
				return field
			}
		}
	}
	return nil
}

func pageOf(rows []map[string]any, variables map[string]any) map[string]any {
	input, _ := variables["page"].(map[string]any)
	number, _ := input["page"].(float64)
	size, _ := input["pageSize"].(float64)
	start, end := min(int(number*size), len(rows)), min(int((number+1)*size), len(rows))
	return map[string]any{"items": append([]map[string]any{}, rows[start:end]...), "pageInfo": map[string]any{"hasMore": end < len(rows)}}
}

// recordPage is a page of records as the server pages them: after the cursor's record when one is given, else by
// page number, with a nextCursor naming the page's last record.
func recordPage(rows []map[string]any, variables map[string]any) map[string]any {
	input, _ := variables["page"].(map[string]any)
	number, _ := input["page"].(float64)
	size, _ := input["pageSize"].(float64)
	start := int(number * size)
	if cursor, ok := variables["cursor"].(string); ok {
		start = slices.IndexFunc(rows, func(r map[string]any) bool { return "after:"+r["id"].(string) == cursor }) + 1
	}
	start = min(start, len(rows))
	end := min(start+int(size), len(rows))
	items := append([]map[string]any{}, rows[start:end]...)
	var next any
	if len(items) > 0 {
		next = "after:" + items[len(items)-1]["id"].(string)
	}
	return map[string]any{"items": items, "pageInfo": map[string]any{"hasMore": end < len(rows), "nextCursor": next}}
}

// hasRevision is whether id is one of app's API versions, rev-1 to rev-N.
func (f *fakeMultiPaaS) hasRevision(app, id string) bool {
	var n int
	_, err := fmt.Sscanf(id, "rev-%d", &n)
	return err == nil && n >= 1 && n <= f.revisions[app]
}

// generatorOf is the generator rev-n of app was made with.
func (f *fakeMultiPaaS) generatorOf(app string, n int) int {
	if list := f.generators[app]; n >= 1 && n <= len(list) {
		return list[n-1]
	}
	return 10
}

// createRevision answers createModelRevision as the server does: refused with no version yet or when the newest is on the latest generator, else a new version on the latest.
func (f *fakeMultiPaaS) createRevision(w http.ResponseWriter, app string) {
	latest := cmp.Or(f.latestGenerator, 10)
	switch {
	case app == "":
		graphQLRefusal(w, "UNAUTHORIZED", "unauthorized")
	case f.revisions[app] == 0:
		graphQLRefusalWith(w, "CONFLICT", "This application has no API version yet: change its model first.", map[string]any{"reason": "no_api_version"})
	case f.generatorOf(app, f.revisions[app]) >= latest:
		graphQLRefusalWith(w, "CONFLICT", "The newest API version already has the latest features.", map[string]any{"reason": "already_latest"})
	default:
		for n := len(f.generators[app]); n < f.revisions[app]; n++ {
			f.generators[app] = append(f.generators[app], f.generatorOf(app, n+1))
		}
		f.revisions[app]++
		f.generators[app] = append(f.generators[app], latest)
		writeData(w, map[string]any{"createModelRevision": map[string]any{"id": fmt.Sprintf("rev-%d", f.revisions[app]), "createdAt": "2026-10-11T00:00:00.000Z", "generatorVersion": latest}})
	}
}

// revisionRows are an app's revisions as modelRevisions lists them, newest first: rev-n down to rev-1.
func (f *fakeMultiPaaS) revisionRows(app string) []map[string]any {
	rows := []map[string]any{}
	for n := f.revisions[app]; n > 0; n-- {
		rows = append(rows, map[string]any{"id": fmt.Sprintf("rev-%d", n), "createdAt": "2026-10-11T00:00:00.000Z", "generatorVersion": f.generatorOf(app, n)})
	}
	return rows
}

// writeRecord shares these steps with the server: the write lands in the app-tenant in scope, or is app-wide when none is. An
// update merges data into the record after dropping clearFieldIds, as the server's does; it does not
// check the data against the entity's fields. An update with expectedVersion is refused with CONFLICT unless it matches the
// record's version, and every update changes the version.
func (f *fakeMultiPaaS) writeRecord(w http.ResponseWriter, operation string, parts []string, variables map[string]any) {
	f.mutations = append(f.mutations, variables)
	input := variables["input"].(map[string]any)
	entity := input["entityId"].(string)
	field := strings.ToLower(operation[:1]) + operation[1:]
	if operation == "CreateRecord" {
		stamp := "2026-10-11T00:00:00.000Z"
		f.nextVersion++
		f.nextRecordID++
		created := map[string]any{"id": fmt.Sprintf("record-%d", f.nextRecordID), "appWide": len(parts) < 3, "data": input["data"], "createdAt": stamp, "updatedAt": stamp, "version": fmt.Sprintf("version-%d", f.nextVersion)}
		f.records[entity] = append([]map[string]any{created}, f.records[entity]...)
		writeData(w, map[string]any{field: withFiles(created)})
		return
	}
	i := slices.IndexFunc(f.records[entity], func(r map[string]any) bool {
		return r["id"] == input["recordId"] && recordInScope(r, parts, true)
	})
	if i < 0 {
		graphQLRefusal(w, "NOT_FOUND", "record not found")
		return
	}
	record := maps.Clone(f.records[entity][i])
	if operation == "RetireRecord" || operation == "DeleteRecord" {
		f.records[entity] = slices.Delete(f.records[entity], i, i+1)
		writeData(w, map[string]any{field: withFiles(record)})
		return
	}
	if expected, ok := input["expectedVersion"].(string); ok && expected != record["version"] {
		graphQLRefusal(w, "CONFLICT", "record has changed since that version")
		return
	}
	record["version"] = fmt.Sprintf("%v+", record["version"])
	data := maps.Clone(record["data"].(map[string]any))
	cleared, _ := input["clearFieldIds"].([]any)
	for _, id := range cleared {
		delete(data, id.(string))
	}
	maps.Copy(data, input["data"].(map[string]any))
	record["data"] = data
	f.records[entity][i] = record
	writeData(w, map[string]any{field: withFiles(record)})
}

// recordInScope is the server's record policy: an app-wide request reaches only app-wide records, and a tenant
// request reads its tenant's records and the app-wide ones but writes only its tenant's.
func recordInScope(record map[string]any, parts []string, write bool) bool {
	if len(parts) < 3 {
		return record["appWide"] == true
	}
	return !write || record["appWide"] != true
}

// createApplication shares these steps with the server, in order: a client in scope (requireTenant),
// then client.applications.create, then the insert.
func (f *fakeMultiPaaS) createApplication(w http.ResponseWriter, parts []string, variables map[string]any) {
	f.mutations = append(f.mutations, variables)
	client := parts[0]
	if client == "" || f.noCreateApp {
		graphQLRefusal(w, "UNAUTHORIZED", "unauthorized")
		return
	}
	name, _ := variables["input"].(map[string]any)["name"].(string)
	f.appsMinted[client] = max(f.appsMinted[client], len(f.apps[client])) + 1
	created := fakeRow{id: fmt.Sprintf("app-new-%d", f.appsMinted[client]), name: name}
	f.apps[client] = append(f.apps[client], created)
	writeData(w, map[string]any{"createApplication": map[string]any{"id": created.id, "name": created.name}})
}

// deleteApplication shares these steps with the server, in order: a client in scope, a live application of that client,
// then access.manage.application, then the delete.
func (f *fakeMultiPaaS) deleteApplication(w http.ResponseWriter, parts []string, variables map[string]any) {
	f.mutations = append(f.mutations, variables)
	if f.removeNoData {
		writeData(w, nil)
		return
	}
	client := parts[0]
	if client == "" {
		graphQLRefusal(w, "UNAUTHORIZED", "unauthorized")
		return
	}
	id, _ := variables["input"].(map[string]any)["id"].(string)
	at := slices.IndexFunc(f.apps[client], func(row fakeRow) bool { return row.id == id })
	if at < 0 {
		graphQLRefusal(w, "NOT_FOUND", "application not found")
		return
	}
	if f.noManageApp {
		graphQLRefusal(w, "UNAUTHORIZED", "unauthorized")
		return
	}
	f.apps[client] = slices.Delete(f.apps[client], at, at+1)
	answer := map[string]any{"id": id}
	if !f.deleteNoDate {
		answer["destroysAt"] = "2026-12-15T12:00:00.000Z"
	}
	writeData(w, map[string]any{"deleteApplication": answer})
}

// createAppTenant shares these steps with the server, in order: an application in scope, then
// access.manage.application, then the insert.
func (f *fakeMultiPaaS) createAppTenant(w http.ResponseWriter, parts []string, variables map[string]any) {
	f.mutations = append(f.mutations, variables)
	app := appOf(parts)
	env, inEnv := strings.CutPrefix(parts[0], "env:")
	if (app == "" && !inEnv) || f.noManageApp {
		graphQLRefusal(w, "UNAUTHORIZED", "unauthorized")
		return
	}
	name, _ := variables["input"].(map[string]any)["name"].(string)
	if inEnv {
		created := fakeRow{id: fmt.Sprintf("tenant-env-%d", f.envTenantCount()+1), name: name}
		f.envTenants[env] = append(f.envTenants[env], created)
		writeData(w, map[string]any{"createAppTenant": map[string]any{"id": created.id, "name": created.name}})
		return
	}
	created := fakeRow{id: fmt.Sprintf("tenant-new-%d", len(f.tenants[app])+1), name: name}
	f.tenants[app] = append(f.tenants[app], created)
	writeData(w, map[string]any{"createAppTenant": map[string]any{"id": created.id, "name": created.name}})
}

// deactivateAppTenant shares these steps with the server, in order: an application in scope, then
// access.manage.application, then a live app-tenant of the scope's own environment, then the retirement.
func (f *fakeMultiPaaS) deactivateAppTenant(w http.ResponseWriter, operation string, parts []string, variables map[string]any) {
	f.mutations = append(f.mutations, variables)
	if operation == "DeleteAppTenant" && f.removeNoData {
		writeData(w, nil)
		return
	}
	app := appOf(parts)
	env, inEnv := strings.CutPrefix(parts[0], "env:")
	if inEnv {
		for candidate, envs := range f.environments {
			if slices.ContainsFunc(envs, func(e fakeEnv) bool { return e.id == env }) {
				app = candidate
			}
		}
	}
	if (app == "" && !inEnv) || f.noManageApp {
		graphQLRefusal(w, "UNAUTHORIZED", "unauthorized")
		return
	}
	if !inEnv {
		env = f.defaultEnvironment(app)
	}
	id, _ := variables["input"].(map[string]any)["id"].(string)
	var found *fakeRow
	for i := range f.tenants[app] {
		if row := &f.tenants[app][i]; row.id == id && cmp.Or(row.env, f.defaultEnvironment(app)) == env {
			found = row
		}
	}
	for i := range f.envTenants[env] {
		if row := &f.envTenants[env][i]; row.id == id {
			found = row
		}
	}
	if found == nil || found.retiredAt != "" {
		graphQLRefusal(w, "NOT_FOUND", "appTenant not found")
		return
	}
	if operation == "DeleteAppTenant" {
		found.retiredAt = "2026-11-15T12:00:00.000Z"
		answer := map[string]any{"id": id}
		if !f.deleteNoDate {
			answer["destroysAt"] = "2026-12-15T12:00:00.000Z"
		}
		writeData(w, map[string]any{"deleteAppTenant": answer})
		return
	}
	found.retiredAt = "2026-11-13T00:00:00Z"
	writeData(w, map[string]any{"deactivateAppTenant": map[string]any{"id": id}})
}

// manageOAuth shares these steps with the server, in order: an application in scope
// (requireApplication), the input's signInDays range (create and update), application.manage_oauth (listing
// included), then the change. It does not check the redirect URIs, which the server does.
func (f *fakeMultiPaaS) manageOAuth(w http.ResponseWriter, operation string, parts []string, variables map[string]any) {
	if operation != "OAuthClients" {
		f.mutations = append(f.mutations, variables)
	}
	input, _ := variables["input"].(map[string]any)
	if appOf(parts) == "" {
		graphQLRefusal(w, "UNAUTHORIZED", "unauthorized")
		return
	}
	if operation != "OAuthClients" && refuseSignInDaysRange(w, input) {
		return
	}
	if f.noManageOAuth {
		graphQLRefusal(w, "UNAUTHORIZED", "unauthorized")
		return
	}
	switch operation {
	case "OAuthClients":
		writeData(w, map[string]any{"oauthClients": append([]map[string]any{}, f.oauthClients...)})
	case "CreateOAuthClient":
		created := map[string]any{"id": fmt.Sprintf("oauth-client-%d", len(f.oauthClients)+1), "name": input["name"], "redirectUris": input["redirectUris"], "alwaysAllowChanges": input["alwaysAllowChanges"] == true, "skipApproval": input["skipApproval"] == true, "signInDays": cmp.Or(input["signInDays"], any(7)), "createdAt": "2026-10-11T00:00:00.000Z"}
		f.oauthClients = append(f.oauthClients, created)
		writeData(w, map[string]any{"createOAuthClient": created})
	case "UpdateOAuthClient":
		i := slices.IndexFunc(f.oauthClients, func(c map[string]any) bool { return c["id"] == input["id"] })
		if i < 0 {
			graphQLRefusal(w, "NOT_FOUND", "oauthClient not found")
			return
		}
		updated := maps.Clone(f.oauthClients[i])
		if v, ok := input["name"]; ok {
			updated["name"] = v
		}
		if v, ok := input["redirectUris"]; ok {
			updated["redirectUris"] = v
		}
		if v, ok := input["alwaysAllowChanges"]; ok {
			updated["alwaysAllowChanges"] = v
		}
		if v, ok := input["skipApproval"]; ok {
			updated["skipApproval"] = v
		}
		if v, ok := input["signInDays"]; ok {
			updated["signInDays"] = v
		}
		f.oauthClients[i] = updated
		writeData(w, map[string]any{"updateOAuthClient": updated})
	}
}

// refuseSignInDaysRange answers the server's refusal of a signInDays outside 1 to 365, and reports whether it did.
func refuseSignInDaysRange(w http.ResponseWriter, input map[string]any) bool {
	days, given := input["signInDays"].(float64)
	if !given || (days >= 1 && days <= 365) {
		return false
	}
	graphQLValidation(w, "validation failed for field: signInDays", []map[string]any{{"field": "signInDays", "rule": "range", "message": "Enter a whole number of days from 1 to 365."}})
	return true
}

// manageMCPSignIn reads an application's MCP sign-in length in its scope, and sets it, which takes the same steps as
// manageOAuth: an application in scope, then (setting it) the range of signInDays, then application.manage_oauth.
// The length starts at 7.
func (f *fakeMultiPaaS) manageMCPSignIn(w http.ResponseWriter, operation string, parts []string, variables map[string]any) {
	if operation == "UpdateMcpSignIn" {
		f.mutations = append(f.mutations, variables)
	}
	appID := appOf(parts)
	input, _ := variables["input"].(map[string]any)
	if appID == "" {
		graphQLRefusal(w, "UNAUTHORIZED", "unauthorized")
		return
	}
	if operation == "UpdateMcpSignIn" && refuseSignInDaysRange(w, input) {
		return
	}
	if operation == "UpdateMcpSignIn" && f.noManageOAuth {
		graphQLRefusal(w, "UNAUTHORIZED", "unauthorized")
		return
	}
	if operation == "McpSignIn" && f.mcpApplicationNull {
		writeData(w, map[string]any{"application": nil})
		return
	}
	if f.mcpSignInDays == nil {
		f.mcpSignInDays = map[string]int{}
	}
	if operation == "UpdateMcpSignIn" {
		f.mcpSignInDays[appID] = int(input["signInDays"].(float64))
	}
	shown := map[string]any{"id": appID, "name": "App " + appID, "mcpSignInDays": cmp.Or(f.mcpSignInDays[appID], 7)}
	if operation == "UpdateMcpSignIn" {
		writeData(w, map[string]any{"updateMcpSignIn": shown})
		return
	}
	writeData(w, map[string]any{"application": shown})
}

// scopeEnvironment is the environment a scope acts in: the named one, an app-tenant's own, else its
// application's default.
func (f *fakeMultiPaaS) scopeEnvironment(parts []string) string {
	if env, ok := strings.CutPrefix(parts[0], "env:"); ok {
		return env
	}
	if len(parts) > 2 {
		if row, found := f.tenantRow(parts[1], parts[2]); found {
			return cmp.Or(row.env, f.defaultEnvironment(parts[1]))
		}
	}
	return f.defaultEnvironment(appOf(parts))
}

// envTenantCount is the app-tenants held in f.envTenants across every environment, so a new id never repeats.
func (f *fakeMultiPaaS) envTenantCount() int {
	count := 0
	for _, held := range f.envTenants {
		count += len(held)
	}
	return count
}

// tenantRows is every app-tenant of app with the environment it lives in: those in f.tenants, where an empty
// env is the default, and those in f.envTenants under an environment that app lists.
func (f *fakeMultiPaaS) tenantRows(app string) []fakeRow {
	rows := slices.Clone(f.tenants[app])
	for i := range rows {
		rows[i].env = cmp.Or(rows[i].env, f.defaultEnvironment(app))
	}
	for _, e := range f.environments[app] {
		for _, row := range f.envTenants[e.id] {
			row.env = e.id
			rows = append(rows, row)
		}
	}
	return rows
}

// tenantRow is the app-tenant id of app, with its environment.
func (f *fakeMultiPaaS) tenantRow(app, id string) (fakeRow, bool) {
	rows := f.tenantRows(app)
	at := slices.IndexFunc(rows, func(row fakeRow) bool { return row.id == id })
	if at < 0 {
		return fakeRow{}, false
	}
	return rows[at], true
}

// tenantsInEnvironment is the app-tenants of app that live in env.
func (f *fakeMultiPaaS) tenantsInEnvironment(app, env string) []fakeRow {
	return slices.DeleteFunc(f.tenantRows(app), func(row fakeRow) bool { return row.env != env })
}

// defaultEnvironment is the application's default environment, env-default when it has none seeded.
func (f *fakeMultiPaaS) defaultEnvironment(app string) string {
	for _, e := range f.environments[app] {
		if e.isDefault {
			return e.id
		}
	}
	return "env-default"
}

// manageAppIdentity takes the same steps as manageOAuth: an application in scope, then
// application.manage_oauth, then the change. A secret's plaintext is in the create answers only.
func (f *fakeMultiPaaS) manageAppIdentity(w http.ResponseWriter, operation string, parts []string, variables map[string]any) {
	if operation != "AppIdentities" {
		f.mutations = append(f.mutations, variables)
	}
	if (appOf(parts) == "" && !strings.HasPrefix(parts[0], "env:")) || f.noManageOAuth {
		graphQLRefusal(w, "UNAUTHORIZED", "unauthorized")
		return
	}
	scopeEnv := f.scopeEnvironment(parts)
	inScope := func(identity map[string]any) bool {
		environment, placed := identity["environment"].(map[string]any)
		return !placed || environment["id"] == scopeEnv
	}
	secretsOf := func(identity map[string]any) []map[string]any { return identity["secrets"].([]map[string]any) }
	addSecret := func(i int) string {
		f.secretSeq++
		n := f.secretSeq
		identity := maps.Clone(f.appIdentities[i])
		identity["secrets"] = append(slices.Clone(secretsOf(identity)), map[string]any{
			"id": fmt.Sprintf("secret-%d", n), "lastFour": fmt.Sprintf("%04d", n), "createdAt": "2026-10-27T00:00:00.000Z", "lastUsedAt": nil})
		f.appIdentities[i] = identity
		return fmt.Sprintf("mps_plaintext_%d", n)
	}
	byID := func(id any) int {
		return slices.IndexFunc(f.appIdentities, func(a map[string]any) bool { return a["id"] == id && inScope(a) })
	}
	switch operation {
	case "AppIdentities":
		listed := []map[string]any{}
		for _, identity := range f.appIdentities {
			if inScope(identity) {
				listed = append(listed, identity)
			}
		}
		writeData(w, map[string]any{"appIdentities": listed})
	case "CreateAppIdentity":
		input, _ := variables["input"].(map[string]any)
		f.identitySeq++
		n := f.identitySeq
		f.appIdentities = append(f.appIdentities, map[string]any{"id": fmt.Sprintf("app-identity-%d", n), "name": input["name"], "environment": map[string]any{"id": scopeEnv},
			"user": map[string]any{"id": fmt.Sprintf("service-user-%d", n)}, "createdAt": "2026-10-27T00:00:00.000Z", "secrets": []map[string]any{}})
		last := len(f.appIdentities) - 1
		secret := addSecret(last)
		writeData(w, map[string]any{"createAppIdentity": map[string]any{"appIdentity": f.appIdentities[last], "secret": secret}})
	case "CreateAppIdentitySecret":
		i := byID(variables["id"])
		if i < 0 {
			graphQLRefusal(w, "NOT_FOUND", "appIdentity not found")
			return
		}
		secret := addSecret(i)
		writeData(w, map[string]any{"createAppIdentitySecret": map[string]any{"appIdentity": f.appIdentities[i], "secret": secret}})
	case "RevokeAppIdentitySecret":
		for i, identity := range f.appIdentities {
			if !inScope(identity) {
				continue
			}
			if j := slices.IndexFunc(secretsOf(identity), func(s map[string]any) bool { return s["id"] == variables["id"] }); j >= 0 {
				revoked := maps.Clone(identity)
				revoked["secrets"] = slices.Delete(slices.Clone(secretsOf(identity)), j, j+1)
				f.appIdentities[i] = revoked
				writeData(w, map[string]any{"revokeAppIdentitySecret": revoked})
				return
			}
		}
		graphQLRefusal(w, "NOT_FOUND", "secret not found")
	case "RetireAppIdentity", "DeleteAppIdentity":
		i := byID(variables["id"])
		if i < 0 {
			graphQLRefusal(w, "NOT_FOUND", "appIdentity not found")
			return
		}
		retired := f.appIdentities[i]
		f.appIdentities = slices.Delete(f.appIdentities, i, i+1)
		writeData(w, map[string]any{strings.ToLower(operation[:1]) + operation[1:]: retired})
	}
}

// actionKey is the server's rule for an action's key.
var actionKey = regexp.MustCompile(`^[a-z][a-zA-Z0-9]{0,62}$`)

// manageActions serves the application's actions. A definition with no steps is refused with ACTION_INVALID
// and the problems that name it, as the server refuses one.
func (f *fakeMultiPaaS) manageActions(w http.ResponseWriter, operation string, parts []string, variables map[string]any) {
	write := operation != "Actions" && operation != "ActionRuns"
	if write {
		f.mutations = append(f.mutations, variables)
	} else {
		read := maps.Clone(variables)
		if read == nil {
			read = map[string]any{}
		}
		read["scope"] = strings.Join(parts, "/")
		f.actionReads = append(f.actionReads, read)
	}
	if (appOf(parts) == "" && !strings.HasPrefix(parts[0], "env:")) || (write && f.noManageApp) {
		graphQLRefusal(w, "UNAUTHORIZED", "unauthorized")
		return
	}
	indexOf := func(id any) int {
		return slices.IndexFunc(f.actions, func(row map[string]any) bool { return row["id"] == id })
	}
	described := func(id string, definition map[string]any) (map[string]any, bool) {
		steps, _ := definition["steps"].([]any)
		problems := []map[string]any{}
		if key, _ := definition["key"].(string); !actionKey.MatchString(key) {
			problems = append(problems, map[string]any{"path": "key", "message": "Invalid string: must match pattern " + actionKey.String()})
		}
		if _, ok := definition["runAs"].(map[string]any); !ok {
			problems = append(problems, map[string]any{"path": "runAs", "message": "Invalid input: expected object, received undefined"})
		}
		if len(steps) == 0 {
			problems = append(problems, map[string]any{"path": "steps", "message": "Too small: expected array to have >=1 items"})
		}
		for i, item := range steps {
			if step, _ := item.(map[string]any); step["kind"] == "find" && step["entity"] == nil {
				problems = append(problems, map[string]any{"path": fmt.Sprintf("steps[%d].entity", i), "message": "Invalid input: expected string, received undefined"})
			}
		}
		if len(problems) > 0 {
			lines := []string{}
			for _, p := range problems {
				lines = append(lines, fmt.Sprint(p["path"], ": ", p["message"]))
			}
			graphQLRefusalWith(w, "ACTION_INVALID", "this action is not valid: "+strings.Join(lines, "; "), map[string]any{"problems": problems})
			return nil, false
		}
		shownSteps := []map[string]any{}
		for _, item := range steps {
			step, _ := item.(map[string]any)
			shownSteps = append(shownSteps, map[string]any{"key": step["key"], "name": step["name"], "description": step["description"], "kind": step["kind"]})
		}
		return map[string]any{
			"id": id, "key": definition["key"], "name": definition["name"], "description": definition["description"],
			"trigger": definition["trigger"], "runAs": definition["runAs"], "definition": definition, "steps": shownSteps,
			"nextRunAt": f.actionNextRunAt,
		}, true
	}
	definition, _ := variables["definition"].(map[string]any)
	switch operation {
	case "Actions":
		writeData(w, map[string]any{"actions": f.actions})
	case "ActionRuns":
		page, _ := variables["page"].(map[string]any)
		size, _ := page["pageSize"].(float64)
		number, _ := page["page"].(float64)
		mine := []map[string]any{}
		for _, run := range f.actionRuns {
			if run["actionId"] == variables["actionId"] {
				mine = append(mine, run)
			}
		}
		from := min(int(number*size), len(mine))
		to := min(from+int(size), len(mine))
		items := []map[string]any{}
		for _, run := range mine[from:to] {
			shown := maps.Clone(run)
			delete(shown, "actionId")
			items = append(items, shown)
		}
		writeData(w, map[string]any{"actionRuns": map[string]any{"items": items, "pageInfo": map[string]any{"hasMore": to < len(mine)}}})
	case "CreateAction":
		if variables["dryRun"] == true {
			if row, ok := described("action-unsaved", definition); ok {
				writeData(w, map[string]any{"createAction": row})
			}
			return
		}
		f.actionSeq++
		row, ok := described(fmt.Sprintf("action-%d", f.actionSeq), definition)
		if !ok {
			return
		}
		f.actions = append(f.actions, row)
		writeData(w, map[string]any{"createAction": row})
	case "UpdateAction":
		i := indexOf(variables["id"])
		if i < 0 {
			graphQLRefusal(w, "NOT_FOUND", "action not found")
			return
		}
		row, ok := described(f.actions[i]["id"].(string), definition)
		if !ok {
			return
		}
		if variables["dryRun"] == true {
			writeData(w, map[string]any{"updateAction": row})
			return
		}
		f.actions[i] = row
		writeData(w, map[string]any{"updateAction": row})
	case "DeleteAction":
		i := indexOf(variables["id"])
		if i < 0 {
			graphQLRefusal(w, "NOT_FOUND", "action not found")
			return
		}
		row := f.actions[i]
		f.actions = slices.Delete(f.actions, i, i+1)
		writeData(w, map[string]any{"deleteAction": row})
	}
}

// manageRoles serves roles as the server scopes them. A role or assignment made in an app-tenant's scope
// belongs to that app-tenant, and one made in the application's scope belongs to the application. A read in an
// app-tenant's scope sees both, so the CLI must do its own filtering by scope.
func (f *fakeMultiPaaS) manageRoles(w http.ResponseWriter, operation string, parts []string, variables map[string]any) {
	write := operation == "CreateRole" || operation == "UpdateRole" || operation == "AssignRole" || operation == "UnassignRole"
	if write {
		f.mutations = append(f.mutations, variables)
	}
	if (appOf(parts) == "" && !strings.HasPrefix(parts[0], "env:")) || (write && f.noManageApp) {
		graphQLRefusal(w, "UNAUTHORIZED", "unauthorized")
		return
	}
	var tenant any
	if len(parts) > 2 {
		tenant = map[string]any{"id": parts[2]}
	}
	sameScope := func(row map[string]any) bool { return reflect.DeepEqual(row["appTenant"], tenant) }
	visible := func(row map[string]any) bool { return row["appTenant"] == nil || sameScope(row) }
	roleByID := func(id any) map[string]any {
		if i := slices.IndexFunc(f.roles, func(r map[string]any) bool { return r["id"] == id }); i >= 0 {
			return f.roles[i]
		}
		return nil
	}
	shown := func(a map[string]any) map[string]any {
		return map[string]any{"id": a["id"], "appTenant": a["appTenant"], "role": roleByID(a["roleId"])}
	}
	switch operation {
	case "Roles":
		listed := []map[string]any{}
		for _, role := range f.roles {
			if visible(role) {
				listed = append(listed, role)
			}
		}
		writeData(w, map[string]any{"roles": listed})
	case "PermissionCatalog":
		writeData(w, map[string]any{"permissionCatalog": []map[string]any{
			{"key": "record.view_all", "level": "appTenant", "entityTargeted": true},
			{"key": "record.app_wide.create", "level": "application", "entityTargeted": true},
		}})
	case "CreateRole":
		input, _ := variables["input"].(map[string]any)
		if slices.ContainsFunc(f.roles, func(r map[string]any) bool { return sameScope(r) && r["key"] == input["key"] }) {
			graphQLRefusal(w, "DUPLICATE_ROLE_KEY", "a role with this key already exists")
			return
		}
		permissions := rolePermissionRows(input["permissions"])
		f.roleSeq++
		role := map[string]any{"id": fmt.Sprintf("role-%d", f.roleSeq), "key": input["key"], "name": input["name"], "appTenant": tenant, "permissions": permissions}
		f.roles = append(f.roles, role)
		writeData(w, map[string]any{"createRole": role})
	case "UpdateRole":
		input, _ := variables["input"].(map[string]any)
		role := roleByID(input["id"])
		if role == nil || !sameScope(role) {
			graphQLRefusal(w, "NOT_FOUND", "role not found")
			return
		}
		if name, ok := input["name"].(string); ok {
			role["name"] = name
		}
		if input["permissions"] != nil {
			role["permissions"] = rolePermissionRows(input["permissions"])
		}
		writeData(w, map[string]any{"updateRole": role})
	case "RoleAssignments":
		listed := []map[string]any{}
		for _, a := range f.assignments {
			if visible(a) && a["userId"] == variables["userId"] {
				listed = append(listed, shown(a))
			}
		}
		writeData(w, map[string]any{"roleAssignments": listed})
	case "AssignRole":
		role := roleByID(variables["roleId"])
		if role == nil || !visible(role) {
			graphQLRefusal(w, "NOT_FOUND", "role not found")
			return
		}
		if !slices.ContainsFunc(f.appIdentities, func(a map[string]any) bool { return a["user"].(map[string]any)["id"] == variables["userId"] }) {
			graphQLRefusal(w, "NOT_FOUND", "user not found")
			return
		}
		if slices.ContainsFunc(f.assignments, func(a map[string]any) bool {
			return sameScope(a) && a["roleId"] == variables["roleId"] && a["userId"] == variables["userId"]
		}) {
			graphQLRefusal(w, "DUPLICATE_ROLE_ASSIGNMENT", "this user already holds this role")
			return
		}
		f.assignmentSeq++
		assignment := map[string]any{"id": fmt.Sprintf("assignment-%d", f.assignmentSeq), "roleId": variables["roleId"], "userId": variables["userId"], "appTenant": tenant}
		f.assignments = append(f.assignments, assignment)
		writeData(w, map[string]any{"assignRole": shown(assignment)})
	case "UnassignRole":
		i := slices.IndexFunc(f.assignments, func(a map[string]any) bool { return a["id"] == variables["id"] && sameScope(a) })
		if i < 0 {
			graphQLRefusal(w, "NOT_FOUND", "roleAssignment not found")
			return
		}
		removed := shown(f.assignments[i])
		f.assignments = slices.Delete(f.assignments, i, i+1)
		writeData(w, map[string]any{"unassignRole": removed})
	}
}

// rolePermissionRows is a role's permissions as the server returns them, from the permissions an input sent.
func rolePermissionRows(sent any) []map[string]any {
	rows := []map[string]any{}
	given, _ := sent.([]any)
	for _, item := range given {
		p := item.(map[string]any)
		rows = append(rows, map[string]any{"permission": p["permission"], "entityId": p["entityId"]})
	}
	return rows
}

// submitFeedback files a report as the server does: details "too-long" is refused as VALIDATION and "throttle"
// as RATE_LIMITED; anything else is stored. The summary is the trimmed one sent, else null. The application and
// client are named only when the scope has an application and the input does not say aboutApplication is false.
func (f *fakeMultiPaaS) submitFeedback(w http.ResponseWriter, parts []string, variables map[string]any) {
	f.mutations = append(f.mutations, variables)
	input, _ := variables["input"].(map[string]any)
	details, _ := input["details"].(string)
	switch details {
	case "too-long":
		graphQLValidation(w, "details is invalid", []map[string]any{{"field": "details", "rule": "maxLength", "message": "Details must be at most 10000 characters"}})
		return
	case "throttle":
		graphQLRefusal(w, "RATE_LIMITED", "You've sent a lot of feedback in the last hour. Try again later.")
		return
	}
	var summary any
	if sent, _ := input["summary"].(string); strings.TrimSpace(sent) != "" {
		summary = strings.TrimSpace(sent)
	}
	source := "cli"
	if input["viaPlugin"] == true {
		source = "plugin"
	}
	var application, client any
	if input["aboutApplication"] != false && appOf(parts) != "" {
		application = map[string]any{"id": appOf(parts), "name": f.appName(appOf(parts))}
		client = map[string]any{"id": parts[0], "name": f.clientName(parts[0])}
	}
	report := map[string]any{
		"id": fmt.Sprintf("feedback-%d", len(f.feedback)+1), "kind": input["kind"], "status": "received",
		"summary": summary, "details": details, "source": source, "cliVersion": f.cliVersion, "apiVersion": input["apiVersion"],
		"platformVersion": "1.0.0", "application": application, "client": client, "sentFromRemovedScope": false,
		"createdAt": "2026-10-11T00:00:00.000Z", "updatedAt": "2026-10-11T00:00:00.000Z",
		"history": []map[string]any{feedbackEntry("received", true, "builder", nil)},
	}
	f.feedback = append(f.feedback, report)
	writeData(w, map[string]any{"submitFeedback": report})
}

// addMyFeedbackNote adds a note to a report as the server does: a blank note and "too-long" are refused as
// VALIDATION, "throttle" as RATE_LIMITED, and an id that isn't one of the user's reports as NOT_FOUND.
func (f *fakeMultiPaaS) addMyFeedbackNote(w http.ResponseWriter, variables map[string]any) {
	f.mutations = append(f.mutations, variables)
	note, _ := variables["note"].(string)
	note = strings.TrimSpace(note)
	switch note {
	case "":
		graphQLValidation(w, "validation failed for field: note", []map[string]any{{"field": "note", "rule": "required", "message": "Note must not be blank"}})
		return
	case "too-long":
		graphQLValidation(w, "validation failed for field: note", []map[string]any{{"field": "note", "rule": "maxLength", "message": "Note must be at most 2000 characters"}})
		return
	case "throttle":
		graphQLRefusal(w, "RATE_LIMITED", "You've sent a lot of feedback in the last hour. Try again later.")
		return
	}
	i := slices.IndexFunc(f.feedback, func(r map[string]any) bool { return r["id"] == variables["id"] })
	if i < 0 {
		graphQLRefusal(w, "NOT_FOUND", "Feedback not found")
		return
	}
	report := f.feedback[i]
	history, _ := report["history"].([]map[string]any)
	status, _ := report["status"].(string)
	report["history"] = append(history, feedbackEntry(status, false, "builder", note))
	writeData(w, map[string]any{"addMyFeedbackNote": report})
}

// feedbackEntry is one entry of a report's history.
func feedbackEntry(status string, statusChanged bool, from string, note any) map[string]any {
	return map[string]any{"status": status, "statusChanged": statusChanged, "from": from, "note": note, "changedAt": "2026-10-11T00:00:00.000Z"}
}

// clientName is the name of client id, as apps list shows it.
func (f *fakeMultiPaaS) clientName(id string) string {
	for _, e := range f.entitlements {
		if e.clientID == id {
			return e.clientName
		}
	}
	return ""
}

// appName is the name of application id, as apps list shows it.
func (f *fakeMultiPaaS) appName(id string) string {
	for _, rows := range f.apps {
		for _, row := range rows {
			if row.id == id {
				return row.name
			}
		}
	}
	for _, row := range f.scopedApps {
		if row.id == id {
			return row.name
		}
	}
	return ""
}

// entitledToEnvironment mirrors the server resolving an env: scope to its application: a client-level
// entitlement covers every environment of an application under its client.
func (f *fakeMultiPaaS) entitledToEnvironment(env string) bool {
	for app, envs := range f.environments {
		if !slices.ContainsFunc(envs, func(e fakeEnv) bool { return e.id == env }) {
			continue
		}
		for client, apps := range f.apps {
			if slices.ContainsFunc(apps, func(a fakeRow) bool { return a.id == app }) && !f.refused[client] {
				return slices.ContainsFunc(f.entitlements, func(e entitlement) bool { return e.clientID == client && e.appTenantID == "" })
			}
		}
	}
	return false
}

// removalRefusal is the server's reason and message for refusing a deletion, default first, or "" when it is allowed.
func removalRefusal(e fakeEnv) (reason, message string) {
	if e.isDefault {
		return "environment_default", "The default environment can't be deleted."
	}
	if e.deletionProtected() {
		return "environment_protected", "This environment has deletion protection on. Turn it off before deleting the environment."
	}
	return "", ""
}

// manageEnvironments shares these steps with the server, in order: an application in scope, then
// access.manage.application for a change, then the change. Names are unique within an application.
func (f *fakeMultiPaaS) manageEnvironments(w http.ResponseWriter, operation, client, app string, variables map[string]any) {
	changes := operation != "Environments" && operation != "EnvironmentRedirectUriSets"
	if changes {
		f.mutations = append(f.mutations, variables)
	}
	if app == "" || (changes && f.noManageApp) {
		graphQLRefusal(w, "UNAUTHORIZED", "unauthorized")
		return
	}
	shown := func(e fakeEnv) map[string]any {
		return map[string]any{"id": e.id, "name": e.name, "isDefault": e.isDefault, "deletionProtected": e.deletionProtected(), "redirectUriSets": e.redirectSets(), "siteUrl": f.siteURL(client, app, e), "sitePublishers": append([]map[string]any{}, e.publishers...)}
	}
	input, _ := variables["input"].(map[string]any)
	name, _ := input["name"].(string)
	if (operation == "CreateEnvironment" || operation == "RenameEnvironment") && slices.ContainsFunc(f.environments[app], func(e fakeEnv) bool { return e.name == name }) {
		graphQLRefusal(w, "VALIDATION", "an environment with this name already exists")
		return
	}
	switch operation {
	case "CreateEnvironment":
		f.envsMinted[app] = max(f.envsMinted[app], len(f.environments[app])) + 1
		created := fakeEnv{id: fmt.Sprintf("env-new-%d", f.envsMinted[app]), name: name}
		if sets, _ := input["redirectUris"].([]any); len(sets) > 0 {
			created.redirects = map[string][]any{}
			for _, set := range sets {
				entry, _ := set.(map[string]any)
				client, _ := entry["oauthClientId"].(string)
				created.redirects[client], _ = entry["uris"].([]any)
			}
		}
		f.environments[app] = append(f.environments[app], created)
		writeData(w, map[string]any{"createEnvironment": shown(created)})
	case "RenameEnvironment":
		i := slices.IndexFunc(f.environments[app], func(e fakeEnv) bool { return e.id == input["id"] })
		if i < 0 {
			graphQLRefusal(w, "NOT_FOUND", "environment not found")
			return
		}
		f.environments[app][i].name = name
		writeData(w, map[string]any{"renameEnvironment": shown(f.environments[app][i])})
	case "SetEnvironmentDeletionProtection":
		i := slices.IndexFunc(f.environments[app], func(e fakeEnv) bool { return e.id == input["id"] })
		if i < 0 {
			graphQLRefusal(w, "NOT_FOUND", "environment not found")
			return
		}
		f.environments[app][i].protectionSet = true
		f.environments[app][i].protected, _ = input["protected"].(bool)
		writeData(w, map[string]any{"setEnvironmentDeletionProtection": shown(f.environments[app][i])})
	case "SetEnvironmentRedirectUris":
		i := slices.IndexFunc(f.environments[app], func(e fakeEnv) bool { return e.id == input["id"] })
		if i < 0 {
			graphQLRefusal(w, "NOT_FOUND", "environment not found")
			return
		}
		if f.environments[app][i].redirects == nil {
			f.environments[app][i].redirects = map[string][]any{}
		}
		client, _ := input["oauthClientId"].(string)
		f.environments[app][i].redirects[client], _ = input["uris"].([]any)
		writeData(w, map[string]any{"setEnvironmentRedirectUris": shown(f.environments[app][i])})
	case "EnvironmentRedirectUriSets":
		listed := []map[string]any{}
		for _, e := range f.environments[app] {
			listed = append(listed, map[string]any{"id": e.id, "redirectUriSets": e.redirectSets()})
		}
		writeData(w, map[string]any{"me": map[string]any{"application": map[string]any{"environments": listed}}})
	case "RemoveEnvironment", "DeleteEnvironment":
		if f.removeNoData {
			writeData(w, nil)
			return
		}
		i := slices.IndexFunc(f.environments[app], func(e fakeEnv) bool { return e.id == input["id"] })
		if i < 0 {
			graphQLRefusal(w, "NOT_FOUND", "environment not found")
			return
		}
		if reason, message := removalRefusal(f.environments[app][i]); reason != "" {
			writeJSONResponse(w, http.StatusOK, map[string]any{
				"data":   nil,
				"errors": []map[string]any{{"message": message, "extensions": map[string]any{"code": "FORBIDDEN", "reason": reason}}},
			})
			return
		}
		removed := shown(f.environments[app][i])
		f.environments[app] = slices.Delete(f.environments[app], i, i+1)
		if operation == "DeleteEnvironment" {
			if !f.deleteNoDate {
				removed["destroysAt"] = "2026-11-21T12:00:00.000Z"
			}
			writeData(w, map[string]any{"deleteEnvironment": removed})
			return
		}
		writeData(w, map[string]any{"removeEnvironment": removed})
	default:
		listed := []map[string]any{}
		for _, e := range f.environments[app] {
			listed = append(listed, shown(e))
		}
		writeData(w, map[string]any{"me": map[string]any{"application": map[string]any{"environments": listed}}})
	}
}

// validURLName is the shape the API accepts: lower-case letters, digits and single hyphens.
var validURLName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

const (
	fakeRenamedAt    = "2026-11-22T12:00:00.000Z"
	fakeChangeableAt = "2026-12-22T12:00:00.000Z"
)

// manageURLNames serves the URL-name operations for the scope's client, app and environments. The client may rename
// once; a second rename is too soon. An app name in retiredAppNames was another app's and needs confirmTakeover.
func (f *fakeMultiPaaS) manageURLNames(w http.ResponseWriter, operation string, parts []string, variables map[string]any) {
	app := appOf(parts)
	if app == "" {
		graphQLRefusal(w, "UNAUTHORIZED", "unauthorized")
		return
	}
	if strings.HasPrefix(operation, "Rename") {
		f.mutations = append(f.mutations, variables)
	}
	clientKey := "client:" + parts[0]
	name, _ := variables["name"].(string)
	if strings.HasPrefix(operation, "Rename") && !validURLName.MatchString(name) {
		graphQLRefusalWith(w, "URL_NAME_INVALID", "That URL name isn't valid.", map[string]any{"rules": []string{"pattern"}})
		return
	}
	confirmed, _ := variables["confirmTakeover"].(bool)
	client := func() map[string]any {
		var changeableAt any
		if f.clientRenamed {
			changeableAt = fakeChangeableAt
		}
		return map[string]any{"id": parts[0], "urlName": f.currentURLName(clientKey, initialClientURLName(parts[0])), "urlNameChangeableAt": changeableAt, "urlNameHistory": f.urlNameHistory(clientKey, initialClientURLName(parts[0]))}
	}
	application := func() map[string]any {
		return map[string]any{"id": app, "urlName": f.currentURLName("app:"+app, app), "urlNameHistory": f.urlNameHistory("app:"+app, app)}
	}
	environment := func(e fakeEnv) map[string]any {
		key, initial := "env:"+e.id, strings.ToLower(e.name)
		return map[string]any{"id": e.id, "urlName": f.currentURLName(key, initial), "siteUrl": f.siteURL(parts[0], app, e), "urlNameHistory": f.urlNameHistory(key, initial)}
	}
	switch operation {
	case "ClientUrlName":
		writeData(w, map[string]any{"me": map[string]any{"client": client()}})
	case "RenameClientUrlName":
		if f.clientRenamed {
			graphQLRefusalWith(w, "URL_NAME_RENAME_TOO_SOON", "A client's URL name can change once a month.", map[string]any{"changeableAt": fakeChangeableAt})
			return
		}
		f.clientRenamed = true
		f.renameURLName(clientKey, initialClientURLName(parts[0]), name)
		writeData(w, map[string]any{"renameClientUrlName": client()})
	case "ApplicationUrlName":
		writeData(w, map[string]any{"me": map[string]any{"application": application()}})
	case "RenameApplicationUrlName":
		if owner, used := f.retiredAppNames[name]; used && !confirmed {
			message := fmt.Sprintf("%q used that URL name before. Rename again with confirmTakeover to take it.", owner["name"])
			graphQLRefusalWith(w, "URL_NAME_TAKEOVER_UNCONFIRMED", message, map[string]any{"previousOwner": owner})
			return
		}
		f.renameURLName("app:"+app, app, name)
		writeData(w, map[string]any{"renameApplicationUrlName": application()})
	case "EnvironmentUrlNames":
		listed := []map[string]any{}
		for _, e := range f.environments[app] {
			listed = append(listed, environment(e))
		}
		writeData(w, map[string]any{"me": map[string]any{"application": map[string]any{"environments": listed}}})
	case "RenameEnvironmentUrlName":
		i := slices.IndexFunc(f.environments[app], func(e fakeEnv) bool { return e.id == variables["environmentId"] })
		if i < 0 {
			graphQLRefusal(w, "NOT_FOUND", "environment not found")
			return
		}
		e := f.environments[app][i]
		f.renameURLName("env:"+e.id, strings.ToLower(e.name), name)
		writeData(w, map[string]any{"renameEnvironmentUrlName": environment(e)})
	}
}

// urlNameHistory is an owner's URL names in the fake, newest first, starting from initial the first time it is asked for.
func (f *fakeMultiPaaS) urlNameHistory(key, initial string) []map[string]any {
	if _, ok := f.urlNames[key]; !ok {
		f.urlNames[key] = []map[string]any{{"name": initial, "claimedAt": "2026-11-01T00:00:00.000Z", "replacedAt": nil}}
	}
	return f.urlNames[key]
}

func (f *fakeMultiPaaS) currentURLName(key, initial string) string {
	name, _ := f.urlNameHistory(key, initial)[0]["name"].(string)
	return name
}

func (f *fakeMultiPaaS) renameURLName(key, initial, name string) {
	history := f.urlNameHistory(key, initial)
	history[0]["replacedAt"] = fakeRenamedAt
	f.urlNames[key] = append([]map[string]any{{"name": name, "claimedAt": fakeRenamedAt, "replacedAt": nil}}, history...)
}

// initialClientURLName is the URL name the fake gives a client before any rename: acme-co for client-a, the client's id for any other.
func initialClientURLName(client string) string {
	if client == "client-a" {
		return "acme-co"
	}
	return client
}

// siteURL is the address the fake gives an environment's site: <app>--<client> for the default, <env>--<app>--<client> for the rest.
func (f *fakeMultiPaaS) siteURL(client, app string, e fakeEnv) string {
	labels := []string{f.currentURLName("app:"+app, app), f.currentURLName("client:"+client, initialClientURLName(client))}
	if !e.isDefault {
		labels = append([]string{f.currentURLName("env:"+e.id, strings.ToLower(e.name))}, labels...)
	}
	return "https://" + strings.Join(labels, "--") + ".example.test"
}
