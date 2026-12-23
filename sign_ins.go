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
	cmd.AddCommand(signInsEnd(command))
	return cmd
}

// signInsEnd ends one sign-in from sign-ins. One that has already ended comes back unchanged. It needs
// application.manage_oauth on the application.
func signInsEnd(command commandFunc) *cobra.Command {
	var appID, tenantID, signInID string
	cmd := command("end", "End one of an end user's sign-ins: its tokens stop working at once", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
		var ended SignInParts
		err := s.inApp(ctx, appID, func(client graphql.Client) error {
			response, err := EndSignIn(ctx, client, EndSignInInput{AppTenantId: tenantID, Id: signInID})
			if err != nil {
				return err
			}
			ended = response.EndSignIn.SignInParts
			if ended.Id == "" || (ended.Status != SignInStatusRevoked && ended.Status != SignInStatusExpired) {
				return &cliError{exit: exitRefused, Code: "CLI_ERROR", Message: "the server's answer did not show that the sign-in ended; run sign-ins to see whether it is still active"}
			}
			return nil
		})
		return map[string]SignInParts{"signIn": ended}, printSignIns([]SignInParts{ended}), err
	})
	cmd.Long = "End one of an end user's sign-ins: its tokens stop working at once, and the user's other sign-ins keep working. " +
		"A sign-in that has already ended is printed unchanged.\n\n" +
		"This doesn't sign the user's browser out of MultiPaaS, so a lost laptop may be able to sign in again. To lock it out, remove the user's access too."
	appFlag(cmd, &appID)
	tenantFlag(cmd, &appID, &tenantID, nil)
	cmd.Flags().StringVar(&signInID, "id", "", "the sign-in's id (from sign-ins)")
	_ = cmd.MarkFlagRequired("id")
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
