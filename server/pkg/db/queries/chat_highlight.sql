-- name: CreateChatHighlight :execrows
INSERT INTO chat_highlight (message_id, user_id, start_offset, quote, prefix, suffix, note)
SELECT m.id, s.creator_id, @start_offset, @quote, @prefix, @suffix, @note
FROM chat_message m JOIN chat_session s ON m.chat_session_id = s.id
WHERE m.id = @message_id AND s.id = @session_id AND s.workspace_id = @workspace_id
  AND s.creator_id = @user_id AND m.message_kind = 'message'
  AND m.role IN ('user', 'assistant') AND m.content <> ''
  AND NOT s.is_project_main AND NOT s.is_project_channel
FOR KEY SHARE OF s, m
ON CONFLICT DO NOTHING;

-- name: ListChatHighlights :many
SELECT h.*, s.id AS session_id, s.title, s.agent_id, a.name AS agent_name, m.role, m.created_at AS message_time
FROM chat_highlight h JOIN chat_message m ON h.message_id = m.id
JOIN chat_session s ON s.id = m.chat_session_id JOIN agent a ON a.id = s.agent_id
WHERE h.user_id = @user_id AND s.creator_id = @user_id AND s.workspace_id = @workspace_id
  AND NOT s.is_project_main AND NOT s.is_project_channel AND m.message_kind = 'message'
  AND (sqlc.narg(session_id)::uuid IS NULL OR s.id = sqlc.narg(session_id))
ORDER BY h.created_at DESC, h.id DESC;

-- name: EditChatHighlight :execrows
UPDATE chat_highlight h SET note = @note, updated_at = now()
FROM chat_message m JOIN chat_session s ON s.id = m.chat_session_id
WHERE h.id = @id AND h.user_id = @user_id AND h.message_id = m.id
  AND s.id = @session_id AND s.workspace_id = @workspace_id AND s.creator_id = @user_id;

-- name: DeleteChatHighlight :execrows
DELETE FROM chat_highlight h USING chat_message m, chat_session s
WHERE h.id = @id AND h.user_id = @user_id AND h.message_id = m.id
  AND m.chat_session_id = s.id AND s.id = @session_id AND s.workspace_id = @workspace_id AND s.creator_id = @user_id;
