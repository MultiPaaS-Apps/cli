package main

import (
	"context"
	"fmt"
	"io"

	"github.com/Khan/genqlient/graphql"
	"github.com/spf13/cobra"
)

// deployerCommands manage the credentials CI uses to create and remove test environments, and which environments'
// sites they may publish. allow-site and revoke-site need environment.manage in the environment; the rest need
// access.manage.application on the application.
func deployerCommands(command commandFunc) *cobra.Command {
	return group("deployers", "Manage the credentials CI uses to create and remove test environments and publish environments' sites",
		deployersList(command), deployersCreate(command), deployersDelete(command),
		deployersAllowSite(command), deployersRevokeSite(command),
		deprecatedAs(deployersRetire(command), "deployers retire", "deployers delete"))
}

func deployersList(command commandFunc) *cobra.Command {
	var appID string
	cmd := command("list", "List the application's deployers", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
		listed := []DeployerParts{}
		err := s.inApp(ctx, appID, func(client graphql.Client) error {
			response, err := Deployers(ctx, client, appID)
			if err == nil {
				for _, deployer := range response.Application.Deployers {
					listed = append(listed, deployer.DeployerParts)
				}
			}
			return err
		})
		return map[string]any{"deployers": listed}, func(out io.Writer) {
			table(out, "NAME\tCLIENT ID\tSECRET ENDS\tCREATED", listed, func(d DeployerParts) string {
				return fmt.Sprintf("%s\t%s\t%s\t%s", d.Name, d.Id, d.LastFour, d.CreatedAt)
			})
		}, err
	})
	appFlag(cmd, &appID)
	return cmd
}

func deployersCreate(command commandFunc) *cobra.Command {
	var appID, name string
	cmd := command("create", "Create a deployer and its secret", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
		var created DeployerParts
		var secret string
		err := s.inApp(ctx, appID, func(client graphql.Client) error {
			response, err := CreateDeployer(ctx, client, CreateDeployerInput{ApplicationId: appID, Name: name})
			if err == nil {
				created = response.CreateDeployer.Deployer.DeployerParts
				secret = response.CreateDeployer.Secret
			}
			return err
		})
		return map[string]any{"deployer": created, "secret": secret}, printSecret(created.Id, secret), err
	})
	appFlag(cmd, &appID)
	cmd.Flags().StringVar(&name, "name", "", "the deployer's name")
	_ = cmd.MarkFlagRequired("name")
	return cmd
}

func deployersDelete(command commandFunc) *cobra.Command {
	var appID, id string
	cmd := command("delete", "Delete a deployer; its tokens stop working at once", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
		deletedID := id
		err := s.inApp(ctx, appID, func(client graphql.Client) error {
			response, err := DeleteDeployer(ctx, client, id)
			if err == nil {
				deletedID = response.DeleteDeployer.Id
			}
			return err
		})
		return map[string]any{"deleted": true, "id": deletedID}, func(out io.Writer) { fmt.Fprintf(out, "Deleted deployer %s\n", deletedID) }, err
	})
	appFlag(cmd, &appID)
	cmd.Flags().StringVar(&id, "id", "", "the deployer's client ID, from deployers list")
	_ = cmd.MarkFlagRequired("id")
	return cmd
}

func deployersAllowSite(command commandFunc) *cobra.Command {
	return deployerSiteCommand(command, "allow-site",
		"Let a deployer publish and remove one environment's site, such as production's; it gains nothing else there",
		"Allowed", func(ctx context.Context, client graphql.Client, appID, envID, id string) ([]SitePublisherParts, error) {
			response, err := AllowDeployerSitePublishing(ctx, client, appID, envID, id)
			if err != nil {
				return nil, err
			}
			publishers := []SitePublisherParts{}
			for _, publisher := range response.AllowDeployerSitePublishing.SitePublishers {
				publishers = append(publishers, publisher.SitePublisherParts)
			}
			return publishers, nil
		})
}

func deployersRevokeSite(command commandFunc) *cobra.Command {
	return deployerSiteCommand(command, "revoke-site",
		"Stop a deployer publishing one environment's site; the site it published stays live",
		"Revoked", func(ctx context.Context, client graphql.Client, appID, envID, id string) ([]SitePublisherParts, error) {
			response, err := RevokeDeployerSitePublishing(ctx, client, appID, envID, id)
			if err != nil {
				return nil, err
			}
			publishers := []SitePublisherParts{}
			for _, publisher := range response.RevokeDeployerSitePublishing.SitePublishers {
				publishers = append(publishers, publisher.SitePublisherParts)
			}
			return publishers, nil
		})
}

// deployerSiteCommand is allow-site or revoke-site: --id names the deployer, --env the environment.
func deployerSiteCommand(command commandFunc, name, short, verb string,
	call func(ctx context.Context, client graphql.Client, appID, envID, id string) ([]SitePublisherParts, error)) *cobra.Command {
	var appID, envID, id string
	cmd := command(name, short, func(ctx context.Context, s *session) (any, func(io.Writer), error) {
		var publishers []SitePublisherParts
		scope, err := s.appScope(ctx, appID, "")
		if err == nil && envID == "" {
			var environments []EnvironmentParts
			environments, err = s.environmentsIn(ctx, scope)
			for _, environment := range environments {
				if environment.IsDefault {
					envID = environment.Id
				}
			}
		}
		if err == nil {
			err = s.call(ctx, scope, func(client graphql.Client) error {
				var err error
				publishers, err = call(ctx, client, appID, envID, id)
				return err
			})
		}
		return map[string]any{"environmentId": envID, "sitePublishers": publishers}, func(out io.Writer) {
			fmt.Fprintf(out, "%s deployer %s on environment %s\n", verb, id, envID)
		}, err
	})
	appFlag(cmd, &appID)
	envFlagFromProject(cmd, &appID, &envID, nil)
	cmd.Flags().StringVar(&id, "id", "", "the deployer's client ID, from deployers list")
	_ = cmd.MarkFlagRequired("id")
	return cmd
}

func deployersRetire(command commandFunc) *cobra.Command {
	var appID, id string
	cmd := command("retire", "Retire a deployer; its tokens stop working at once", func(ctx context.Context, s *session) (any, func(io.Writer), error) {
		retiredID := id
		err := s.inApp(ctx, appID, func(client graphql.Client) error {
			response, err := RetireDeployer(ctx, client, id)
			if err == nil {
				retiredID = response.RetireDeployer.Id
			}
			return err
		})
		return map[string]any{"retired": true, "id": retiredID}, func(out io.Writer) { fmt.Fprintf(out, "Retired deployer %s\n", retiredID) }, err
	})
	appFlag(cmd, &appID)
	cmd.Flags().StringVar(&id, "id", "", "the deployer's client ID, from deployers list")
	_ = cmd.MarkFlagRequired("id")
	return cmd
}
