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

ALTER TABLE chat_room ADD COLUMN IF NOT EXISTS daily_limit integer NOT NULL DEFAULT 0 CHECK (daily_limit >= 0);
ALTER TABLE chat_users ADD COLUMN IF NOT EXISTS daily_limit integer CHECK (daily_limit >= 0);
ALTER TABLE chat_users ADD COLUMN IF NOT EXISTS daily_sent integer;

-- Initialize existing accounts once. Revoking a message must never replenish its sender's allowance.
WITH today AS (
    SELECT uid, count(*)::integer AS sent
    FROM chat_messages
    WHERE sent >= date_trunc('day', now(), 'Asia/Shanghai')
    GROUP BY uid
)
UPDATE chat_users u SET daily_sent = coalesce((SELECT sent FROM today WHERE uid = u.uid), 0)
WHERE daily_sent IS NULL;
ALTER TABLE chat_users ALTER COLUMN daily_sent SET DEFAULT 0, ALTER COLUMN daily_sent SET NOT NULL;
