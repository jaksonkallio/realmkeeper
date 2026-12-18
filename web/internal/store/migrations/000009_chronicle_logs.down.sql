-- The old projector rebuilds every world's entries when it finds no chronicle_progress row.
DELETE FROM chronicle_entries;
CREATE TABLE chronicle_progress (
    world_id          text PRIMARY KEY REFERENCES worlds,
    version           integer NOT NULL,
    accolades_through timestamptz
);
DROP TABLE chronicle_projector_versions;
DROP TABLE title_judging;
DROP TABLE title_changes;
DROP TABLE player_milestones;
DROP TABLE player_arrivals;
DROP INDEX player_group_history_seq_idx;
ALTER TABLE player_group_history DROP COLUMN seq;
DROP INDEX player_deaths_seq_idx;
ALTER TABLE player_deaths DROP COLUMN seq;
-- Monotonic creates projector_state at startup, not in a migration.
DO $$ BEGIN
    IF to_regclass('projector_state') IS NOT NULL THEN
        DELETE FROM projector_state WHERE projector_name LIKE 'chronicle-%';
    END IF;
END $$;
