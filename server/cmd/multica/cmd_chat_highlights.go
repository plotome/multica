package main

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/spf13/cobra"
)

func init() { chatCmd.AddCommand(newChatHighlightsCommand()) }

func newChatHighlightsCommand() *cobra.Command {
	var from string
	var bound bool
	cmd := &cobra.Command{Use: "highlights", Short: "Export your personal highlights across direct chats as JSON", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		var since time.Time
		if from != "" {
			t, err := time.ParseInLocation(time.DateOnly, from, time.Local)
			if err != nil {
				return fmt.Errorf("--from expects YYYY-MM-DD")
			}
			since = t
		}
		client, err := newAPIClient(cmd)
		if err != nil {
			return err
		}
		ctx, cancel := cli.APIContext(cmd.Context())
		defer cancel()
		var result struct {
			UserID      string           `json:"user_id"`
			WorkspaceID string           `json:"workspace_id"`
			Highlights  []map[string]any `json:"highlights"`
			Count       int              `json:"count"`
			Filtered    bool             `json:"filtered"`
		}
		path := "/api/chat/highlights?export=1"
		if bound {
			path = "/api/chat/private/highlights"
		}
		if err := client.GetJSON(ctx, path, &result); err != nil {
			return err
		}
		rows := result.Highlights
		if rows == nil || len(rows) != result.Count || result.WorkspaceID == "" || result.UserID == "" {
			return fmt.Errorf("incomplete highlights export")
		}
		out := make([]map[string]any, 0, len(rows))
		for _, row := range rows {
			t, err := time.Parse(time.RFC3339, strVal(row, "created_at"))
			if err != nil {
				return err
			}
			if !t.Before(since) {
				out = append(out, row)
			}
		}
		result.Highlights = out
		result.Count = len(out)
		result.Filtered = from != ""
		return json.NewEncoder(cmd.OutOrStdout()).Encode(result)
	}}
	cmd.Flags().BoolVar(&bound, "bound-service", false, "Use the fixed private scheduler binding (service only)")
	cmd.Flags().StringVar(&from, "from", "", "Earliest highlight date (YYYY-MM-DD, local time)")
	cmd.Flags().String("output", "json", "JSON only")
	return cmd
}
