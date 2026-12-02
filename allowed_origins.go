package main

import (
	"context"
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
		"MultiPaaS refuses no origin yet: it records the ones it will refuse once allowlists are enforced, at most 100 " +
		"per environment. Recording is best effort: a full environment, an origin over 300 characters, an origin past " +
		"an environment's first 20 new ones in a minute and some counts when a server is recycled are skipped, so an " +
		"origin missing from the list may still have called. A recorded origin with a reason can't be added, for " +
		"example http on a host other than localhost."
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
		"holds it. Refused with NOT_FOUND: check the id with multipaas envs list; a deployer can change only an " +
		"environment it created."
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
		"id with multipaas envs list; a deployer can change only an environment it created."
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

// change reads the environment's custom origins, and sets them to what edit makes of them.
func (t originsTarget) change(ctx context.Context, s *session, edit func([]string) ([]string, error)) (any, func(io.Writer), error) {
	var view EnvironmentOriginsParts
	err := s.inApp(ctx, t.appID, func(client graphql.Client) error {
		current, err := t.read(ctx, client)
		if err != nil {
			return err
		}
		origins, err := edit(current.AllowedOrigins)
		if err != nil {
			return err
		}
		response, err := SetEnvironmentAllowedOrigins(ctx, client, SetEnvironmentAllowedOriginsInput{Id: current.Id, Origins: origins})
		if err != nil {
			return err
		}
		view = response.SetEnvironmentAllowedOrigins.EnvironmentOriginsParts
		return nil
	})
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
		fmt.Fprintln(out, "\nCalls from origins not on the list (not refused yet):")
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
