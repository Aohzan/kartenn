-- Expiry reminders: the thresholds each user wants, the reminders sent and
-- the daily runs.

-- The reminder settings of a user; without a row, every threshold is on.
CREATE TABLE notify_prefs (
    user_id INTEGER PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    -- A reminder 30, 7 and 1 days before the expiry of a card.
    expiry_30 BOOLEAN NOT NULL DEFAULT TRUE,
    expiry_7 BOOLEAN NOT NULL DEFAULT TRUE,
    expiry_1 BOOLEAN NOT NULL DEFAULT TRUE,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- A reminder sent to a user, or being sent: its unique key makes each one
-- go once, whatever the restarts and the instances.
CREATE TABLE notifications (
    id INTEGER PRIMARY KEY,
    user_id INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    card_id INTEGER NOT NULL REFERENCES cards (id) ON DELETE CASCADE,
    -- 'expiry': a card expires soon.
    kind TEXT NOT NULL CHECK (kind IN ('expiry')),
    -- The threshold, in days before the expiry: 30, 7 or 1.
    threshold INTEGER NOT NULL,
    -- The expiry date it reminds of: a card given a new date gets new
    -- reminders.
    expires_on DATE NOT NULL,
    -- When an instance claimed it to send it: a claim left undelivered
    -- for 15 minutes, by an instance that stopped, is taken again.
    claimed_at TIMESTAMP NOT NULL,
    -- When it reached a device, NULL until then.
    delivered_at TIMESTAMP,
    UNIQUE (card_id, user_id, kind, threshold, expires_on)
);

CREATE INDEX notifications_user_id ON notifications (user_id);

-- The days whose run of the reminders completed: a server started after
-- the hour of the run sends the day's reminders when it did not.
CREATE TABLE notify_runs (
    day DATE PRIMARY KEY,
    finished_at TIMESTAMP NOT NULL
);
