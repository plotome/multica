CREATE TABLE chat_highlight (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    message_id uuid NOT NULL,
    user_id uuid NOT NULL,
    start_offset integer NOT NULL CHECK (start_offset >= 0),
    quote text NOT NULL,
    prefix text NOT NULL,
    suffix text NOT NULL,
    note text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    quote_length integer GENERATED ALWAYS AS (length(quote)) STORED,
    UNIQUE (message_id, user_id, start_offset, quote_length)
);

-- All deletion paths, including account and workspace teardown, remove
-- the source message. Inserts take a key-share lock on that message.
CREATE FUNCTION remove_chat_highlights() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM chat_highlight WHERE message_id = OLD.id;
    RETURN OLD;
END;
$$;
CREATE TRIGGER remove_chat_highlights AFTER DELETE ON chat_message
FOR EACH ROW EXECUTE FUNCTION remove_chat_highlights();
