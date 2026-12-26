package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/Khan/genqlient/graphql"
	"github.com/spf13/cobra"
)

// The exit codes the CLI reports; the plugin's skill documents the same table.
const (
	exitOK        = 0
	exitRefused   = 1
	exitSignedOut = 2
	exitUpgrade   = 3
)

// requestTimeout bounds every request, so a server that never answers cannot hold the credentials lock.
var requestTimeout = 30 * time.Second

// refuseRedirects stops a redirect from re-sending a request, and the tokens in it, to another URL.
func refuseRedirects(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// environment is what the CLI touches outside itself. main passes the real one; tests pass a fake server's origins.
type environment struct {
	stdout, stderr io.Writer
	stdin          io.Reader
	version        string
	apiURL         string // MULTIPAAS_API_URL, empty when unset
	profile        string // MULTIPAAS_PROFILE, empty when unset
	clientID       string // MULTIPAAS_CLIENT_ID: a deployer CI signs in as, empty when unset
	clientSecret   string // MULTIPAAS_CLIENT_SECRET
	origins        func(apiURL string) (origins, error)
	openBrowser    func(url string) error
}

// run parses args, runs one command, reports its result, and returns the exit code.
func run(args []string, env environment) int {
	var asJSON bool
	var profileFlag string
	var ran *session // the session the command ran as, for withProfileHint
	root := &cobra.Command{
		Use:           "multipaas",
		Short:         "Sign in to MultiPaaS and work with your apps",
		Version:       env.version,
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	root.PersistentFlags().BoolVar(&asJSON, "json", false, "print exactly one JSON document on stdout")
	root.PersistentFlags().StringVar(&profileFlag, "profile", "", "the developer sign-in to use (default $MULTIPAAS_PROFILE, else your unnamed sign-in)")

	var command commandFunc = func(use, short string, do func(context.Context, *session) (any, func(io.Writer), error)) *cobra.Command {
		return &cobra.Command{
			Use:   use,
			Short: short,
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				profile, err := chooseProfile(profileFlag, env.profile)
				if err != nil {
					return err
				}
				hosts, err := env.origins(env.apiURL)
				if err != nil {
					return err
				}
				ran = &session{origins: hosts, profile: profile, env: env, http: &http.Client{Timeout: requestTimeout, CheckRedirect: refuseRedirects}}
				result, human, err := do(cmd.Context(), ran)
				var failure *cliError
				if errors.As(err, &failure) {
					failure.command = strings.TrimPrefix(cmd.CommandPath(), root.Name()+" ")
					if flag := cmd.Flags().Lookup("env"); flag != nil {
						failure.environment = flag.Value.String()
					}
				}
				if err != nil {
					return err
				}
				if asJSON {
					return writeJSON(env.stdout, result)
				}
				human(env.stdout)
				return nil
			},
		}
	}

	root.AddCommand(
		command("login", "Sign in through your browser", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
			if err := s.refuseAsDeployer(); err != nil {
				return nil, nil, err
			}
			if err := s.login(ctx); err != nil {
				return nil, nil, err
			}
			who, err := s.whoami(ctx)
			return who, func(out io.Writer) { fmt.Fprintf(out, "Signed in as %s%s\n", who.User.Email, s.profileSuffix()) }, err
		}),
		command("logout", "Sign out and revoke your tokens", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
			if err := s.refuseAsDeployer(); err != nil {
				return nil, nil, err
			}
			signedOut, err := s.logout(ctx)
			result := map[string]any{"signedOut": signedOut, "profile": s.profileJSON()}
			return result, func(out io.Writer) { fmt.Fprintln(out, "Signed out"+s.profileSuffix()) }, err
		}),
		command("whoami", "Show who you are signed in as", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
			who, err := s.whoami(ctx)
			return who, func(out io.Writer) { fmt.Fprintf(out, "Signed in as %s%s\n", who.User.Email, s.profileSuffix()) }, err
		}),
	)

	apps := &cobra.Command{Use: "apps", Short: "Applications you can reach"}
	apps.AddCommand(command("list", "List the applications you can reach", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
		list, err := s.apps(ctx)
		return list, func(out io.Writer) {
			table(out, "CLIENT\tNAME\tID", list, func(a app) string { return a.ClientName + "\t" + a.Name + "\t" + a.ID })
		}, err
	}), appsCreate(command), appsDelete(command), appsMCPURL(command), appsMCPSignIn(command))

	var appID, envID string
	var includeDeleted, includeRetired bool
	tenants := &cobra.Command{Use: "tenants", Short: "App-tenants you can reach"}
	tenantsList := command("list", "List an application's app-tenants you can reach", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
		list, err := s.testTenants(ctx, appID, envID, includeDeleted, includeRetired)
		for i := range list {
			if !includeDeleted {
				list[i].DeletedAt, list[i].DestroysAt = nil, nil
			}
			if includeDeleted || !includeRetired {
				list[i].RetiredAt = ""
			}
		}
		return list, func(out io.Writer) {
			switch {
			case includeDeleted:
				table(out, "NAME\tID\tDELETED\tDESTROYED ON", list, func(t appTenant) string {
					return t.Name + "\t" + t.ID + "\t" + eraseDateOrBlank(t.DeletedAt) + "\t" + eraseDateOrBlank(t.DestroysAt)
				})
			case includeRetired:
				table(out, "NAME\tID\tRETIRED", list, func(t appTenant) string { return t.Name + "\t" + t.ID + "\t" + t.RetiredAt })
			default:
				table(out, "NAME\tID", list, func(t appTenant) string { return t.Name + "\t" + t.ID })
			}
		}, err
	})
	appFlag(tenantsList, &appID)
	tenantsEnvFlag(tenantsList, &envID)
	tenantsList.Flags().BoolVar(&includeDeleted, "include-deleted", false, "list deleted app-tenants too, each with when it was deleted and when its data is destroyed")
	tenantsList.Flags().BoolVar(&includeRetired, "include-retired", false, "list retired app-tenants too, each with when it was retired")
	_ = tenantsList.Flags().MarkHidden("include-retired")
	previous := tenantsList.PreRunE
	tenantsList.PreRunE = func(c *cobra.Command, args []string) error {
		if includeRetired {
			fmt.Fprintln(c.ErrOrStderr(), `"--include-retired" is deprecated: use "--include-deleted" instead`)
		}
		if previous != nil {
			return previous(c, args)
		}
		return nil
	}
	tenants.AddCommand(tenantsList, tenantsCreate(command), tenantsDelete(command), tenantsRetire(command), tenantsInvite(command), tenantsMembers(command),
		group("invitation", "Change an app-tenant invitation that hasn't been accepted", tenantsInvitationUpdate(command)))
	root.AddCommand(apps, tenants, envsCommands(command), urlNameCommands(command), siteCommands(command), originsCommands(command))
	root.AddCommand(modelCommands(command)...)
	root.AddCommand(projectCommands(command)...)
	root.AddCommand(recordCommands(command), roleCommands(command), actionCommands(command), oauthClientCommands(command), signInsCommand(command), appIdentityCommands(command), deployerCommands(command), importCommands(command), feedbackCommands(command), apiCommand(command))

	root.SetArgs(args)
	root.SetOut(env.stdout)
	root.SetErr(env.stderr)
	return report(env, asJSON, withProfileHint(ran, root.Execute()))
}

// appsCreate makes an application in one of the developer's clients. It needs client.applications.create, and the
// server makes its creator the new application's App manager.
func appsCreate(command commandFunc) *cobra.Command {
	var clientID, name string
	cmd := command("create", "Create an application in one of your clients", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
		var created app
		owner, err := s.creatableClient(ctx, clientID)
		if err == nil {
			err = s.call(ctx, owner.Id, func(client graphql.Client) error {
				response, err := CreateApplication(ctx, client, CreateApplicationInput{Name: name})
				if err == nil {
					created = app{ClientID: owner.Id, ClientName: owner.Name, ID: response.CreateApplication.Id, Name: response.CreateApplication.Name}
				}
				return err
			})
		}
		return map[string]app{"application": created}, func(out io.Writer) {
			fmt.Fprintf(out, "application %s %q in %s\n", created.ID, created.Name, created.ClientName)
		}, err
	})
	cmd.Flags().StringVar(&clientID, "client", "", "the client to create it in (needed when you can reach more than one)")
	cmd.Flags().StringVar(&name, "name", "", "the application's name")
	_ = cmd.MarkFlagRequired("name")
	return cmd
}

// appsDelete deletes an application in the client that owns it; its data is destroyed on the date the server answers.
func appsDelete(command commandFunc) *cobra.Command {
	var appID string
	cmd := command("delete <app-id>", "Delete an application; its data is destroyed 30 days later", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
		var deleted deletion
		owner, err := s.reachableApp(ctx, appID)
		if err == nil {
			err = s.call(ctx, owner.ClientID, func(client graphql.Client) error {
				response, err := DeleteApplication(ctx, client, DeleteApplicationInput{Id: appID})
				if err != nil {
					return err
				}
				if response.DeleteApplication.Id == "" {
					return &cliError{exit: exitRefused, Code: "CLI_ERROR", Message: "the server's answer did not say which application was deleted; run apps list to see whether it still exists"}
				}
				deleted = deletion{Deleted: true, ID: response.DeleteApplication.Id, DestroysAt: response.DeleteApplication.DestroysAt}
				return nil
			})
		}
		return deleted, func(out io.Writer) {
			if deleted.DestroysAt == nil {
				fmt.Fprintf(out, "application %s is deleted, with its app-tenants and their members. The server did not say when its data is destroyed\n", deleted.ID)
				return
			}
			fmt.Fprintf(out, "application %s is deleted, with its app-tenants and their members. Its data is destroyed on %s\n", deleted.ID, eraseDate(*deleted.DestroysAt))
		}, err
	})
	cmd.Args = oneID(&appID)
	return cmd
}

// tenantsCreate makes an app-tenant to build and test an app in. It needs access.manage.application on the
// application, the same permission the web app's app-tenants page asks for.
func tenantsCreate(command commandFunc) *cobra.Command {
	var appID, envID, name string
	cmd := command("create", "Create an app-tenant to test your app in", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
		var created appTenant
		scope, err := s.scopeIn(ctx, appID, envID)
		if err == nil {
			err = s.call(ctx, scope, func(client graphql.Client) error {
				response, err := CreateAppTenant(ctx, client, CreateAppTenantInput{Name: name})
				if err == nil {
					created = appTenant{ID: response.CreateAppTenant.Id, Name: response.CreateAppTenant.Name}
				}
				return err
			})
		}
		return map[string]appTenant{"appTenant": created}, func(out io.Writer) {
			fmt.Fprintf(out, "app-tenant %s %q\n", created.ID, created.Name)
		}, err
	})
	appFlag(cmd, &appID)
	envFlagFromProject(cmd, &appID, &envID, nil)
	cmd.Flags().StringVar(&name, "name", "", "the app-tenant's name")
	_ = cmd.MarkFlagRequired("name")
	return cmd
}

// tenantsDelete deletes an app-tenant: its members and every token for it stop working at once, and its data is
// destroyed on the date the server answers. It needs access.manage.application, the same permission as tenants
// create, and finds the app-tenant only in the environment it runs in.
func tenantsDelete(command commandFunc) *cobra.Command {
	var appID, envID, tenantID string
	cmd := command("delete <app-tenant-id>", "Delete an app-tenant; its data is destroyed 30 days later", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
		var deleted deletion
		err := s.inEnv(ctx, appID, envID, func(client graphql.Client) error {
			response, err := DeleteAppTenant(ctx, client, DeleteAppTenantInput{Id: tenantID})
			if err != nil {
				return err
			}
			if response.DeleteAppTenant.Id == "" {
				return &cliError{exit: exitRefused, Code: "CLI_ERROR", Message: "the server's answer did not say which app-tenant was deleted; run tenants list to see whether it still exists"}
			}
			deleted = deletion{Deleted: true, ID: response.DeleteAppTenant.Id, DestroysAt: response.DeleteAppTenant.DestroysAt}
			return nil
		})
		return deleted, func(out io.Writer) {
			if deleted.DestroysAt == nil {
				fmt.Fprintf(out, "app-tenant %s is deleted; its members and tokens stop working now. The server did not say when its data is destroyed\n", deleted.ID)
				return
			}
			fmt.Fprintf(out, "app-tenant %s is deleted; its members and tokens stop working now. Its data is destroyed on %s\n", deleted.ID, eraseDate(*deleted.DestroysAt))
		}, err
	})
	cmd.Args = oneID(&tenantID)
	appFlag(cmd, &appID)
	envFlagFromProject(cmd, &appID, &envID, nil)
	return cmd
}

// eraseDateOrBlank is eraseDate for a list cell: empty for a live app-tenant's missing date.
func eraseDateOrBlank(instant *string) string {
	if instant == nil {
		return ""
	}
	return eraseDate(*instant)
}

// tenantsRetire is the deprecated name for tenantsDelete: it deletes the app-tenant and answers as it always did.
func tenantsRetire(command commandFunc) *cobra.Command {
	var appID, envID, tenantID string
	cmd := command("retire <app-tenant-id>", "Retire an app-tenant; its members and tokens stop working", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
		var retired retirement
		err := s.inEnv(ctx, appID, envID, func(client graphql.Client) error {
			response, err := DeactivateAppTenant(ctx, client, DeactivateAppTenantInput{Id: tenantID})
			if err == nil {
				retired = retirement{Retired: true, ID: response.DeactivateAppTenant.Id}
			}
			return err
		})
		return retired, func(out io.Writer) {
			fmt.Fprintf(out, "app-tenant %s is retired; its members and tokens stop working now\n", retired.ID)
		}, err
	})
	cmd.Args = oneID(&tenantID)
	appFlag(cmd, &appID)
	envFlagFromProject(cmd, &appID, &envID, nil)
	return deprecatedAs(cmd, "tenants retire", "tenants delete")
}

// deprecatedAs hides cmd and prints its deprecation to stderr before it runs. Cobra's own Deprecated notice prints
// to the command's output, which run() sets to stdout, and would break --json.
func deprecatedAs(cmd *cobra.Command, oldName, newName string) *cobra.Command {
	cmd.Hidden = true
	previous := cmd.PreRunE
	cmd.PreRunE = func(c *cobra.Command, args []string) error {
		fmt.Fprintf(c.ErrOrStderr(), "%q is deprecated: use %q instead\n", oldName, newName)
		if previous != nil {
			return previous(c, args)
		}
		return nil
	}
	return cmd
}

// retirement is what tenants retire prints.
type retirement struct {
	Retired bool   `json:"retired"`
	ID      string `json:"id"`
}

// cliError is a failure carrying its exit code and the code, message and field errors --json reports.
type cliError struct {
	exit          int
	command       string         // the command refused, such as "site deploy", for the hints that depend on it
	environment   string         // the --env the refused command acted on, empty when it named none
	cause         error          // the failure this one reports, when it wraps one
	Code          string         `json:"code"`
	Message       string         `json:"message"`
	FieldErrors   []fieldError   `json:"fieldErrors,omitempty"`
	Reason        string         `json:"reason,omitempty"`
	Rules         []string       `json:"rules,omitempty"`
	Origins       []string       `json:"origins,omitempty"`
	ChangeableAt  string         `json:"changeableAt,omitempty"`
	PreviousOwner *previousOwner `json:"previousOwner,omitempty"`
	Limit         string         `json:"limit,omitempty"`
	Max           int64          `json:"max,omitempty"`
	Actual        int64          `json:"actual,omitempty"`
	Path          string         `json:"path,omitempty"`
	Missing       []string       `json:"missing,omitempty"`
	Mismatched    []string       `json:"mismatched,omitempty"`
	Problems      []problem      `json:"problems,omitempty"`
}

// problem is one thing an ACTION_INVALID refusal found wrong in a definition, at the path it names.
type problem struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

// previousOwner is the app or environment a URL_NAME_TAKEOVER_UNCONFIRMED refusal names as the name's last holder.
type previousOwner struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// fieldError is one field a VALIDATION refusal names, as the server sends it.
type fieldError struct {
	Field   string `json:"field"`
	Rule    string `json:"rule"`
	Message string `json:"message"`
}

func (e *cliError) Error() string { return e.Message }

func (e *cliError) Unwrap() error { return e.cause }

// report prints a failure (stdout as JSON, else stderr) and returns the exit code for it. A response the api
// command already printed only sets the exit code.
func report(env environment, asJSON bool, err error) int {
	if err == nil {
		return exitOK
	}
	var printed *printedResponse
	if errors.As(err, &printed) {
		return printed.exit
	}
	failure := asCLIError(err)
	if asJSON {
		_ = writeJSON(env.stdout, map[string]*cliError{"error": failure})
	} else {
		fmt.Fprintf(env.stderr, "multipaas: %s (%s)\n", failure.headline(), failure.Code)
		for _, hint := range failure.hints() {
			fmt.Fprintln(env.stderr, hint)
		}
	}
	return failure.exit
}

// headline is the message a human-mode refusal prints first. An ACTION_INVALID message ends with the problems its
// hints list, so only what comes before them is printed here.
func (e *cliError) headline() string {
	if e.Code == "ACTION_INVALID" && len(e.Problems) > 0 {
		head, _, _ := strings.Cut(e.Message, ": ")
		return head
	}
	return e.Message
}

// hints are the lines a human-mode refusal adds after its message: what the refusal's details say to do next.
func (e *cliError) hints() []string {
	if e.Code == "VALIDATION" {
		return e.fieldErrorHints()
	}
	if strings.HasPrefix(e.command, "site ") {
		return e.siteHints()
	}
	switch e.Code {
	case "SITE_ROUTES_PENDING":
		return e.routesPendingHints()
	case "URL_NAME_RENAME_TOO_SOON":
		if e.ChangeableAt != "" {
			return []string{"The name can change again at " + e.ChangeableAt + "."}
		}
	case "URL_NAME_INVALID":
		if len(e.Rules) > 0 {
			return []string{"Rules the name breaks: " + strings.Join(e.Rules, ", ") + "."}
		}
	case "ORIGIN_INVALID":
		return []string{"An origin is https://host or https://host:port, or http on localhost or 127.0.0.1, with no path, query or fragment."}
	case "ORIGINS_TOO_MANY":
		if e.Max > 0 {
			return []string{fmt.Sprintf("An environment takes at most %d custom origins: remove one first.", e.Max)}
		}
	case "URL_NAME_TAKEOVER_UNCONFIRMED":
		return []string{"Run the command again with --confirm-takeover to take the name."}
	case "ACTION_INVALID":
		lines := make([]string, 0, len(e.Problems))
		for _, p := range e.Problems {
			lines = append(lines, p.Path+": "+p.Message)
		}
		return lines
	}
	return nil
}

// fieldErrorHints are a VALIDATION refusal's field errors, each on one line.
func (e *cliError) fieldErrorHints() []string {
	lines := make([]string, 0, len(e.FieldErrors))
	for _, f := range e.FieldErrors {
		lines = append(lines, oneLine(f.Field, math.MaxInt)+": "+oneLine(f.Message, math.MaxInt))
	}
	return lines
}

// routesPendingHints are SITE_ROUTES_PENDING's hints outside the site commands: the change is saved, and how its site
// URLs catch up.
func (e *cliError) routesPendingHints() []string {
	switch e.command {
	case "url-name rename":
		return []string{"The URL name is changed, but the site URLs built from it don't show it yet. Run the same url-name rename again, asking for the same name, to finish it, or wait for the daily reconcile to repair it."}
	case "envs delete", "envs remove":
		return []string{"The environment is deleted, but its site URL doesn't show it yet. Run the same " + e.command + " again. A NOT_FOUND then means the environment is gone; its site URL stops serving at the application's next site change or the daily reconcile."}
	case "envs create":
		return []string{"The environment is created, but its site URL doesn't serve the application's site yet. Don't create it again: that is refused as a duplicate name. Its site URL catches up at the application's next site deploy, site remove or URL-name rename, or the daily reconcile."}
	case "apps delete":
		return []string{"The application is deleted, but its sites may still be up. They go offline at the daily reconcile. Don't run apps delete again: it can't find a deleted application."}
	}
	return nil
}

// asCLIError gives every failure an exit code: a refusal keeps the server's code, anything else is CLI_ERROR.
func asCLIError(err error) *cliError {
	var failure *cliError
	if errors.As(err, &failure) {
		return failure
	}
	var refusal *oauthError
	if errors.As(err, &refusal) {
		return &cliError{exit: exitRefused, Code: refusal.Code, Message: refusal.Description}
	}
	return &cliError{exit: exitRefused, Code: "CLI_ERROR", Message: err.Error()}
}

func writeJSON(out io.Writer, value any) error {
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

func table[T any](out io.Writer, header string, rows []T, line func(T) string) {
	writer := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(writer, header)
	for _, row := range rows {
		fmt.Fprintln(writer, line(row))
	}
	_ = writer.Flush()
}

// textOrFile is text, or the contents of file when one is given, where - is stdin. flag names the file flag in a
// read failure.
func textOrFile(stdin io.Reader, text, file, flag string) (string, error) {
	if file == "" {
		return text, nil
	}
	var data []byte
	var err error
	if file == "-" {
		data, err = io.ReadAll(stdin)
	} else {
		data, err = os.ReadFile(file)
	}
	if err != nil {
		return "", fmt.Errorf("read %s: %w", flag, err)
	}
	return string(data), nil
}
