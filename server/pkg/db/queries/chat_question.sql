-- name: CreateChatQuestion :one
-- A standalone assistant message is not the task's terminal reply. The stable
-- message ID makes a lost response safe to retry without changing the card.
INSERT INTO chat_message (id, chat_session_id, role, content, question_card)
SELECT @message_id, cs.id, 'assistant', @content, @card::jsonb
FROM chat_session cs JOIN agent_task_queue t ON t.chat_session_id = cs.id
WHERE cs.id = @session_id AND cs.workspace_id = @workspace_id
  AND cs.status = 'active' AND NOT cs.is_project_channel AND NOT cs.is_project_main
  AND t.id = @turn_id AND t.agent_id = cs.agent_id AND t.status = 'running'
  AND t.regenerate_quick_actions_for IS NULL
  AND NOT EXISTS (SELECT 1 FROM channel_chat_session_binding b WHERE b.chat_session_id = cs.id)
FOR KEY SHARE OF cs
ON CONFLICT (id) DO NOTHING
RETURNING *;

-- name: GetChatQuestion :one
SELECT * FROM chat_message
WHERE id = @message_id AND chat_session_id = @session_id AND question_card IS NOT NULL;

-- name: CloseChatQuestion :one
UPDATE chat_message SET question_card = question_card || @decision::jsonb
WHERE id = @message_id AND chat_session_id = @session_id AND question_card->>'status' = 'open'
RETURNING id;

-- name: ListPendingChatQuestions :many
SELECT m.id, m.chat_session_id, cs.agent_id, cs.title, (m.question_card->'question'->'questions'->0->>'title')::text AS prompt
FROM chat_message m JOIN chat_session cs ON cs.id = m.chat_session_id
WHERE cs.workspace_id = @workspace_id AND cs.creator_id = @creator_id
  AND cs.status = 'active' AND NOT cs.is_project_channel AND NOT cs.is_project_main
  AND m.question_card->>'status' = 'open'
ORDER BY m.created_at DESC, m.id;
