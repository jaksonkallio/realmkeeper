-- Realmkeeper's schema. Three kinds of table:
--
--   The event log: Monotonic's `events` table (created by store.Migrate, not here). Everything the
--   game reports that happened, appended once and never changed, as events on the `world`
--   aggregate. It is the source of truth for history.
--
--   State: what ingest keeps current, written in the same transaction that appends a batch's
--   events. Who exists, the latest sampled player state, faction membership, the realm's schedule.
--
--   Projections: read models derived from the event log by Monotonic projectors. They can be
--   truncated and rebuilt from the log at any time, and nothing else writes them.

-- ===== State ======================================================================================

-- A world is one playthrough: a fresh Vintage Story save. Every stat is namespaced by world_id,
-- so one instance of this service can take events from several servers at once, and a server
-- reset starts a new world without touching the previous one's stats. world_id is the
-- savegame's own identifier, so it changes on reset with no configuration.
CREATE TABLE worlds (
    world_id      text PRIMARY KEY,
    -- Groups the worlds one server has run over time (from the mod's ServerId config).
    server_id     text NOT NULL,
    -- Human name for the playthrough, e.g. "December 2026": the realm's name, or set by hand.
    label         text,
    -- From the latest server_start.
    world_name    text,
    seed          bigint,
    game_version  text,
    mod_version   text,
    -- The world's default spawn. The in-game HUD shows coordinates relative to it, so the site
    -- uses it to turn absolute positions into "N blocks north of spawn". NULL until known.
    spawn_x       double precision,
    spawn_z       double precision,
    first_seen_at timestamptz NOT NULL DEFAULT now(),
    last_seen_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX worlds_server_id_idx ON worlds (server_id);

-- Players are global: the same account can play in many worlds. name is the latest seen.
CREATE TABLE players (
    player_uid    text PRIMARY KEY,
    name          text NOT NULL,
    first_seen_at timestamptz NOT NULL,
    last_seen_at  timestamptz NOT NULL
);

-- Who has been seen in each world, and when.
CREATE TABLE world_players (
    world_id           text NOT NULL REFERENCES worlds,
    player_uid         text NOT NULL REFERENCES players,
    first_seen_at      timestamptz NOT NULL,
    last_seen_at       timestamptz NOT NULL,
    -- When player_group_members was last replaced for this player, so an older snapshot arriving
    -- late (a retried batch) can't overwrite a newer membership list.
    groups_observed_at timestamptz,
    PRIMARY KEY (world_id, player_uid)
);

-- Every event id ever accepted. The mod delivers at least once (it retries a batch whose
-- response it never saw), so a replayed batch would append its events twice without this gate.
-- Rows can be pruned after a few days: the mod never retries for that long.
CREATE TABLE ingested_events (
    event_id    text PRIMARY KEY,
    world_id    text NOT NULL,
    received_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ingested_events_received_at_idx ON ingested_events (received_at);

-- Gauges: sampled player state, one row per player per minute (the latest sample in it). The mod
-- samples every 5s for live views; history doesn't need that resolution. captured_at is the real
-- time of the sample kept. A gauge is not something that happened, so it isn't in the event log.
CREATE TABLE player_snapshots (
    world_id        text NOT NULL REFERENCES worlds,
    player_uid      text NOT NULL REFERENCES players,
    bucket          timestamptz NOT NULL,
    captured_at     timestamptz NOT NULL,
    event_id        text NOT NULL UNIQUE,
    game_total_days double precision,
    -- Absolute world coordinates (the in-game HUD is relative to spawn).
    x double precision, y double precision, z double precision, dimension integer,
    game_mode       text,
    health          double precision,
    max_health      double precision,
    saturation      double precision,
    PRIMARY KEY (world_id, player_uid, bucket)
);
-- Judges scan a world's snapshots by time.
CREATE INDEX player_snapshots_world_bucket_idx ON player_snapshots (world_id, bucket);

-- Vintage Story player groups, shown on the site as factions. Group ids are per save, so groups
-- are namespaced by world like everything else. Name and heraldry are mirrored from the newest
-- snapshot that listed the group. Heraldry is chosen in game with /faction by the group's leader:
-- colours and crest are names from internal/factions/heraldry.json (the site resolves them,
-- ignoring unknown names); the motto is free text, capped at 80 characters. NULL means unset.
CREATE TABLE player_groups (
    world_id        text    NOT NULL REFERENCES worlds,
    group_uid       integer NOT NULL,
    name            text    NOT NULL,
    primary_color   text,
    secondary_color text,
    crest           text,
    motto           text,
    first_seen_at   timestamptz NOT NULL,
    last_seen_at    timestamptz NOT NULL,
    PRIMARY KEY (world_id, group_uid)
);

-- Current membership, mirrored from the latest snapshot that listed the player's groups. Each
-- newer snapshot replaces the player's rows, and ingest appends faction-joined and faction-left
-- events for the difference. Offline players keep their last known memberships.
CREATE TABLE player_group_members (
    world_id   text    NOT NULL,
    group_uid  integer NOT NULL,
    player_uid text    NOT NULL REFERENCES players,
    -- owner is the group's leader; op an officer.
    level      text    NOT NULL CHECK (level IN ('owner', 'op', 'member')),
    PRIMARY KEY (world_id, group_uid, player_uid),
    FOREIGN KEY (world_id, group_uid) REFERENCES player_groups
);
CREATE INDEX player_group_members_player_idx ON player_group_members (world_id, player_uid);

-- A realm's schedule: when its sessions run, as the mod's config sets it. The mod enforces it
-- and reports it at startup and hourly; this keeps the latest report per world. The realm's name
-- goes to worlds.label.
CREATE TABLE realm_schedules (
    world_id    text PRIMARY KEY REFERENCES worlds,
    -- When the mod sent the report this row holds. An older report arriving late is ignored.
    reported_at timestamptz NOT NULL,
    -- False when the realm has no schedule, or the mod found it invalid: the realm is open.
    enforced    boolean NOT NULL,
    -- IANA zone the schedule is written in, e.g. America/Chicago.
    time_zone   text,
    -- The realm's bounds: no session before starts_at or past ends_at. Null: unbounded.
    starts_at   timestamptz,
    ends_at     timestamptz,
    -- [{"days_of_week": ["MON", "TUE"], "days_of_month": [], "at": "19:00", "duration_minutes": 240, "description": "Mondays and Tuesdays at 7:00 PM"}]
    schedules   jsonb NOT NULL DEFAULT '[]'
);

-- Sessions, as scheduled. Each report replaces the running and coming ones (a schedule may have
-- changed) and leaves past ones be, so this keeps the realm's history of sessions.
CREATE TABLE realm_sessions (
    world_id  text NOT NULL REFERENCES worlds,
    starts_at timestamptz NOT NULL,
    -- Null: open-ended (a realm with a start and no end, and no schedule).
    ends_at   timestamptz,
    PRIMARY KEY (world_id, starts_at)
);

-- The title judge's memory: the last checkpoint it judged in each world, and who held each title
-- then ({"accolade key": "player uid"}). Written in the transaction that appends the
-- title-changed events it decided, so a crash can't judge a checkpoint twice or skip one.
CREATE TABLE title_judging (
    world_id       text PRIMARY KEY REFERENCES worlds,
    judged_through timestamptz NOT NULL,
    holders        jsonb NOT NULL DEFAULT '{}'
);

-- The playtime judge's memory: each hours-played milestone it has appended a playtime-reached
-- event for, written in the same transaction.
CREATE TABLE playtime_milestones (
    world_id   text   NOT NULL REFERENCES worlds,
    player_uid text   NOT NULL REFERENCES players,
    hours      bigint NOT NULL,
    reached_at timestamptz NOT NULL,
    PRIMARY KEY (world_id, player_uid, hours)
);

-- ===== Projections ================================================================================

-- Each projector's logic version. When the code's differs, the projector's tables are truncated
-- and rebuilt from the event log. (Projectors' cursors live in Monotonic's projector_state.)
CREATE TABLE projector_versions (
    projector text PRIMARY KEY,
    version   integer NOT NULL
);

-- --- Stats (projector "stats") ---

-- Per-minute counts of things players do often. subject is the block or creature code ('' when
-- the action has none); sum over it for per-action totals.
CREATE TABLE player_action_counts (
    world_id   text NOT NULL,
    player_uid text NOT NULL,
    action     text NOT NULL,
    subject    text NOT NULL DEFAULT '',
    bucket     timestamptz NOT NULL,
    count      bigint NOT NULL,
    PRIMARY KEY (world_id, player_uid, action, subject, bucket)
);
CREATE INDEX player_action_counts_world_action_idx ON player_action_counts (world_id, action, bucket);

CREATE TABLE player_joins (
    event_id        text PRIMARY KEY,
    world_id        text NOT NULL,
    player_uid      text NOT NULL,
    occurred_at     timestamptz NOT NULL,
    role            text
);
CREATE INDEX player_joins_world_player_idx ON player_joins (world_id, player_uid, occurred_at);

CREATE TABLE player_leaves (
    event_id        text PRIMARY KEY,
    world_id        text NOT NULL,
    player_uid      text NOT NULL,
    occurred_at     timestamptz NOT NULL,
    reason          text,
    -- Real-time length of the session this leave ends.
    session_seconds double precision
);
CREATE INDEX player_leaves_world_player_idx ON player_leaves (world_id, player_uid, occurred_at);

-- PvP kills are the rows with killer_player_uid set.
CREATE TABLE player_deaths (
    event_id           text PRIMARY KEY,
    world_id           text NOT NULL,
    player_uid         text NOT NULL,
    occurred_at        timestamptz NOT NULL,
    x double precision, y double precision, z double precision, dimension integer,
    damage_source      text,
    damage_type        text,
    killer_player_uid  text,
    killer_entity_code text
);
CREATE INDEX player_deaths_world_player_idx ON player_deaths (world_id, player_uid, occurred_at);
CREATE INDEX player_deaths_world_killer_idx ON player_deaths (world_id, killer_player_uid, occurred_at)
    WHERE killer_player_uid IS NOT NULL;

-- Every faction each player has ever joined, at the first join. Feeds the Fickle accolade and
-- "member since".
CREATE TABLE player_group_history (
    world_id   text    NOT NULL,
    group_uid  integer NOT NULL,
    player_uid text    NOT NULL,
    joined_at  timestamptz NOT NULL,
    PRIMARY KEY (world_id, player_uid, group_uid)
);

-- --- The Chronicle (projectors "chronicle-*") ---

-- A world's notable moments, shown on the site as a history feed. Several projectors write here,
-- each owning its own entry kinds. entry_key is deterministic, e.g. 'death:<event_id>' or
-- 'placed:<player_uid>:1000', so a fact told twice is stored once.
CREATE TABLE chronicle_entries (
    world_id         text NOT NULL,
    entry_key        text NOT NULL,
    kind             text NOT NULL,
    occurred_at      timestamptz NOT NULL,
    -- Who the entry is about, and the other party when there is one: the killer of a slain
    -- player, or the previous holder of a title.
    player_uid       text,
    other_player_uid text,
    group_uid        integer,
    -- Kind-specific: the accolade key, the creature that killed, how a death happened.
    subject          text NOT NULL DEFAULT '',
    detail           text NOT NULL DEFAULT '',
    value            double precision,
    PRIMARY KEY (world_id, entry_key)
);
CREATE INDEX chronicle_entries_world_time_idx ON chronicle_entries (world_id, occurred_at DESC, entry_key DESC);
-- For "has this rivalry over this title already been told recently?"
CREATE INDEX chronicle_entries_world_kind_subject_idx ON chronicle_entries (world_id, kind, subject, occurred_at);

-- Running totals the milestones projector keeps to notice a threshold being crossed.
CREATE TABLE chronicle_block_totals (
    world_id   text   NOT NULL,
    player_uid text   NOT NULL,
    placed     bigint NOT NULL,
    PRIMARY KEY (world_id, player_uid)
);
