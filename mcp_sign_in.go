package main

import (
	"context"
	"fmt"
	"io"

	"github.com/Khan/genqlient/graphql"
	"github.com/spf13/cobra"
)

type mcpSignIn struct {
	ApplicationID string `json:"applicationId"`
	MCPSignInDays int    `json:"mcpSignInDays"`
}

// appsMCPSignIn shows how long agents stay signed in to an application's MCP server, or sets it with --days. Setting
// it needs application.manage_oauth from a role granted in every environment.
func appsMCPSignIn(command commandFunc) *cobra.Command {
	var appID string
	var days int
	var cmd *cobra.Command
	cmd = command("mcp-sign-in", "Show or set how many days Claude, Codex and other agents stay signed in to an application's MCP server", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
		var current mcpSignIn
		err := s.inApp(ctx, appID, func(client graphql.Client) error {
			if cmd.Flags().Changed("days") {
				response, err := UpdateMcpSignIn(ctx, client, UpdateMcpSignInInput{SignInDays: days})
				if err == nil {
					current = mcpSignIn{ApplicationID: response.UpdateMcpSignIn.Id, MCPSignInDays: response.UpdateMcpSignIn.McpSignInDays}
				}
				return err
			}
			response, err := McpSignIn(ctx, client, appID)
			if err != nil {
				return err
			}
			if response.Application == nil {
				return &cliError{exit: exitRefused, Code: "NOT_FOUND", Message: "no application " + appID + " that you can reach"}
			}
			current = mcpSignIn{ApplicationID: response.Application.Id, MCPSignInDays: response.Application.McpSignInDays}
			return nil
		})
		return current, func(out io.Writer) {
			fmt.Fprintf(out, "agents stay signed in to application %s for %s\n", current.ApplicationID, dayCount(current.MCPSignInDays))
		}, err
	})
	appFlag(cmd, &appID)
	cmd.Flags().IntVar(&days, "days", 0, "the new length, 1 to 365 days, counted from when the user signs in; a change applies to later sign-ins")
	return cmd
}

func dayCount(n int) string {
	if n == 1 {
		return "1 day"
	}
	return fmt.Sprintf("%d days", n)
}
