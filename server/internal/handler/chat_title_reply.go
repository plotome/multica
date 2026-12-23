package handler

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/chattitle"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// An opening message like "take a look at this" gives the first title pass
// nothing to work with; the agent's reply says what the chat is about.
const chatTitleReplySystemPrompt = chatTitleSystemPrompt + `

The input has two labeled sections: the user's opening message and an agent reply from the same chat.
- Use the reply to learn what a vague message is about. The title still names what the user wants, not what the agent did or said.
- When the message only points at something, such as a link, a file or "this", name the subject the reply found there instead of the kind of thing it is or the act of summarizing it.
- The language rule refers to the user's message, not to the reply.`

// refineChatTitleAfterReply retitles a chat once an agent has answered, as long
// as its title is still an automatic one: the text derived from the first
// message, or the title generated from it. A title the user typed matches
// neither and is kept. Returns immediately.
func (h *Handler) refineChatTitleAfterReply(sessionID pgtype.UUID, reply string) {
	if h.LLM == nil || !h.LLM.Enabled() {
		return
	}
	h.runChatTitleGeneration(sessionID, func(ctx context.Context) (db.ChatSession, bool, error) {
		session, err := h.Queries.GetChatSession(ctx, sessionID)
		if err != nil {
			return db.ChatSession{}, false, err
		}
		return h.refineChatSessionTitle(ctx, session, reply)
	})
}

// refineChatSessionTitle is the synchronous core of refineChatTitleAfterReply.
func (h *Handler) refineChatSessionTitle(ctx context.Context, session db.ChatSession, reply string) (db.ChatSession, bool, error) {
	first, err := h.Queries.GetFirstChatUserMessage(ctx, session.ID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.ChatSession{}, false, nil
		}
		return db.ChatSession{}, false, err
	}

	key := uuidToString(session.ID)
	generated := false
	if h.autoChatTitles != nil {
		title, ok := h.autoChatTitles.Load(key)
		generated = ok && title == session.Title
	}
	if !generated {
		derived, err := h.derivedChatTitle(ctx, session, first)
		if err != nil || derived == "" || derived != session.Title {
			return db.ChatSession{}, false, err
		}
	}

	updated, applied, err := h.generateChatTitleFrom(ctx, session.ID, session.Title,
		chatTitleReplySystemPrompt, chatTitleReplyPrompt(first.Content, reply))
	if err == nil && generated {
		h.autoChatTitles.CompareAndDelete(key, session.Title)
	}
	return updated, applied, err
}

// derivedChatTitle recomputes the title the first message was given on send.
func (h *Handler) derivedChatTitle(ctx context.Context, session db.ChatSession, first db.ChatMessage) (string, error) {
	if strings.TrimSpace(first.Content) != "" {
		return chattitle.Derive(first.Content), nil
	}
	attachments, err := h.Queries.ListAttachmentsByChatMessage(ctx, db.ListAttachmentsByChatMessageParams{
		ChatMessageID: first.ID,
		WorkspaceID:   session.WorkspaceID,
	})
	if err != nil || len(attachments) == 0 {
		return "", err
	}
	return chattitle.DeriveFromFilename(attachments[0].Filename), nil
}

func chatTitleReplyPrompt(message, reply string) string {
	message = strings.TrimSpace(message)
	if message == "" {
		message = "(only an attachment)"
	}
	return "USER MESSAGE:\n" + chatTitleSourceText(message) +
		"\n\nAGENT REPLY:\n" + chatTitleSourceText(strings.TrimSpace(reply))
}
