package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/agentquestion"
	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/spf13/cobra"
)

func init() {
	group := &cobra.Command{Use: "question", Short: "Ask in the current direct chat"}
	ask := &cobra.Command{Use: "ask --file questions.json", Short: "Post one decision card for this turn", Args: cobra.NoArgs,
		Long: `Post a card in the current direct chat and end the turn. Retry the same file if the receipt was lost.
Use the issue question JSON format, with optional "text" above the card. Example:
{"text":"Choose an export","questions":[{"id":"format","type":"single","title":"Which format?","options":[{"id":"pdf","label":"PDF","recommended":true},{"id":"csv","label":"CSV"}]}]}
Use type "multiple" for checkboxes. Free text is allowed unless allow_other is false.`,
		RunE: runChatQuestionAsk}
	ask.Flags().String("file", "", "UTF-8 question JSON in the working directory")
	group.AddCommand(ask)
	chatCmd.AddCommand(group)
}

type chatQuestionReceipt struct {
	Session string `json:"chat_session_id"`
	Message string `json:"message_id"`
}

func (r chatQuestionReceipt) valid() bool {
	s, e := uuid.Parse(r.Session)
	m, f := uuid.Parse(r.Message)
	return e == nil && f == nil && s != uuid.Nil && m != uuid.Nil
}

func runChatQuestionAsk(cmd *cobra.Command, _ []string) (err error) {
	path, _ := cmd.Flags().GetString("file")
	if path == "" {
		return errors.New("--file is required")
	}
	raw, err := readQuestionFile(cmd, path)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			agentquestion.RedactChatQuestion(&raw)
			fmt.Fprintln(cmd.ErrOrStderr(), "No confirmed card. Include these questions and options in the chat reply:\n"+agentquestion.RenderQuestion(raw))
		}
	}()
	q, err := agentquestion.Normalize(raw)
	if err != nil {
		return err
	}
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	var receipt chatQuestionReceipt
	if err = client.PostJSON(ctx, "/api/chat/questions", q, &receipt); err != nil {
		return err
	}
	if !receipt.valid() {
		return errors.New("missing chat question receipt")
	}
	return json.NewEncoder(cmd.OutOrStdout()).Encode(receipt)
}
