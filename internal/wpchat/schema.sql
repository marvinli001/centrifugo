CREATE TABLE IF NOT EXISTS chat_users (
    uid text PRIMARY KEY,
    name text NOT NULL DEFAULT '',
    banned boolean NOT NULL DEFAULT false,
    blocked boolean NOT NULL DEFAULT false,
    muted_until timestamptz,
    last_sent timestamptz
);
CREATE TABLE IF NOT EXISTS chat_messages (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    uid text NOT NULL REFERENCES chat_users,
    name text NOT NULL,
    badge text NOT NULL,
    body text NOT NULL CHECK (char_length(body) BETWEEN 1 AND 500),
    sent timestamptz NOT NULL DEFAULT now(),
    reply bigint REFERENCES chat_messages ON DELETE SET NULL
);
CREATE INDEX IF NOT EXISTS chat_sent ON chat_messages(sent);
CREATE INDEX IF NOT EXISTS chat_replies ON chat_messages(reply);
CREATE TABLE IF NOT EXISTS chat_room (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    locked boolean NOT NULL DEFAULT false,
    pin bigint REFERENCES chat_messages ON DELETE SET NULL
);
INSERT INTO chat_room DEFAULT VALUES ON CONFLICT DO NOTHING;
CREATE TABLE IF NOT EXISTS chat_reports (
    message bigint REFERENCES chat_messages ON DELETE CASCADE,
    reporter text NOT NULL,
    PRIMARY KEY (message, reporter)
);
