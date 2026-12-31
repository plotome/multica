package main

import (
	"errors"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/spf13/cobra"
)

func init() {
	cmd := &cobra.Command{
		Use:   "pat-self",
		Short: "Show the current REST PAT, user and workspace IDs (JSON only)",
		RunE:  runPATSelf,
	}
	cmd.SetFlagErrorFunc(func(*cobra.Command, error) error {
		return errors.New("invalid auth pat-self flag")
	})
	authCmd.AddCommand(cmd)
}

func runPATSelf(cmd *cobra.Command, args []string) error {
	if len(args) != 0 || inDaemonManagedExecutionContext() || inDaemonTaskIdentityContext() {
		return errors.New("auth pat-self requires a local PAT profile and takes no arguments")
	}
	token := resolveToken(cmd)
	server := tryResolveServerURL(cmd)
	workspace, err := uuid.Parse(resolveWorkspaceID(cmd))
	if validateLoginTokenPrefix(token) != nil || server == "" || err != nil || workspace == uuid.Nil {
		return errors.New("auth pat-self requires a REST PAT, server and workspace ID")
	}

	client := cli.NewAPIClient(server, workspace.String(), token)
	ctx, cancel := cli.APIContext(cmd.Context())
	defer cancel()
	out, err := client.CurrentPAT(ctx)
	if err != nil {
		return err
	}
	return cli.PrintJSON(cmd.OutOrStdout(), out)
}
