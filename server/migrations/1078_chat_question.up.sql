-- Keep decisions and their lifetime private to the original transcript.
ALTER TABLE chat_message ADD COLUMN IF NOT EXISTS question_card jsonb;
