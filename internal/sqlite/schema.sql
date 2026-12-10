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

CREATE TABLE IF NOT EXISTS media_files (
    id TEXT PRIMARY KEY,
    object_key TEXT NOT NULL UNIQUE,
    owner_id INTEGER REFERENCES users(id),
    draft_id INTEGER REFERENCES buy_requests(id) ON DELETE SET NULL,
    purpose TEXT NOT NULL CHECK (purpose IN ('avatar','portfolio','trade')),
    name TEXT NOT NULL,
    content_type TEXT NOT NULL,
    size_bytes INTEGER NOT NULL CHECK (size_bytes > 0),
    state TEXT NOT NULL CHECK (state IN ('pending','ready','deleting')),
    created_at INTEGER NOT NULL,
    CHECK (owner_id IS NULL OR draft_id IS NULL)
) STRICT;

CREATE INDEX IF NOT EXISTS idx_media_draft ON media_files(draft_id, created_at);
CREATE INDEX IF NOT EXISTS idx_media_cleanup ON media_files(state, created_at);

CREATE TABLE IF NOT EXISTS profiles (
    user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    handle TEXT NOT NULL UNIQUE CHECK (
        typeof(handle) = 'text' AND length(handle) BETWEEN 3 AND 10 AND instr(handle, char(0)) = 0 AND
        handle NOT GLOB '*[^A-Z0-9]*' AND handle GLOB '*[A-Z]*'
    ),
    nickname TEXT NOT NULL CHECK (nickname != ''),
    city TEXT NOT NULL CHECK (city IN ('北京', '上海', '深圳', '杭州', '香港')),
    gender TEXT NOT NULL CHECK (gender IN ('male', 'female')),
    avatar_file_id TEXT REFERENCES media_files(id),
    avatar TEXT GENERATED ALWAYS AS ('/api/files/' || coalesce(avatar_file_id, 'default-avatar')) VIRTUAL,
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
    attachments TEXT NOT NULL DEFAULT '[]' CHECK (json_type(attachments) = 'array' AND json_array_length(attachments) <= 10),
    trading_preferences TEXT NOT NULL DEFAULT '[]' CHECK (json_type(trading_preferences) = 'array'),
    expected_hourly_rate_cents INTEGER NOT NULL CHECK (expected_hourly_rate_cents >= 100 AND expected_hourly_rate_cents % 100 = 0),
    card_revision INTEGER NOT NULL DEFAULT 1,
    valuation_revision INTEGER NOT NULL DEFAULT 0,
    look_score INTEGER NOT NULL DEFAULT 0 CHECK (look_score BETWEEN 0 AND 30),
    clear_score INTEGER NOT NULL DEFAULT 0 CHECK (clear_score BETWEEN 0 AND 18),
    lane TEXT NOT NULL DEFAULT '其他' CHECK (lane IN ('金融','科技','学术','艺术','体育','其他')),
    suggested_hourly_rate_cents INTEGER CHECK (suggested_hourly_rate_cents >= 0),
    valuation_explanation TEXT,
    valuation_tag_suggestions TEXT NOT NULL DEFAULT '[]' CHECK (json_type(valuation_tag_suggestions)='array'),
    CHECK ((suggested_hourly_rate_cents IS NULL) = (valuation_explanation IS NULL))
) STRICT;

CREATE TABLE IF NOT EXISTS profile_commands (
    user_id INTEGER NOT NULL REFERENCES seller_listings(user_id) ON DELETE CASCADE,
    client_command_id TEXT NOT NULL,
    request_hash TEXT NOT NULL,
    receipt TEXT NOT NULL DEFAULT '{}',
    undo_data TEXT,
    undone INTEGER NOT NULL DEFAULT 0 CHECK (undone IN (0,1)),
    PRIMARY KEY(user_id, client_command_id)
) STRICT;
CREATE UNIQUE INDEX IF NOT EXISTS idx_profile_command_undo ON profile_commands(user_id) WHERE undo_data IS NOT NULL;

CREATE TABLE IF NOT EXISTS listing_tags (
    user_id INTEGER NOT NULL REFERENCES seller_listings(user_id) ON DELETE CASCADE,
    position INTEGER NOT NULL CHECK (position BETWEEN 0 AND 19),
    tag TEXT NOT NULL CHECK (tag != ''),
    PRIMARY KEY (user_id, position),
    UNIQUE (user_id, tag)
);

CREATE TABLE IF NOT EXISTS discovery_fits (
    viewer_id INTEGER NOT NULL REFERENCES seller_listings(user_id) ON DELETE CASCADE,
    seller_id INTEGER NOT NULL REFERENCES seller_listings(user_id) ON DELETE CASCADE,
    viewer_revision INTEGER NOT NULL DEFAULT 0,
    seller_revision INTEGER NOT NULL DEFAULT 0,
    fit INTEGER NOT NULL DEFAULT 0 CHECK (fit BETWEEN 0 AND 4 OR fit BETWEEN 16 AND 32),
    PRIMARY KEY (viewer_id, seller_id),
    CHECK (viewer_id <> seller_id)
) STRICT;
CREATE INDEX IF NOT EXISTS idx_discovery_fits_seller ON discovery_fits(seller_id);

CREATE TABLE IF NOT EXISTS discovery_jobs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    kind TEXT NOT NULL CHECK (kind IN ('card','fit','valuation')),
    seller_id INTEGER NOT NULL REFERENCES seller_listings(user_id) ON DELETE CASCADE,
    seller_revision INTEGER NOT NULL,
    viewer_id INTEGER REFERENCES seller_listings(user_id) ON DELETE CASCADE,
    viewer_revision INTEGER NOT NULL DEFAULT 0,
    valuation_tags TEXT,
    valuation_city TEXT,
    claim TEXT,
    ready_at INTEGER NOT NULL DEFAULT 0,
    failed INTEGER NOT NULL DEFAULT 0 CHECK (failed IN (0,1)),
    CHECK ((kind = 'fit') = (viewer_id IS NOT NULL)),
    CHECK ((kind = 'valuation') = (valuation_tags IS NOT NULL))
) STRICT;
CREATE UNIQUE INDEX IF NOT EXISTS idx_discovery_job_version
ON discovery_jobs(kind, seller_id, ifnull(viewer_id, 0), seller_revision, viewer_revision);
CREATE INDEX IF NOT EXISTS idx_discovery_ready ON discovery_jobs(ready_at, id) WHERE failed=0;

CREATE TABLE IF NOT EXISTS discovery_snapshots (
    token TEXT PRIMARY KEY,
    viewer_id INTEGER NOT NULL,
    criteria TEXT NOT NULL,
    seller_ids TEXT NOT NULL,
    expires_at INTEGER NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS idx_discovery_snapshot_expiry ON discovery_snapshots(expires_at);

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

CREATE TABLE IF NOT EXISTS buy_requests (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    buyer_id INTEGER REFERENCES users(id) ON DELETE CASCADE,
    guest_hash TEXT,
    target_user_id INTEGER REFERENCES seller_listings(user_id),
    title TEXT NOT NULL DEFAULT '',
    details TEXT NOT NULL DEFAULT '',
    counterparty_requirements TEXT NOT NULL DEFAULT '',
    expected_total_price_cents INTEGER CHECK (expected_total_price_cents > 0),
    duration_minutes INTEGER CHECK (duration_minutes >= 5),
    meeting_mode TEXT NOT NULL DEFAULT '' CHECK (meeting_mode IN ('', 'online', 'offline')),
    location TEXT NOT NULL DEFAULT '',
    private_notes TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    hourly_rate_cents INTEGER CHECK (hourly_rate_cents >= 100 AND hourly_rate_cents % 100 = 0),
    attachments TEXT NOT NULL DEFAULT '[]' CHECK (json_type(attachments) = 'array' AND json_array_length(attachments) <= 9),
    CHECK ((buyer_id IS NULL) != (guest_hash IS NULL)),
    CHECK (guest_hash IS NULL OR length(guest_hash) = 64),
    CHECK (meeting_mode = 'offline' OR location = '')
) STRICT;

CREATE INDEX IF NOT EXISTS idx_buy_requests_buyer_created ON buy_requests(buyer_id, created_at DESC, id DESC);
CREATE TRIGGER IF NOT EXISTS claim_draft_files AFTER UPDATE OF buyer_id ON buy_requests
WHEN OLD.buyer_id IS NULL AND NEW.buyer_id IS NOT NULL
BEGIN
    UPDATE media_files SET owner_id=NEW.buyer_id,draft_id=NULL WHERE draft_id=NEW.id;
END;

CREATE INDEX IF NOT EXISTS idx_buy_requests_guest_created ON buy_requests(guest_hash, created_at DESC, id DESC)
    WHERE guest_hash IS NOT NULL;

CREATE TABLE IF NOT EXISTS buy_request_time_windows (
    buy_request_id INTEGER NOT NULL REFERENCES buy_requests(id) ON DELETE CASCADE,
    start_at INTEGER NOT NULL CHECK (start_at % 60 = 0),
    end_at INTEGER NOT NULL CHECK (end_at % 60 = 0 AND end_at > start_at),
    PRIMARY KEY (buy_request_id, start_at)
) STRICT;

CREATE TABLE IF NOT EXISTS buy_request_publications (
    buy_request_id INTEGER PRIMARY KEY REFERENCES buy_requests(id) ON DELETE RESTRICT,
    published_at INTEGER NOT NULL,
    matching_closed_at INTEGER,
    matching_close_reason TEXT CHECK (matching_close_reason IN ('stopped','target_matched','no_match','cancelled','a2a_failed','deadline')),
    ended_at INTEGER,
    end_stage TEXT CHECK (end_stage IN ('published','matching','negotiating','booked')),
    end_reason TEXT CHECK (end_reason IN ('no_match','no_deal','a2a_failed','buyer_cancelled','seller_cancelled','payment_expired','negotiation_expired')),
    feedback_blocker TEXT,
    feedback_suggestion TEXT,
    order_dialogue TEXT NOT NULL DEFAULT '[]' CHECK (json_type(order_dialogue) = 'array'),
    pricing_basis TEXT NOT NULL DEFAULT '[]' CHECK (json_type(pricing_basis) = 'array'),
    rate_source TEXT NOT NULL DEFAULT '',
    pricing_confirmed INTEGER NOT NULL DEFAULT 0 CHECK (pricing_confirmed IN (0,1)),
    time_confirmed INTEGER NOT NULL DEFAULT 0 CHECK (time_confirmed IN (0,1)),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
    updated_at INTEGER NOT NULL,
    CHECK ((matching_closed_at IS NULL) = (matching_close_reason IS NULL)),
    CHECK (ended_at IS NULL OR matching_closed_at IS NOT NULL),
    CHECK ((ended_at IS NULL) = (end_stage IS NULL) AND (ended_at IS NULL) = (end_reason IS NULL))
) STRICT;

CREATE INDEX IF NOT EXISTS idx_publications_updated ON buy_request_publications(updated_at DESC, buy_request_id DESC);

CREATE TABLE IF NOT EXISTS a2a_jobs (
    buy_request_id INTEGER NOT NULL REFERENCES buy_request_publications(buy_request_id),
    seller_id INTEGER NOT NULL REFERENCES users(id),
    scan_id INTEGER REFERENCES matching_scans(id),
    claim TEXT,
    lease_until INTEGER NOT NULL DEFAULT 0,
    attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    PRIMARY KEY (buy_request_id, seller_id)
) STRICT;

CREATE INDEX IF NOT EXISTS idx_a2a_jobs_ready ON a2a_jobs(lease_until, buy_request_id);

CREATE INDEX IF NOT EXISTS idx_a2a_jobs_scan ON a2a_jobs(scan_id) WHERE scan_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS matching_scans (
    id INTEGER PRIMARY KEY,
    buy_request_id INTEGER NOT NULL REFERENCES buy_request_publications(buy_request_id),
    seller_id INTEGER REFERENCES seller_listings(user_id) ON DELETE CASCADE,
    round TEXT NOT NULL CHECK (round IN ('initial','followup','final','reverse')),
    due_at INTEGER NOT NULL,
    started_at INTEGER,
    release_limit INTEGER CHECK (release_limit BETWEEN 0 AND 5),
    released INTEGER NOT NULL DEFAULT 0 CHECK (released BETWEEN 0 AND release_limit),
    state TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending','done','failed','expired')),
    claim TEXT,
    lease_until INTEGER NOT NULL DEFAULT 0,
    CHECK ((round='reverse') = (seller_id IS NOT NULL))
) STRICT;

CREATE INDEX IF NOT EXISTS idx_matching_request_round ON matching_scans(buy_request_id,round);
CREATE UNIQUE INDEX IF NOT EXISTS idx_matching_forward ON matching_scans(buy_request_id,due_at) WHERE seller_id IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_matching_reverse ON matching_scans(buy_request_id,seller_id) WHERE seller_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_matching_ready ON matching_scans(due_at,lease_until) WHERE state='pending';

CREATE TABLE IF NOT EXISTS matching_candidates (
    buy_request_id INTEGER NOT NULL REFERENCES buy_request_publications(buy_request_id),
    seller_id INTEGER NOT NULL REFERENCES users(id),
    state TEXT NOT NULL CHECK (state IN ('no_slots','blocked','failed','passed','negotiating','booked','declined','price','lost_slots','a2a_failed','full')),
    what TEXT NOT NULL DEFAULT '',
    why TEXT NOT NULL DEFAULT '',
    public_excerpts TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(public_excerpts) AND json_type(public_excerpts) = 'array'),
    material_hash TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (buy_request_id,seller_id)
) STRICT;

CREATE TRIGGER IF NOT EXISTS queue_publication AFTER INSERT ON buy_request_publications
BEGIN
    UPDATE buy_request_publications SET order_dialogue=(
        SELECT json_group_array(json_object('role',p.kind,'text',m.text) ORDER BY m.id)
        FROM buy_request_conversations c JOIN conversation_messages m ON m.conversation_id=c.conversation_id
        JOIN conversation_participants p ON p.id=m.sender_participant_id
        WHERE c.buy_request_id=NEW.buy_request_id AND m.client_action_id IS NULL AND m.text!=''
    ) WHERE buy_request_id=NEW.buy_request_id;
    INSERT INTO a2a_jobs(buy_request_id,seller_id)
        SELECT id,target_user_id FROM buy_requests WHERE id=NEW.buy_request_id AND target_user_id IS NOT NULL;
END;

CREATE TRIGGER IF NOT EXISTS schedule_open_publication AFTER INSERT ON buy_request_publications
WHEN (SELECT target_user_id FROM buy_requests WHERE id=NEW.buy_request_id) IS NULL
BEGIN
    INSERT INTO matching_scans(buy_request_id,round,due_at) VALUES(NEW.buy_request_id,'initial',NEW.published_at);
    INSERT INTO matching_scans(buy_request_id,round,due_at)
        SELECT NEW.buy_request_id,'final',min(NEW.published_at+172800,max(start_at)-86400)
        FROM buy_request_time_windows WHERE buy_request_id=NEW.buy_request_id
        HAVING max(start_at)-86400>NEW.published_at;
    INSERT INTO matching_scans(buy_request_id,round,due_at)
        SELECT NEW.buy_request_id,'followup',NEW.published_at+86400 FROM matching_scans
        WHERE buy_request_id=NEW.buy_request_id AND round='final' AND due_at>NEW.published_at+86400;
END;

CREATE TRIGGER IF NOT EXISTS retire_broker_jobs AFTER UPDATE OF matching_closed_at ON buy_request_publications
WHEN NEW.matching_closed_at IS NOT NULL
BEGIN
    DELETE FROM a2a_jobs WHERE buy_request_id=NEW.buy_request_id;
    UPDATE matching_scans SET state='expired',claim=NULL,lease_until=0 WHERE buy_request_id=NEW.buy_request_id AND state='pending';
END;

CREATE TRIGGER IF NOT EXISTS publication_requires_contract
BEFORE INSERT ON buy_request_publications
WHEN NOT EXISTS (
    SELECT 1 FROM buy_requests r WHERE r.id = NEW.buy_request_id AND r.buyer_id IS NOT NULL
        AND r.buyer_id IS NOT r.target_user_id AND trim(r.title) != '' AND trim(r.details) != ''
        AND r.meeting_mode IN ('online','offline') AND (r.meeting_mode != 'offline' OR trim(r.location) != '')
        AND r.expected_total_price_cents IS NOT NULL
        AND ((r.target_user_id IS NULL AND r.duration_minutes IS NULL AND r.hourly_rate_cents IS NULL)
            OR (r.duration_minutes IS NOT NULL AND r.hourly_rate_cents IS NOT NULL
                AND r.expected_total_price_cents = r.duration_minutes * (r.hourly_rate_cents / 60) + (r.duration_minutes / 60) * (r.hourly_rate_cents % 60) + ((r.duration_minutes % 60) * (r.hourly_rate_cents % 60) + 30) / 60))
        AND (r.target_user_id IS NULL OR (SELECT count(*) FROM buy_request_time_windows WHERE buy_request_id = r.id) = 1)
        AND EXISTS (SELECT 1 FROM buy_request_time_windows WHERE buy_request_id=r.id AND end_at>NEW.published_at)
)
BEGIN
    SELECT RAISE(ABORT, 'publication requires a complete contract');
END;

CREATE TRIGGER IF NOT EXISTS publication_permanent BEFORE DELETE ON buy_request_publications
BEGIN
    SELECT RAISE(ABORT, 'published contracts are permanent');
END;

CREATE TRIGGER IF NOT EXISTS publication_terms_immutable
BEFORE UPDATE OF buy_request_id, published_at, pricing_basis, rate_source, pricing_confirmed, time_confirmed ON buy_request_publications
BEGIN
    SELECT RAISE(ABORT, 'publication terms are immutable');
END;

CREATE TRIGGER IF NOT EXISTS published_contract_immutable
BEFORE UPDATE OF buyer_id, guest_hash, target_user_id, title, details, counterparty_requirements, expected_total_price_cents,
    duration_minutes, hourly_rate_cents, meeting_mode, location, private_notes, attachments ON buy_requests
WHEN EXISTS (SELECT 1 FROM buy_request_publications WHERE buy_request_id = OLD.id)
BEGIN
    SELECT RAISE(ABORT, 'published contract is immutable');
END;

CREATE TRIGGER IF NOT EXISTS published_windows_no_insert
BEFORE INSERT ON buy_request_time_windows
WHEN EXISTS (SELECT 1 FROM buy_request_publications WHERE buy_request_id = NEW.buy_request_id)
BEGIN
    SELECT RAISE(ABORT, 'published time windows are immutable');
END;

CREATE TRIGGER IF NOT EXISTS published_windows_no_update
BEFORE UPDATE ON buy_request_time_windows
WHEN EXISTS (SELECT 1 FROM buy_request_publications WHERE buy_request_id IN (OLD.buy_request_id, NEW.buy_request_id))
BEGIN
    SELECT RAISE(ABORT, 'published time windows are immutable');
END;

CREATE TRIGGER IF NOT EXISTS published_windows_no_delete
BEFORE DELETE ON buy_request_time_windows
WHEN EXISTS (SELECT 1 FROM buy_request_publications WHERE buy_request_id = OLD.buy_request_id)
BEGIN
    SELECT RAISE(ABORT, 'published time windows are immutable');
END;

CREATE TABLE IF NOT EXISTS bookings (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    buy_request_id INTEGER NOT NULL REFERENCES buy_request_publications(buy_request_id) ON DELETE RESTRICT,
    original_seller_rate INTEGER,
    original_seller_preferences TEXT NOT NULL DEFAULT '[]' CHECK (json_type(original_seller_preferences)='array'),
    seller_id INTEGER NOT NULL REFERENCES users(id),
    state TEXT NOT NULL CHECK (state IN ('negotiating','awaiting_payment','paid','cancelled','disputed','completed','settled')),
    revision INTEGER NOT NULL CHECK (revision >= 1),
    final_version_no INTEGER,
    next_deadline_at INTEGER,
    paid_at INTEGER,
    ended_at INTEGER,
    cancelled_by TEXT CHECK (cancelled_by IN ('buyer','seller','system')),
    cancel_reason TEXT,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    FOREIGN KEY (id, final_version_no) REFERENCES booking_contract_versions(booking_id, version_no),
    CHECK ((state IN ('negotiating','awaiting_payment','paid','disputed')) = (next_deadline_at IS NOT NULL)),
    CHECK (paid_at IS NULL OR final_version_no IS NOT NULL),
    CHECK (state != 'awaiting_payment' OR final_version_no IS NOT NULL),
    CHECK (state NOT IN ('paid','disputed','completed','settled') OR paid_at IS NOT NULL),
    CHECK ((state IN ('completed','settled','cancelled')) = (ended_at IS NOT NULL)),
    CHECK ((state = 'cancelled') = (cancelled_by IS NOT NULL AND cancel_reason IS NOT NULL))
) STRICT;

CREATE INDEX IF NOT EXISTS idx_bookings_request ON bookings(buy_request_id, updated_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_bookings_seller ON bookings(seller_id, updated_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_bookings_deadline ON bookings(next_deadline_at) WHERE next_deadline_at IS NOT NULL;

CREATE TRIGGER IF NOT EXISTS match_new_listing AFTER INSERT ON seller_listings
BEGIN
    INSERT INTO matching_scans(buy_request_id,seller_id,round,due_at)
    SELECT p.buy_request_id,NEW.user_id,'reverse',NEW.first_listed_at/1000000 FROM buy_request_publications p
    JOIN buy_requests r ON r.id=p.buy_request_id
    WHERE r.target_user_id IS NULL AND r.buyer_id!=NEW.user_id AND p.matching_closed_at IS NULL
        AND NEW.first_listed_at/1000000>=p.published_at AND EXISTS (
            SELECT 1 FROM matching_scans f WHERE f.buy_request_id=r.id AND f.round='final' AND f.due_at>NEW.first_listed_at/1000000)
        AND EXISTS (SELECT 1 FROM buy_request_time_windows w WHERE w.buy_request_id=r.id AND w.start_at>=NEW.first_listed_at/60000000*60+86400)
        AND NOT EXISTS (SELECT 1 FROM matching_candidates c WHERE c.buy_request_id=r.id AND c.seller_id=NEW.user_id
            AND c.state NOT IN ('no_slots','passed','failed'))
        AND (SELECT count(*) FROM bookings b WHERE b.buy_request_id=r.id AND b.state!='cancelled'
            AND (b.state NOT IN ('negotiating','awaiting_payment') OR b.next_deadline_at IS NULL OR b.next_deadline_at>NEW.first_listed_at))<3;
END;

CREATE VIEW IF NOT EXISTS broker_job_capacity AS
SELECT j.buy_request_id,j.seller_id,j.attempts,
    CASE WHEN s.round='initial' THEN 5 ELSE 3 END AS slot_limit,
    s.released>=s.release_limit AS round_full
FROM a2a_jobs j JOIN matching_scans s ON s.id=j.scan_id;

CREATE VIEW IF NOT EXISTS full_broker_jobs AS
SELECT j.buy_request_id,j.seller_id,j.attempts FROM broker_job_capacity j
WHERE j.round_full OR (SELECT count(*) FROM bookings b WHERE b.buy_request_id=j.buy_request_id AND b.state!='cancelled')>=j.slot_limit;

CREATE TRIGGER IF NOT EXISTS booking_requires_matching
BEFORE INSERT ON bookings
WHEN NOT EXISTS (
    SELECT 1 FROM buy_request_publications p JOIN buy_requests r ON r.id = p.buy_request_id
    WHERE r.id = NEW.buy_request_id AND r.buyer_id != NEW.seller_id
        AND (r.target_user_id IS NULL OR r.target_user_id = NEW.seller_id)
        AND p.ended_at IS NULL AND p.matching_closed_at IS NULL AND NEW.created_at >= p.published_at*1000000
        AND (SELECT count(*) FROM bookings b WHERE b.buy_request_id=r.id AND b.state!='cancelled') <
            coalesce((SELECT slot_limit FROM broker_job_capacity WHERE buy_request_id=r.id AND seller_id=NEW.seller_id),3)
        AND NOT EXISTS (SELECT 1 FROM full_broker_jobs WHERE buy_request_id=r.id AND seller_id=NEW.seller_id)
)
BEGIN
    SELECT RAISE(ABORT, 'booking source not available');
END;

CREATE TRIGGER IF NOT EXISTS booking_paid_contract_immutable
BEFORE UPDATE OF paid_at,final_version_no ON bookings
WHEN (OLD.paid_at IS NOT NULL AND OLD.paid_at IS NOT NEW.paid_at)
    OR (OLD.final_version_no IS NOT NULL AND OLD.final_version_no IS NOT NEW.final_version_no)
BEGIN
    SELECT RAISE(ABORT, 'final contract and payment are permanent');
END;

CREATE TRIGGER IF NOT EXISTS booking_source_immutable
BEFORE UPDATE OF buy_request_id, seller_id, original_seller_rate, original_seller_preferences ON bookings
BEGIN
    SELECT RAISE(ABORT, 'booking participants are immutable');
END;

CREATE TABLE IF NOT EXISTS booking_broker_messages (
    booking_id INTEGER NOT NULL REFERENCES bookings(id) ON DELETE CASCADE,
    round_no INTEGER NOT NULL CHECK (round_no > 0),
    side TEXT NOT NULL CHECK (side IN ('buyer','seller')),
    said_at INTEGER NOT NULL,
    summary TEXT NOT NULL CHECK (trim(summary) != ''),
    message TEXT NOT NULL CHECK (trim(message) != ''),
    PRIMARY KEY(booking_id,round_no,side)
) STRICT;

CREATE TABLE IF NOT EXISTS booking_contract_versions (
    booking_id INTEGER NOT NULL REFERENCES bookings(id) ON DELETE CASCADE,
    version_no INTEGER NOT NULL CHECK (version_no >= 1),
    proposed_by TEXT NOT NULL CHECK (proposed_by IN ('buyer','seller','broker')),
    start_at INTEGER NOT NULL CHECK (start_at % 60 = 0),
    end_at INTEGER NOT NULL CHECK (end_at % 60 = 0),
    total_price_cents INTEGER NOT NULL CHECK (total_price_cents BETWEEN 1 AND 100000000),
    hourly_rate_cents INTEGER NOT NULL CHECK (hourly_rate_cents >= 100 AND hourly_rate_cents % 100 = 0),
    title TEXT NOT NULL CHECK (trim(title) != ''),
    details TEXT NOT NULL CHECK (trim(details) != ''),
    meeting_mode TEXT NOT NULL CHECK (meeting_mode IN ('online','offline')),
    location TEXT NOT NULL DEFAULT '',
    attachments TEXT NOT NULL DEFAULT '[]' CHECK (json_type(attachments) = 'array' AND json_array_length(attachments) <= 9),
    created_at INTEGER NOT NULL,
    PRIMARY KEY (booking_id, version_no),
    CHECK ((version_no = 1) = (proposed_by = 'broker')),
    CHECK (end_at - start_at BETWEEN 300 AND 86400),
    CHECK (total_price_cents = (hourly_rate_cents * ((end_at - start_at) / 60) + 30) / 60),
    CHECK ((meeting_mode = 'offline') = (trim(location) != ''))
) STRICT;

CREATE TRIGGER IF NOT EXISTS booking_version_sequence BEFORE INSERT ON booking_contract_versions
WHEN NOT EXISTS (SELECT 1 FROM bookings WHERE id=NEW.booking_id AND state='negotiating' AND final_version_no IS NULL)
    OR NEW.version_no != (SELECT coalesce(max(version_no), 0) + 1 FROM booking_contract_versions WHERE booking_id = NEW.booking_id)
    OR (SELECT count(*) FROM booking_contract_versions WHERE booking_id = NEW.booking_id AND proposed_by = NEW.proposed_by) >= 3
BEGIN
    SELECT RAISE(ABORT, 'invalid contract revision sequence or proposal limit');
END;

CREATE TRIGGER IF NOT EXISTS booking_versions_immutable BEFORE UPDATE ON booking_contract_versions
BEGIN
    SELECT RAISE(ABORT, 'contract versions are immutable');
END;

CREATE TRIGGER IF NOT EXISTS booking_versions_keep_history BEFORE DELETE ON booking_contract_versions
WHEN EXISTS (SELECT 1 FROM bookings WHERE id = OLD.booking_id)
BEGIN
    SELECT RAISE(ABORT, 'contract versions belong to the booking history');
END;

CREATE TABLE IF NOT EXISTS booking_contract_acceptances (
    booking_id INTEGER NOT NULL,
    version_no INTEGER NOT NULL,
    role TEXT NOT NULL CHECK (role IN ('buyer','seller')),
    accepted_at INTEGER NOT NULL,
    PRIMARY KEY (booking_id, version_no, role),
    FOREIGN KEY (booking_id, version_no) REFERENCES booking_contract_versions(booking_id, version_no) ON DELETE CASCADE
) STRICT;

CREATE TRIGGER IF NOT EXISTS booking_final_requires_signatures BEFORE UPDATE OF final_version_no ON bookings
WHEN NEW.final_version_no IS NOT NULL AND OLD.final_version_no IS NULL AND (
    NEW.final_version_no != (SELECT max(version_no) FROM booking_contract_versions WHERE booking_id = NEW.id)
    OR (SELECT count(*) FROM booking_contract_acceptances WHERE booking_id = NEW.id AND version_no = NEW.final_version_no) != 2
)
BEGIN
    SELECT RAISE(ABORT, 'both parties must accept the current contract');
END;

CREATE TRIGGER IF NOT EXISTS acceptance_immutable BEFORE UPDATE ON booking_contract_acceptances
BEGIN
    SELECT RAISE(ABORT, 'contract signatures are immutable');
END;

CREATE TRIGGER IF NOT EXISTS acceptance_keep_history BEFORE DELETE ON booking_contract_acceptances
WHEN EXISTS (SELECT 1 FROM booking_contract_versions WHERE booking_id=OLD.booking_id AND version_no=OLD.version_no)
BEGIN
    SELECT RAISE(ABORT, 'contract signatures belong to the revision history');
END;

CREATE TRIGGER IF NOT EXISTS booking_created_publication AFTER INSERT ON bookings
BEGIN
    UPDATE matching_scans SET released=released+1 WHERE id=(
        SELECT scan_id FROM a2a_jobs WHERE buy_request_id=NEW.buy_request_id AND seller_id=NEW.seller_id);
    UPDATE matching_candidates SET state='booked' WHERE buy_request_id=NEW.buy_request_id AND seller_id=NEW.seller_id;
    DELETE FROM a2a_jobs WHERE buy_request_id=NEW.buy_request_id AND seller_id=NEW.seller_id;
    UPDATE matching_candidates SET state=CASE WHEN (SELECT attempts FROM full_broker_jobs j
        WHERE j.buy_request_id=matching_candidates.buy_request_id AND j.seller_id=matching_candidates.seller_id)=0 THEN 'passed' ELSE 'full' END
        WHERE buy_request_id=NEW.buy_request_id AND seller_id IN (SELECT seller_id FROM full_broker_jobs WHERE buy_request_id=NEW.buy_request_id);
    DELETE FROM a2a_jobs WHERE buy_request_id=NEW.buy_request_id AND seller_id IN (
        SELECT seller_id FROM full_broker_jobs WHERE buy_request_id=NEW.buy_request_id);
    UPDATE buy_request_publications SET revision = revision + 1, updated_at = max(updated_at, NEW.created_at/1000000),
        matching_closed_at = CASE WHEN (SELECT target_user_id FROM buy_requests WHERE id = NEW.buy_request_id) IS NOT NULL THEN NEW.created_at/1000000 ELSE matching_closed_at END,
        matching_close_reason = CASE WHEN (SELECT target_user_id FROM buy_requests WHERE id = NEW.buy_request_id) IS NOT NULL THEN 'target_matched' ELSE matching_close_reason END
    WHERE buy_request_id = NEW.buy_request_id;
END;

CREATE TRIGGER IF NOT EXISTS booking_changed_publication AFTER UPDATE OF revision ON bookings
BEGIN
    UPDATE buy_request_publications SET revision = revision + 1, updated_at = max(updated_at, NEW.updated_at/1000000)
    WHERE buy_request_id = NEW.buy_request_id;
END;

CREATE TABLE IF NOT EXISTS booking_dispute_proposals (
    booking_id INTEGER NOT NULL REFERENCES bookings(id),
    round_no INTEGER NOT NULL CHECK (round_no IN (1,2)),
    reason TEXT,
    buyer_refund_cents INTEGER NOT NULL CHECK (buyer_refund_cents >= 0),
    proposed_at INTEGER NOT NULL,
    PRIMARY KEY (booking_id, round_no),
    CHECK ((round_no = 1 AND reason IS NOT NULL AND trim(reason) != '') OR (round_no = 2 AND reason IS NULL))
) STRICT;

CREATE TRIGGER IF NOT EXISTS booking_dispute_sequence BEFORE INSERT ON booking_dispute_proposals
WHEN NOT EXISTS (
    SELECT 1 FROM bookings b JOIN booking_contract_versions v ON v.booking_id=b.id AND v.version_no=b.final_version_no
    WHERE b.id=NEW.booking_id AND b.paid_at IS NOT NULL AND NEW.buyer_refund_cents <= v.total_price_cents
        AND NEW.proposed_at >= v.start_at*1000000 AND NEW.proposed_at < b.next_deadline_at
        AND ((NEW.round_no=1 AND b.state='paid') OR (NEW.round_no=2 AND b.state='disputed'
            AND EXISTS (SELECT 1 FROM booking_dispute_proposals p WHERE p.booking_id=b.id AND p.round_no=1 AND p.proposed_at<=NEW.proposed_at)))
)
BEGIN
    SELECT RAISE(ABORT, 'invalid dispute proposal');
END;

CREATE TABLE IF NOT EXISTS booking_settlements (
    booking_id INTEGER PRIMARY KEY REFERENCES bookings(id),
    basis TEXT NOT NULL CHECK (basis IN ('buyer_confirmed','auto_release','cancel_refund','proposal_accepted','response_timeout','equal_split')),
    proposal_round_no INTEGER,
    buyer_refund_cents INTEGER NOT NULL CHECK (buyer_refund_cents >= 0),
    FOREIGN KEY (booking_id,proposal_round_no) REFERENCES booking_dispute_proposals(booking_id,round_no),
    CHECK ((basis IN ('proposal_accepted','response_timeout','equal_split')) = (proposal_round_no IS NOT NULL)),
    CHECK (basis != 'equal_split' OR proposal_round_no=2)
) STRICT;

CREATE TRIGGER IF NOT EXISTS booking_settlement_amount BEFORE INSERT ON booking_settlements
WHEN NOT EXISTS (
    SELECT 1 FROM bookings b JOIN booking_contract_versions v ON v.booking_id=b.id AND v.version_no=b.final_version_no
    WHERE b.id=NEW.booking_id AND b.paid_at IS NOT NULL AND
      ((NEW.basis IN ('buyer_confirmed','auto_release') AND b.state='paid' AND NEW.buyer_refund_cents=0)
       OR (NEW.basis='cancel_refund' AND b.state IN ('paid','disputed') AND NEW.buyer_refund_cents=v.total_price_cents)
       OR (b.state='disputed' AND NEW.proposal_round_no=(SELECT max(round_no) FROM booking_dispute_proposals WHERE booking_id=b.id)
           AND NEW.buyer_refund_cents=CASE WHEN NEW.basis='equal_split' THEN (v.total_price_cents+1)/2
                 ELSE (SELECT buyer_refund_cents FROM booking_dispute_proposals WHERE booking_id=b.id AND round_no=NEW.proposal_round_no) END))
)
BEGIN
    SELECT RAISE(ABORT, 'invalid booking settlement');
END;

CREATE TRIGGER IF NOT EXISTS booking_paid_outcome BEFORE UPDATE OF state ON bookings
WHEN NEW.paid_at IS NOT NULL AND NEW.state IN ('completed','cancelled','settled') AND NOT EXISTS (
    SELECT 1 FROM booking_settlements s WHERE s.booking_id=NEW.id AND
        ((NEW.state='completed' AND s.basis IN ('buyer_confirmed','auto_release'))
         OR (NEW.state='cancelled' AND s.basis='cancel_refund') OR (NEW.state='settled' AND s.proposal_round_no IS NOT NULL))
)
BEGIN
    SELECT RAISE(ABORT, 'paid terminal booking requires settlement');
END;

CREATE TRIGGER IF NOT EXISTS dispute_no_update BEFORE UPDATE ON booking_dispute_proposals
BEGIN SELECT RAISE(ABORT, 'dispute proposals are immutable'); END;
CREATE TRIGGER IF NOT EXISTS dispute_no_delete BEFORE DELETE ON booking_dispute_proposals
BEGIN SELECT RAISE(ABORT, 'dispute proposals are permanent'); END;
CREATE TRIGGER IF NOT EXISTS settlement_no_update BEFORE UPDATE ON booking_settlements
BEGIN SELECT RAISE(ABORT, 'settlements are immutable'); END;
CREATE TRIGGER IF NOT EXISTS settlement_no_delete BEFORE DELETE ON booking_settlements
BEGIN SELECT RAISE(ABORT, 'settlements are permanent'); END;

CREATE TABLE IF NOT EXISTS buy_request_reissue_receipts (
    source_request_id INTEGER NOT NULL REFERENCES buy_request_publications(buy_request_id),
    client_request_id TEXT NOT NULL CHECK (trim(client_request_id) != ''),
    buy_request_id INTEGER UNIQUE REFERENCES buy_requests(id) ON DELETE SET NULL,
    PRIMARY KEY (source_request_id,client_request_id)
) STRICT;

CREATE TABLE IF NOT EXISTS buy_request_rebook_receipts (
    source_booking_id INTEGER NOT NULL REFERENCES bookings(id),
    client_request_id TEXT NOT NULL CHECK (trim(client_request_id) != ''),
    buy_request_id INTEGER UNIQUE REFERENCES buy_requests(id) ON DELETE SET NULL,
    PRIMARY KEY (source_booking_id,client_request_id)
) STRICT;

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

CREATE TABLE IF NOT EXISTS conversations (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    scene TEXT NOT NULL,
    title TEXT NOT NULL CHECK (title != ''),
    created_at INTEGER NOT NULL,
    last_activity_at INTEGER NOT NULL
) STRICT;

CREATE TABLE IF NOT EXISTS booking_conversations (
    booking_id INTEGER NOT NULL REFERENCES bookings(id) ON DELETE RESTRICT,
    draft_revision INTEGER NOT NULL DEFAULT 0 CHECK (draft_revision>=0),
    draft_base INTEGER,
    draft_changes TEXT NOT NULL DEFAULT '{}' CHECK (json_type(draft_changes)='object'),
    room TEXT NOT NULL CHECK (room IN ('buyer_agent','seller_agent','discussion')),
    conversation_id INTEGER NOT NULL UNIQUE REFERENCES conversations(id) ON DELETE RESTRICT,
    FOREIGN KEY (booking_id,draft_base) REFERENCES booking_contract_versions(booking_id,version_no),
    PRIMARY KEY (booking_id, room)
) STRICT;

CREATE INDEX IF NOT EXISTS idx_conversations_activity ON conversations(last_activity_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS conversation_participants (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    conversation_id INTEGER NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    position INTEGER NOT NULL CHECK (position IN (1, 2)),
    kind TEXT NOT NULL CHECK (kind IN ('user', 'guest', 'broker')),
    user_id INTEGER REFERENCES users(id),
    guest_hash TEXT,
    last_read_message_id INTEGER,
    FOREIGN KEY (conversation_id, last_read_message_id) REFERENCES conversation_messages(conversation_id, id),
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
    editor_version TEXT,
    awaiting_confirmation TEXT CHECK (awaiting_confirmation IS NULL OR reply_to_id IS NOT NULL),
    draft_context TEXT CHECK (draft_context IS NULL OR (client_message_id IS NOT NULL AND json_type(draft_context) = 'object')),
    text TEXT NOT NULL,
    cards TEXT NOT NULL CHECK (json_type(cards) = 'array'),
    state_update TEXT CHECK (state_update IS NULL OR json_type(state_update) = 'object'),
    event_version_no INTEGER CHECK(event_version_no > 0),
    reply_to_id INTEGER,
    created_at INTEGER NOT NULL,
    UNIQUE (conversation_id, id),
    UNIQUE (sender_participant_id, client_message_id),
    UNIQUE (conversation_id, reply_to_id),
    UNIQUE (conversation_id, event_version_no),
    FOREIGN KEY (conversation_id, sender_participant_id) REFERENCES conversation_participants(conversation_id, id),
    FOREIGN KEY (conversation_id, reply_to_id) REFERENCES conversation_messages(conversation_id, id),
    CHECK ((client_message_id IS NOT NULL) + (client_action_id IS NOT NULL) + (reply_to_id IS NOT NULL) + (event_version_no IS NOT NULL) = 1),
    CHECK ((client_action_id IS NULL) = (action_request IS NULL)),
    CHECK (text != '' OR json_array_length(cards) > 0)
) STRICT;

CREATE UNIQUE INDEX IF NOT EXISTS idx_completed_conversation_action ON conversation_messages(sender_participant_id, client_action_id)
    WHERE client_action_id IS NOT NULL AND cards->>'$[0].data.result' != 'failed';

CREATE UNIQUE INDEX IF NOT EXISTS idx_failed_conversation_action ON conversation_messages(sender_participant_id, client_action_id, action_request, (cards->>'$[0].data.issue'))
    WHERE client_action_id IS NOT NULL AND cards->>'$[0].data.result' = 'failed';

CREATE TABLE IF NOT EXISTS buy_request_conversations (
    conversation_id INTEGER PRIMARY KEY REFERENCES conversations(id) ON DELETE CASCADE,
    direct_edit_after_message_id INTEGER NOT NULL DEFAULT 0 CHECK (direct_edit_after_message_id >= 0),
    pricing TEXT CHECK (pricing IS NULL OR json_type(pricing) = 'object'),
    guidance TEXT CHECK (guidance IS NULL OR json_type(guidance) = 'object'),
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
    saved_at INTEGER NOT NULL,
    result TEXT NOT NULL CHECK (json_type(result) = 'object')
) STRICT;

CREATE TABLE IF NOT EXISTS booking_room_reports (
    conversation_id INTEGER NOT NULL REFERENCES booking_conversations(conversation_id),
    booking_id INTEGER NOT NULL,
    version_no INTEGER NOT NULL,
    through_message_id INTEGER NOT NULL DEFAULT 0,
    ready_at INTEGER NOT NULL DEFAULT 0,
    attempts INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (conversation_id,version_no),
    FOREIGN KEY (booking_id,version_no) REFERENCES booking_contract_versions(booking_id,version_no)
) STRICT;

CREATE TRIGGER IF NOT EXISTS room_reports_on_open AFTER INSERT ON booking_conversations
WHEN NEW.room!='discussion'
BEGIN
    INSERT INTO booking_room_reports(conversation_id,booking_id,version_no)
        SELECT NEW.conversation_id,NEW.booking_id,version_no FROM booking_contract_versions WHERE booking_id=NEW.booking_id;
END;

CREATE TRIGGER IF NOT EXISTS room_reports_on_publication AFTER INSERT ON booking_contract_versions
BEGIN
    INSERT INTO booking_room_reports(conversation_id,booking_id,version_no,through_message_id)
        SELECT room.conversation_id,NEW.booking_id,NEW.version_no,coalesce((SELECT max(id) FROM conversation_messages WHERE conversation_id=room.conversation_id),0)
        FROM booking_conversations room WHERE room.booking_id=NEW.booking_id AND room.room!='discussion';
END;
