package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/Khan/genqlient/graphql"
	"github.com/spf13/cobra"
)

// originsCommands list and change the origins a browser may call an environment's API from.
func originsCommands(command commandFunc) *cobra.Command {
	return group("origins", "The origins a browser may call an environment's API from", originsList(command), originsAdd(command), originsRemove(command))
}

// originsTarget is the environment an origins command acts on.
type originsTarget struct{ appID, envID string }

func (t *originsTarget) flags(cmd *cobra.Command) {
	appFlag(cmd, &t.appID)
	cmd.Flags().StringVar(&t.envID, "env", "", "the environment's id (from envs list)")
	_ = cmd.MarkFlagRequired("env")
}

func originsList(command commandFunc) *cobra.Command {
	var target originsTarget
	cmd := command("list", "List an environment's allowed origins and the origins calls came from that it doesn't allow", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
		var view EnvironmentOriginsParts
		err := s.inApp(ctx, target.appID, func(client graphql.Client) error {
			var err error
			view, err = target.read(ctx, client)
			return err
		})
		return map[string]EnvironmentOriginsParts{"origins": view}, printOrigins(view), err
	})
	cmd.Long = "Lists every origin the environment allows, with its source: its site's address (HOSTED_SITE), its own " +
		"sign-in callbacks (ENVIRONMENT_REDIRECT_URI), the sign-in clients' callbacks (OAUTH_CLIENT_REDIRECT_URI) and " +
		"the ones added with origins add (CUSTOM). Then lists the origins calls came from that it doesn't allow. " +
		"In an environment it was only allowed to publish, a deployer sees no origins: they're hidden from it. " +
		"Where MultiPaaS enforces the list (allowedOriginsEnforced in --json), the app's generated API and " +
		"/oauth/userinfo refuse a browser calling from an origin off it, and an origin added is allowed within a " +
		"minute; calls with no Origin, such as this CLI's, never are, and neither are calls from the MultiPaaS " +
		"console's own origin. Where it doesn't yet, nothing is refused. Either way it records origins calls came " +
		"from that the list didn't hold, with these exceptions: the MultiPaaS console's own origin is never listed; " +
		"where MultiPaaS enforces the list, a browser asks the generated API before each call, and an origin no " +
		"environment of the app allows is refused at that question, so its generated-API calls aren't recorded (its " +
		"/oauth/userinfo calls still are); and recording is best effort, as below. Recorded origins are kept; list " +
		"prints those not allowed among the 100 seen most recently, each with the count of its calls MultiPaaS " +
		"recorded. An environment records a new origin only while fewer than 100 of its recorded origins hold a " +
		"place; one that is allowed now, deleted, or not seen for 30 days holds none. Recording is best effort: an " +
		"origin over 300 characters, an origin past an environment's first 20 new ones in a minute and some counts " +
		"when a server is recycled are skipped, so an origin missing from what list prints may still have called. A " +
		"recorded origin with a reason can't be added, for example http on a host other than localhost."
	target.flags(cmd)
	return cmd
}

func originsAdd(command commandFunc) *cobra.Command {
	var target originsTarget
	var origins []string
	cmd := command("add", "Allow an origin to call an environment's API", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
		return target.change(ctx, s, func(current []string) ([]string, error) {
			return append(current, origins...), nil
		})
	})
	cmd.Long = "Adds custom origins to the environment's allowlist: https://host or https://host:port, or http on " +
		"localhost or 127.0.0.1, with no path. At most 20 per environment. Needs environment.manage from a role " +
		"granted in every environment, or a deployer's credential on an environment that deployer created. " +
		"Refused with UNAUTHORIZED: ask an admin for environment.manage in every environment, or act as someone who " +
		"holds it; a deployer gets it in an environment it was only allowed to publish. Refused with NOT_FOUND: check " +
		"the id with multipaas envs list; a deployer can change only an environment it created. " + changeRetryNote
	target.flags(cmd)
	cmd.Flags().StringArrayVar(&origins, "origin", nil, "an origin to allow (repeatable)")
	_ = cmd.MarkFlagRequired("origin")
	return cmd
}

func originsRemove(command commandFunc) *cobra.Command {
	var target originsTarget
	var origins []string
	cmd := command("remove", "Take a custom origin off an environment's allowlist", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
		return target.change(ctx, s, func(current []string) ([]string, error) {
			kept := slices.Clone(current)
			for _, origin := range origins {
				i := slices.Index(kept, normalizeOrigin(origin))
				if i < 0 {
					return nil, &cliError{exit: exitRefused, Code: "NOT_FOUND", Message: origin + " isn't one of the environment's custom origins"}
				}
				kept = slices.Delete(kept, i, i+1)
			}
			return kept, nil
		})
	})
	cmd.Long = "Removes custom origins from the environment's allowlist. An origin from the environment's site or a " +
		"sign-in callback isn't custom: it goes when its source does. The scheme and host are matched in any case, " +
		"and a default port and a trailing / are ignored, so HTTPS://App.Example.com:443/ removes " +
		"https://app.example.com. Give an internationalized host as list shows it (in its xn-- form): MultiPaaS " +
		"stores it that way. Needs environment.manage from a role granted in every environment, or a " +
		"deployer's credential on an environment that deployer created. Refused with UNAUTHORIZED: ask an admin for " +
		"environment.manage in every environment, or act as someone who holds it. Refused with NOT_FOUND: check the " +
		"id with multipaas envs list; a deployer can change only an environment it created, and in one it was only " +
		"allowed to publish the custom origins read as empty, so it gets NOT_FOUND. " + changeRetryNote
	target.flags(cmd)
	cmd.Flags().StringArrayVar(&origins, "origin", nil, "a custom origin to remove (repeatable)")
	_ = cmd.MarkFlagRequired("origin")
	return cmd
}

func (t originsTarget) read(ctx context.Context, client graphql.Client) (EnvironmentOriginsParts, error) {
	response, err := EnvironmentAllowedOrigins(ctx, client)
	if err != nil {
		return EnvironmentOriginsParts{}, err
	}
	for _, e := range response.Me.Application.Environments {
		if strings.EqualFold(e.Id, t.envID) {
			return e.EnvironmentOriginsParts, nil
		}
	}
	return EnvironmentOriginsParts{}, &cliError{exit: exitRefused, Code: "NOT_FOUND", Message: "environment not found"}
}

// changeAttempts is how many times change reads and sets before giving up on a list that keeps changing.
const changeAttempts = 3

const changeRetryNote = "If someone else changes the list at the same time, the change is reapplied to theirs; it " +
	"tries up to 3 times in all, then is refused with ORIGINS_CHANGED: run it again."

// change reads the environment's custom origins and sets them to what edit makes of them, naming the list it read, so
// a change another writer made in between is never overwritten: it reads again and reapplies edit.
func (t originsTarget) change(ctx context.Context, s *session, edit func([]string) ([]string, error)) (any, func(io.Writer), error) {
	var view EnvironmentOriginsParts
	scope, err := s.appScope(ctx, t.appID, "")
	if err != nil {
		return map[string]EnvironmentOriginsParts{"origins": view}, printOrigins(view), err
	}
	for attempt := 1; ; attempt++ {
		err = s.call(ctx, scope, func(client graphql.Client) error {
			current, err := t.read(ctx, client)
			if err != nil {
				return err
			}
			origins, err := edit(current.AllowedOrigins)
			if err != nil {
				return err
			}
			read := append([]string{}, current.AllowedOrigins...)
			response, err := SetEnvironmentAllowedOrigins(ctx, client, SetEnvironmentAllowedOriginsInput{Id: current.Id, Origins: origins, ExpectedOrigins: read})
			if err != nil {
				return err
			}
			view = response.SetEnvironmentAllowedOrigins.EnvironmentOriginsParts
			return nil
		})
		// call maps the refusal to a *cliError only after the callback returns.
		var refusal *cliError
		if !errors.As(err, &refusal) || refusal.Code != "ORIGINS_CHANGED" || attempt == changeAttempts {
			break
		}
	}
	return map[string]EnvironmentOriginsParts{"origins": view}, printOrigins(view), err
}

func printOrigins(view EnvironmentOriginsParts) func(io.Writer) {
	return func(out io.Writer) {
		table(out, "ORIGIN\tSOURCE", view.EffectiveAllowedOrigins, func(o EnvironmentOriginsPartsEffectiveAllowedOriginsAllowedOrigin) string {
			return o.Origin + "\t" + string(o.Source)
		})
		var refused []EnvironmentOriginsPartsObservedOriginsObservedOrigin
		for _, o := range view.ObservedOrigins {
			if !o.Allowed {
				refused = append(refused, o)
			}
		}
		if len(refused) == 0 {
			return
		}
		if view.AllowedOriginsEnforced {
			fmt.Fprintln(out, "\nOrigins not on the list, refused now:")
		} else {
			fmt.Fprintln(out, "\nCalls from origins not on the list (not refused yet):")
		}
		table(out, "ORIGIN\tCALLS\tLAST SEEN\tCAN'T ADD BECAUSE", refused, func(o EnvironmentOriginsPartsObservedOriginsObservedOrigin) string {
			return o.Origin + "\t" + strconv.Itoa(o.RequestCount) + "\t" + o.LastSeenAt + "\t" + o.CannotAddReason
		})
	}
}

// normalizeOrigin lowercases origin's scheme and host and drops a default port and a trailing /. A value that is not
// a URL with a host, or that has user info, a path other than /, a query or a fragment, comes back as given, so it
// matches no stored origin.
func normalizeOrigin(origin string) string {
	trimmed := strings.TrimSpace(origin)
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" || parsed.User != nil || (parsed.Path != "" && parsed.Path != "/") ||
		strings.ContainsAny(trimmed, "?#") {
		return origin
	}
	scheme, host, port := strings.ToLower(parsed.Scheme), strings.ToLower(parsed.Hostname()), parsed.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		return scheme + "://" + net.JoinHostPort(host, port)
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return scheme + "://" + host
}
