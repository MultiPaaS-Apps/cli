package main

import (
	"context"
	"fmt"
	"io"

	"github.com/Khan/genqlient/graphql"
	"github.com/spf13/cobra"
)

// signInsCommand lists one end user's sign-ins in an app-tenant, newest first, each a refresh-token chain
// with when and why it ended. It needs application.manage_oauth on the application.
func signInsCommand(command commandFunc) *cobra.Command {
	var appID, tenantID, email string
	cmd := command("sign-ins", "List an end user's sign-ins in an app-tenant, newest first, with each one's latest 20 tokens and why it ended", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
		signIns := []SignInParts{}
		err := s.inApp(ctx, appID, func(client graphql.Client) error {
			response, err := SignIns(ctx, client, tenantID, email)
			if err != nil {
				return err
			}
			signIns = signIns[:0]
			for _, signIn := range response.SignIns {
				signIns = append(signIns, signIn.SignInParts)
			}
			return nil
		})
		return map[string][]SignInParts{"signIns": signIns}, printSignIns(signIns), err
	})
	appFlag(cmd, &appID)
	tenantFlag(cmd, &appID, &tenantID, nil)
	cmd.Flags().StringVar(&email, "email", "", "the end user's email address")
	_ = cmd.MarkFlagRequired("email")
	return cmd
}

func printSignIns(signIns []SignInParts) func(io.Writer) {
	return func(out io.Writer) {
		if len(signIns) == 0 {
			fmt.Fprintln(out, "no sign-ins")
			return
		}
		for i, signIn := range signIns {
			if i > 0 {
				fmt.Fprintln(out)
			}
			fmt.Fprintf(out, "sign-in %s through %q (%s)\n", signIn.Id, signIn.OauthClient.Name, signIn.OauthClient.Id)
			line := "started " + signIn.StartedAt + ", " + string(signIn.Status)
			if signIn.Status != SignInStatusActive && signIn.EndedAt != nil {
				line += " at " + *signIn.EndedAt
			}
			if signIn.Status == SignInStatusRevoked {
				line += ": " + revokedReason(signIn.EndReason)
			}
			fmt.Fprintln(out, line)
			table(out, "TOKEN\tISSUED\tEXPIRES\tREVOKED\tREASON", signIn.Tokens, func(token SignInPartsTokensSignInToken) string {
				revoked, reason := "-", "-"
				if token.RevokedAt != nil {
					revoked, reason = *token.RevokedAt, revokedReason(token.RevokedReason)
				}
				return token.Id + "\t" + token.IssuedAt + "\t" + token.ExpiresAt + "\t" + revoked + "\t" + reason
			})
		}
	}
}

// revokedReason names why a sign-in or token was revoked. One revoked before MultiPaaS recorded reasons has none.
func revokedReason(reason *SignInEndReason) string {
	if reason == nil {
		return "reason not recorded"
	}
	return string(*reason)
}
