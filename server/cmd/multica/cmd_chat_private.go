package main

import (
	"encoding/json"
	"net/url"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/spf13/cobra"
)

func init() {
	group := &cobra.Command{Use: "private", Short: "Use the host-bound private chat (JSON only)"}
	for _, op := range []string{"wake", "identity", "source"} {
		c := &cobra.Command{Use: op, Args: cobra.NoArgs, RunE: runPrivateChat}
		switch op {
		case "wake":
			c.Short = "Request the fixed private turn once per key"
			c.Flags().String("key", "", "Idempotency key")
			_ = c.MarkFlagRequired("key")
		case "identity":
			c.Short = "Verify this running private turn"
		case "source":
			c.Short = "Read verified direct messages in a half-open interval"
			for _, name := range []string{"since", "until"} {
				c.Flags().String(name, "", "RFC3339 timestamp")
				_ = c.MarkFlagRequired(name)
			}
		}
		group.AddCommand(c)
	}
	chatCmd.AddCommand(group)
}

func runPrivateChat(cmd *cobra.Command, _ []string) error {
	client, ctx, cancel, err := chatWakeupClient(cmd)
	if err != nil {
		return err
	}
	defer cancel()
	path := "/api/chat/private/" + cmd.Name()
	var data json.RawMessage
	if cmd.Name() == "wake" {
		key, _ := cmd.Flags().GetString("key")
		err = client.PostJSON(ctx, path, map[string]string{"key": key}, &data)
	} else {
		if cmd.Name() == "source" {
			q := url.Values{}
			for _, name := range []string{"since", "until"} {
				value, _ := cmd.Flags().GetString(name)
				q.Set(name, value)
			}
			path += "?" + q.Encode()
		}
		err = client.GetJSON(ctx, path, &data)
	}
	if err != nil {
		return err
	}
	return cli.PrintJSON(cmd.OutOrStdout(), data)
}
