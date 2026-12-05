PRAGMA journal_mode = WAL;

CREATE TABLE IF NOT EXISTS users (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    email TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    token_hash TEXT NOT NULL UNIQUE,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at INTEGER NOT NULL,
    created_at INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_sessions_user_id ON sessions(user_id);
CREATE INDEX IF NOT EXISTS idx_sessions_expires_at ON sessions(expires_at);

CREATE TABLE IF NOT EXISTS profiles (
    user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    handle TEXT NOT NULL UNIQUE CHECK (
        typeof(handle) = 'text' AND length(handle) BETWEEN 3 AND 10 AND instr(handle, char(0)) = 0 AND
        handle NOT GLOB '*[^A-Z0-9]*' AND handle GLOB '*[A-Z]*'
    ),
    nickname TEXT NOT NULL CHECK (nickname != ''),
    city TEXT NOT NULL CHECK (city IN ('北京', '上海', '深圳', '杭州', '香港')),
    gender TEXT NOT NULL CHECK (gender IN ('male', 'female')),
    avatar TEXT NOT NULL CHECK (avatar != ''),
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_profiles_created_at_user_id ON profiles(created_at DESC, user_id DESC);

CREATE TRIGGER IF NOT EXISTS profiles_handle_immutable
BEFORE UPDATE OF handle ON profiles
WHEN NEW.handle <> OLD.handle
BEGIN
    SELECT RAISE(ABORT, 'profile handle is immutable');
END;

CREATE TABLE IF NOT EXISTS seller_listings (
    user_id INTEGER PRIMARY KEY REFERENCES profiles(user_id) ON DELETE CASCADE,
    first_listed_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    bio TEXT NOT NULL DEFAULT '' CHECK (length(bio) <= 20),
    attachment_urls TEXT NOT NULL DEFAULT '[]' CHECK (json_type(attachment_urls) = 'array' AND json_array_length(attachment_urls) <= 10),
    trading_preferences TEXT NOT NULL DEFAULT '[]' CHECK (json_type(trading_preferences) = 'array'),
    expected_hourly_rate_cents INTEGER NOT NULL CHECK (expected_hourly_rate_cents BETWEEN 1 AND 100000000)
) STRICT;

CREATE TABLE IF NOT EXISTS listing_tags (
    user_id INTEGER NOT NULL REFERENCES seller_listings(user_id) ON DELETE CASCADE,
    position INTEGER NOT NULL CHECK (position BETWEEN 0 AND 19),
    tag TEXT NOT NULL CHECK (tag != ''),
    PRIMARY KEY (user_id, position),
    UNIQUE (user_id, tag)
);

CREATE TABLE IF NOT EXISTS calendar_availabilities (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    kind TEXT NOT NULL DEFAULT 'once' CHECK (kind IN ('once', 'weekly', 'offer_gap')),
    start_at INTEGER NOT NULL CHECK (start_at % 60 = 0),
    end_at INTEGER NOT NULL CHECK (end_at % 60 = 0),
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    CHECK (end_at - start_at BETWEEN 60 AND 31 * 86400),
    CHECK (kind = 'offer_gap' OR end_at - start_at >= 300)
) STRICT;

CREATE INDEX IF NOT EXISTS idx_calendar_availabilities_user_time
    ON calendar_availabilities(user_id, start_at, end_at);

CREATE TABLE IF NOT EXISTS calendar_date_overrides (
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    start_at INTEGER NOT NULL CHECK (start_at % 60 = 0),
    end_at INTEGER NOT NULL CHECK (end_at % 60 = 0 AND end_at > start_at),
    state TEXT NOT NULL CHECK (state IN ('available', 'unavailable')),
    PRIMARY KEY (user_id, start_at)
) STRICT;

CREATE TABLE IF NOT EXISTS bookings (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    buyer_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    seller_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    status TEXT NOT NULL CHECK (status IN ('pending', 'awaiting_payment', 'accepted', 'rejected', 'cancelled')),
    payment_due_at INTEGER,
    version INTEGER NOT NULL CHECK (version >= 1),
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    CHECK (buyer_id != seller_id),
    CHECK ((status = 'awaiting_payment') = (payment_due_at IS NOT NULL))
) STRICT;

CREATE INDEX IF NOT EXISTS idx_bookings_buyer_created
    ON bookings(buyer_id, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_bookings_seller_created
    ON bookings(seller_id, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_bookings_pending_seller
    ON bookings(seller_id) WHERE status = 'pending';

CREATE INDEX IF NOT EXISTS idx_bookings_payment_due
    ON bookings(payment_due_at) WHERE status = 'awaiting_payment';

CREATE TABLE IF NOT EXISTS booking_offers (
    booking_id INTEGER NOT NULL REFERENCES bookings(id) ON DELETE CASCADE,
    offer_no INTEGER NOT NULL CHECK (offer_no BETWEEN 1 AND 6),
    proposer_role TEXT NOT NULL CHECK (proposer_role IN ('buyer', 'seller')),
    proposer_no INTEGER NOT NULL CHECK (proposer_no BETWEEN 1 AND 3),
    start_at INTEGER NOT NULL CHECK (start_at % 60 = 0),
    end_at INTEGER NOT NULL CHECK (end_at % 60 = 0),
    price_cents INTEGER NOT NULL CHECK (price_cents BETWEEN 1 AND 100000000),
    title TEXT NOT NULL CHECK (title != ''),
    created_at INTEGER NOT NULL,
    PRIMARY KEY (booking_id, offer_no),
    UNIQUE (booking_id, proposer_role, proposer_no),
    CHECK (offer_no != 1 OR (proposer_role = 'buyer' AND proposer_no = 1)),
    CHECK (end_at - start_at BETWEEN 300 AND 86400)
) STRICT;

CREATE TRIGGER IF NOT EXISTS booking_offers_immutable
BEFORE UPDATE ON booking_offers
BEGIN
    SELECT RAISE(ABORT, 'booking offers are immutable');
END;

CREATE TRIGGER IF NOT EXISTS booking_offers_keep_history
BEFORE DELETE ON booking_offers
WHEN EXISTS (SELECT 1 FROM bookings WHERE id = OLD.booking_id)
BEGIN
    SELECT RAISE(ABORT, 'booking offers belong to the booking history');
END;

CREATE TABLE IF NOT EXISTS calendar_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    booking_id INTEGER NOT NULL REFERENCES bookings(id) ON DELETE CASCADE,
    title TEXT NOT NULL CHECK (title != ''),
    start_at INTEGER NOT NULL CHECK (start_at % 60 = 0),
    end_at INTEGER NOT NULL CHECK (end_at % 60 = 0),
    created_at INTEGER NOT NULL,
    UNIQUE (booking_id, user_id),
    CHECK (end_at - start_at BETWEEN 300 AND 86400)
) STRICT;

CREATE INDEX IF NOT EXISTS idx_calendar_events_user_time
    ON calendar_events(user_id, start_at, end_at);

CREATE TABLE IF NOT EXISTS buy_requests (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    buyer_id INTEGER REFERENCES users(id) ON DELETE CASCADE,
    guest_hash TEXT,
    target_user_id INTEGER REFERENCES profiles(user_id),
    title TEXT NOT NULL DEFAULT '',
    details TEXT NOT NULL DEFAULT '',
    counterparty_requirements TEXT NOT NULL DEFAULT '',
    expected_total_price_cents INTEGER CHECK (expected_total_price_cents > 0),
    duration_minutes INTEGER CHECK (duration_minutes > 0),
    meeting_mode TEXT NOT NULL DEFAULT '' CHECK (meeting_mode IN ('', 'online', 'offline')),
    location TEXT NOT NULL DEFAULT '',
    private_notes TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    published_at INTEGER,
    published_terms TEXT CHECK (json_type(published_terms) = 'object'),
    CHECK ((published_terms IS NULL) = (published_at IS NULL)),
    CHECK ((buyer_id IS NULL) != (guest_hash IS NULL)),
    CHECK (guest_hash IS NULL OR length(guest_hash) = 64),
    CHECK (meeting_mode = 'offline' OR location = ''),
    CHECK (published_at IS NULL OR (buyer_id IS NOT NULL AND buyer_id IS NOT target_user_id
        AND trim(title) != '' AND (meeting_mode != 'offline' OR trim(location) != '')))
) STRICT;

CREATE INDEX IF NOT EXISTS idx_buy_requests_buyer_created ON buy_requests(buyer_id, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_buy_requests_guest_created ON buy_requests(guest_hash, created_at DESC, id DESC)
    WHERE guest_hash IS NOT NULL;

CREATE TABLE IF NOT EXISTS buy_request_time_windows (
    buy_request_id INTEGER NOT NULL REFERENCES buy_requests(id) ON DELETE CASCADE,
    start_at INTEGER NOT NULL CHECK (start_at % 60 = 0),
    end_at INTEGER NOT NULL CHECK (end_at % 60 = 0 AND end_at > start_at),
    PRIMARY KEY (buy_request_id, start_at)
) STRICT;

CREATE TABLE IF NOT EXISTS conversations (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    scene TEXT NOT NULL,
    title TEXT NOT NULL CHECK (title != ''),
    created_at INTEGER NOT NULL,
    last_activity_at INTEGER NOT NULL
) STRICT;

CREATE INDEX IF NOT EXISTS idx_conversations_activity ON conversations(last_activity_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS conversation_participants (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    conversation_id INTEGER NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    position INTEGER NOT NULL CHECK (position IN (1, 2)),
    kind TEXT NOT NULL CHECK (kind IN ('user', 'guest', 'broker')),
    user_id INTEGER REFERENCES users(id),
    guest_hash TEXT,
    UNIQUE (conversation_id, position),
    UNIQUE (conversation_id, id),
    UNIQUE (conversation_id, user_id),
    CHECK ((kind = 'user') = (user_id IS NOT NULL)),
    CHECK ((kind = 'guest') = (guest_hash IS NOT NULL)),
    CHECK (guest_hash IS NULL OR length(guest_hash) = 64)
) STRICT;

CREATE INDEX IF NOT EXISTS idx_conversation_participants_user ON conversation_participants(user_id, conversation_id);
CREATE INDEX IF NOT EXISTS idx_conversation_participants_guest ON conversation_participants(guest_hash, conversation_id)
    WHERE guest_hash IS NOT NULL;

CREATE TABLE IF NOT EXISTS conversation_messages (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    conversation_id INTEGER NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    sender_participant_id INTEGER NOT NULL,
    client_message_id TEXT,
    client_action_id TEXT,
    action_request TEXT,
    text TEXT NOT NULL,
    cards TEXT NOT NULL CHECK (json_type(cards) = 'array'),
    state_update TEXT CHECK (state_update IS NULL OR json_type(state_update) = 'object'),
    reply_to_id INTEGER,
    created_at INTEGER NOT NULL,
    UNIQUE (conversation_id, id),
    UNIQUE (sender_participant_id, client_message_id),
    UNIQUE (sender_participant_id, client_action_id),
    UNIQUE (conversation_id, reply_to_id),
    FOREIGN KEY (conversation_id, sender_participant_id) REFERENCES conversation_participants(conversation_id, id),
    FOREIGN KEY (conversation_id, reply_to_id) REFERENCES conversation_messages(conversation_id, id),
    CHECK ((client_message_id IS NOT NULL) + (client_action_id IS NOT NULL) + (reply_to_id IS NOT NULL)
           = (text != '' OR json_array_length(cards) > 0)),
    CHECK ((client_action_id IS NULL) = (action_request IS NULL)),
    CHECK (text != '' OR json_array_length(cards) > 0 OR state_update IS NOT NULL)
) STRICT;

CREATE TABLE IF NOT EXISTS buy_request_conversations (
    conversation_id INTEGER PRIMARY KEY REFERENCES conversations(id) ON DELETE CASCADE,
    direct_edit_after_message_id INTEGER NOT NULL DEFAULT 0 CHECK (direct_edit_after_message_id >= 0),
    pricing TEXT CHECK (pricing IS NULL OR json_type(pricing) = 'object'),
    time_confirmed INTEGER NOT NULL DEFAULT 0 CHECK (time_confirmed IN (0, 1)),
    buy_request_id INTEGER NOT NULL UNIQUE REFERENCES buy_requests(id) ON DELETE CASCADE
) STRICT;

CREATE TABLE IF NOT EXISTS seller_profile_previews (
    conversation_id INTEGER PRIMARY KEY REFERENCES conversations(id) ON DELETE CASCADE,
    user_id INTEGER NOT NULL REFERENCES profiles(user_id) ON DELETE CASCADE,
    next_preview_id INTEGER NOT NULL DEFAULT -1 CHECK (next_preview_id < 0),
    changes TEXT CHECK (changes IS NULL OR json_type(changes) = 'object'),
    FOREIGN KEY (conversation_id, user_id) REFERENCES conversation_participants(conversation_id, user_id)
) STRICT;

CREATE TABLE IF NOT EXISTS seller_save_receipts (
    conversation_id INTEGER PRIMARY KEY,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    client_action_id TEXT NOT NULL,
    saved_at INTEGER NOT NULL,
    message TEXT NOT NULL CHECK (json_type(message) = 'object')
) STRICT;
