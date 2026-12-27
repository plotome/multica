CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_chat_message_pending_questions
ON chat_message (chat_session_id, created_at DESC)
WHERE question_card->>'status' = 'open';
