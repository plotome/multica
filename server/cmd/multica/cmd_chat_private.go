package main

import (
	"encoding/json"
	"errors"
	"github.com/multica-ai/multica/server/pkg/protocol"
	"net/url"

	"github.com/google/uuid"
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
			c.Flags().String("resume-after", "", "Resume a completed silent wake once using its task ID")
			c.Flags().String("repair-after", "", "Repair a legacy silent review once using its task ID")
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
		payload := map[string]string{"key": key}
		if cmd.Flags().Changed("resume-after") {
			task, _ := cmd.Flags().GetString("resume-after")
			id, parseErr := uuid.Parse(task)
			if parseErr != nil || id == uuid.Nil || id.String() != task {
				return errors.New("expected the original task ID")
			}
			payload["resume_after"] = task
		}
		if cmd.Flags().Changed("repair-after") {
			repair, _ := cmd.Flags().GetString("repair-after")
			id, e := uuid.Parse(repair)
			if e != nil || id == uuid.Nil || id.String() != repair || payload["resume_after"] == "" || repair == payload["resume_after"] {
				return errors.New("expected distinct original and legacy review IDs")
			}
			payload["repair_after"] = repair
		}
		_, err = client.PostJSONWithHeaders(ctx, path, payload, map[string]string{"X-Private-Review": protocol.DaemonCapabilityPrivateRepairV2}, &data)
		if original := payload["resume_after"]; err == nil && original != "" {
			var receipt struct {
				RepairOf string `json:"repair_of"`
				ReviewOf string `json:"review_of"`
				Task     string `json:"task_id"`
			}
			if json.Unmarshal(data, &receipt) != nil || receipt.ReviewOf != original || receipt.Task == "" || receipt.Task == original || receipt.RepairOf != payload["repair_after"] || receipt.Task == receipt.RepairOf {
				return errors.New("invalid review receipt")
			}
		}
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
