# Realmkeeper site

Notes for working on the site. Running it, its settings and Chronicle webhooks are in the [main README](../README.md#setting-up-the-site).

One Go service that ingests the event batches POSTed by the Vintage Story mod (`../mod`), stores them as stats in Postgres, and serves a live stats site.

## Layout

| Path | What's there |
|---|---|
| `main.go` | Reads the settings from the environment, runs migrations, starts the server and the background workers |
| `internal/ingest` | `POST /api/v1/events`: the mod's wire types, and storing a batch |
| `internal/store` | Postgres queries, and the migrations in `internal/store/migrations/` |
| `internal/site` | The pages, their templates and static files, and the live streams |
| `internal/live` | The in-process hub that tells open streams which players changed |
| `internal/accolades` | Title definitions and standings |
| `internal/chronicle` | The Chronicle: the title judge, and one projector per log |
| `internal/webhook` | Mirroring new Chronicle entries to webhooks |
| `internal/factions` | The heraldry set (`heraldry.json`, embedded by the mod too) |
| `internal/humanize`, `internal/paths` | Formatting helpers and URL building |
| `cmd/devseed` | Fake players for local development (see [Fake data](#fake-data-for-local-development)) |
| `tools/genicons` | Regenerates `internal/site/icons_gen.go` |

## Running

```sh
cd web
export DATABASE_URL='postgres:///localdev?host=/run/postgresql&user=localdev'   # the desktop's local dev database
CGO_ENABLED=0 go run .
```

Migrations run automatically at startup ([golang-migrate](https://github.com/golang-migrate/migrate)). Extra parameters on `DATABASE_URL` (e.g. `search_path=...`) become session settings, which is how the showcase and the integration tests get their own schema. The other settings are in the [main README](../README.md#site-settings). Without `REALMKEEPER_API_KEY` there's no auth, and a warning is logged.

Nothing here needs cgo. `CGO_ENABLED=0` is only needed because this shell exports `CGO_ENABLED=1` without a C compiler on the PATH.

### Endpoints

- `POST /api/v1/events` takes a mod batch (format in `mod/README.md`) and returns `{"received", "stored", "duplicates", "skipped"}`.
  - **400:** a bad envelope (invalid JSON, unknown `schema_version`, missing `server_id`/`world_id`). The mod drops the batch, since resending won't help.
  - **500:** a database failure. The mod retries the batch later.
  - Unknown event types or malformed events inside an otherwise good batch are skipped and reported in `skipped`; they don't fail the batch.
- `GET /healthz` returns 200 when the database is reachable.

### Nix

The repo is a flake (`flake.nix` at its root, the rest in `nix/`):

```sh
nix build                       # ./result/bin/realmkeeper-web, after running the unit tests
nix develop                     # Go, gopls and Postgres
nix build .#checks.x86_64-linux.nixos -L   # boots a VM with the NixOS module and a real Postgres
```

The NixOS module (`nix/module.nix`; its options are in the main README) runs Postgres on the host by default, with a `realmkeeper` database and role reached over the Unix socket with peer authentication. Secret files are read by systemd (the webhooks file as a credential), so they can stay readable by root alone, and the service runs as its own `realmkeeper` user, sandboxed by systemd. The flake only sees files git tracks, so `git add` new files before `nix build`.

The Docker image is built from `Dockerfile` (distroless, running as `nonroot`) and published to `ghcr.io/jaksonkallio/realmkeeper-web` by CI on `main`; pull requests only build it.

When `go.mod` or `go.sum` changes, `vendorHash` in `nix/package.nix` must be updated: set it to `lib.fakeHash`, run `nix build`, and copy in the hash it reports.

## Stats site

Server-rendered HTML kept live by [Datastar](https://data-star.dev) over SSE. There is no JavaScript of our own: the only script is the Datastar bundle (v1.0.5, vendored in `internal/site/static/` and served with a content-hashed URL). The charts and heatmap are SVG drawn in Go.

| Page | Path |
|---|---|
| Realm selector (newest world first) | `/` |
| Adventurers in a world by faction, live: one box per faction (1 to 3 per row by width), leader first, then officers, then members, with players in no faction under Wanderers. The tab counts the adventurers online ("Adventurers 3"); every page's live stream keeps the tabs current. While the realm is closed, a banner at the top says when it next opens. | `/worlds/:worldID/players` |
| One adventurer: stats, live vitals, vitals charts (1h/6h/24h), days-played heatmap, top blocks and creatures, deaths | `/worlds/:worldID/players/:username` |
| Accolades, live: each title's current champion and runner-up | `/worlds/:worldID/accolades` |
| Map, live: online overworld players as named dots in their faction's colour, on a view that fits them all at one scale (north up) and refits as they move | `/worlds/:worldID/map` |
| Chronicle, live: the realm's history, newest first, a day at a time (60 entries a page, with older pages behind it) | `/worlds/:worldID/chronicle` |
| Sessions: whether the realm is open now, and its coming and past sessions, as the mod's `Realm` config schedules them. The tab appears on every page of a realm that keeps a schedule, with how long the running session has left ("Sessions 2h"). Times are in the realm's own time zone. | `/worlds/:worldID/sessions` |

**Live updates.** Each page opens one stream (`/worlds/:worldID/live/players[/:username]`) with `data-init="@get(...)"`. When a batch is stored, the ingest handler tells an in-process hub (`internal/live`) which players changed. Each open stream then re-renders its live fragment from Postgres, and Datastar morphs it in by element id. A stream renders at most once a second, plus every 10s regardless, so a player who stops sending snapshots drops offline without any other activity.

**Online status and time played come from snapshots,** not join/leave events, which can be missed. A player is online if they sent a snapshot (or joined) in the last 30s with no leave after it. Time played is the number of stored snapshot minutes.

**Accolades** are titles held by the world's best at something, defined in `internal/accolades` and computed only from stats already collected (no extra game events). They are Wayfarer (farthest travelled), Builder (blocks placed and broken), Ruthless (adventurers slain), Hunter (animals slain), Paladin (drifters and other monsters slain), Farmer (crops harvested), Miner (ore mined), Delver (deepest Y reached), Mountaineer (highest Y reached), Northerner and Southerner (farthest north and south reached in the overworld; north is -Z, shown as blocks north or south of the world's spawn once a `server_start` has supplied it), Devoted (time played), Herald (messages sent), and two gently mocking ones listed last so they never displace a better title beside a name: Ill-Fated (most deaths) and Fickle (most distinct factions joined, counted from `player_group_history`; it takes at least two to qualify).

- **Order matters.** The order of `accolades.Definitions` decides which title appears beside a player's name in lists when they hold several. Their own page and the Accolades page show all of them.
- **Ties** go to whoever arrived in the world first, so a newcomer has to beat a record, not just match it.
- **Travel** is the horizontal distance between consecutive stored minutes. Steps across an offline gap, into another dimension, or longer than 1,500 blocks (a teleport or respawn) are dropped.
- **Monsters and animals** are told apart by creature code (see `accolades.Query`); straw dummies, armour stands and boats count as neither.
- **Standings are cached for 5 seconds per world,** so every list and stream shares one set of aggregate queries rather than running them on each render.

**The Chronicle** tells a world's history: its founding, arrivals, deaths (by creature, fall, drowning, fire, hunger, poison, or another player's hand), factions founded and joined, titles changing hands, and milestones (10, 25, 50, 100… hours played; 1,000, 10,000… blocks placed). Each entry gets a game-icons.net icon and a sentence picked from a few phrasings (by a hash of the entry, so it always reads the same).

- **It is a projection of append-only logs.** Ingest appends each fact once, as it arrives: `player_deaths`, `player_arrivals`, `player_group_history` (a player first seen in a faction) and `player_milestones` (a running total first reaching a threshold). Rows are never updated, so a late, older report never revises a fact already logged. Each log has a `seq` assigned under one advisory lock (`store.lockLogs`), which makes seq order commit order: a reader that has seen seq N never later finds a row below it.
- **One projector per log.** `internal/chronicle` runs a [Monotonic](https://github.com/jaksonkallio/monotonic) `StreamProjector` over each log. All five write into `chronicle_entries`, under deterministic keys (`death:<event_id>`, `founded:<group_uid>`, `hours:<player_uid>:100`…), and each owns its own entry kinds. Their cursors live in Monotonic's `projector_state` table, committed with the entries. A projector's entries can be deleted and rebuilt from its log alone. Changing how one derives entries only needs its version bumped in `projectors.go`; on startup that projector, and only that one, is truncated and replays its log.
- **Titles are judged, then logged.** Who held each accolade is decided by recomputing the standings as they were at fixed checkpoints (every 10 minutes on the clock, for intervals in which anyone was online), each judged 2 minutes after it passes so late-arriving batches are counted. The judge appends every change of hands to `title_changes`, and the titles projector chronicles them like any other log. The judge keeps no state of its own: the holders are the latest changes in the log. Judging a few weeks of history takes well under a minute. Two players trading a title back and forth are told once: after one takes it from the other, their further exchanges of it are still logged, but go unchronicled for 6 hours.
- **It runs on its own goroutines:** each projector polls its log every 2 seconds, so new deaths, arrivals and memberships appear within a few seconds; titles within about 13 minutes. Open Chronicle pages update live.
- **Not chronicled (yet):** leaving a faction, renaming one, and anything else the stats don't record over time.

### Chronicle webhooks

`internal/webhook` mirrors new Chronicle entries to the webhooks in `REALMKEEPER_WEBHOOKS_FILE`. The file's format and the JSON payload are documented for users in the [main README](../README.md#chronicle-webhooks); `subject`, `detail` and `value` in the payload are as in `chronicle_entries`. It's a mirror, not a record: delivery is best-effort and nothing about it is stored.

- The sender hears of every entry a projector commits, and sends only those from the last **5 minutes**, judged by the entry's own time. That's what keeps a rebuild (which replays old facts) from flooding the channel; a rebuild within 5 minutes of an entry may post it again.
- The 5-minute cut-off is judged against the entry's own time, which for deaths and arrivals comes from the game server's clock.
- Each message is tried up to **5 times**, with exponential backoff (2s, 4s, 8s…). A rate limit waits as long as the server asks (Discord's `retry_after`). Any other 4xx (a deleted webhook) gives up at once. Retries live in memory, and each webhook's queue holds 100 messages, dropping the oldest when full.
- Entries are batched up to 10 per message (Discord's embed limit). Discord messages set `allowed_mentions` so a player named `@everyone` can't ping the channel, and escape Markdown in names, except inside link labels, where Discord shows escapes literally: there only square brackets are replaced, so a name can't break or add a link.
- Webhook URLs are secrets: logs name a webhook by its `name`, never its URL.

Times display in the process's local time zone, `TZ`. The binary embeds the zone database (`time/tzdata`), so `TZ` works in the distroless image too.

## Testing

```sh
CGO_ENABLED=0 go test ./...                                   # unit tests only
REALMKEEPER_TEST_DATABASE_URL="$DATABASE_URL" CGO_ENABLED=0 go test ./...   # plus Postgres integration tests
```

Each integration test creates its own `realmkeeper_test_*` schema and drops it afterwards, so it's safe to point at the dev database.

**CI** (`.github/workflows/ci.yml`) runs on every pull request and push to `main`. It checks `gofmt`, runs `go vet`, builds, and runs all the tests with the race detector against a Postgres 17 service. Without `REALMKEEPER_TEST_DATABASE_URL` the integration tests skip themselves, except under CI (where `CI` is set), where they fail instead, so a broken database setup can't pass unnoticed. The same workflow builds and tests the mod, keeps each build's zip as a downloadable artifact for 14 days, and releases each new mod version on `main` as a GitHub release (see the mod README's "Versions and releases"). It builds the Docker image too, and publishes it on `main`. Another job runs `nix flake check`, building the package and running the NixOS VM test with KVM. Go's module and build caches are cached on `go.sum`, and the game files the mod compiles against (`VintagestoryAPI.dll` and `VintagestoryLib.dll`) are cached per game version. The Nix job caches only what the flake builds itself (the check results and the vendored Go modules), not the toolchains `cache.nixos.org` already serves, so a change outside the flake's inputs passes it in seconds.

### Fake data for local development

`cmd/devseed` posts fake players to a running backend through the real ingest endpoint: 17 adventurers in four factions (with leaders, officers, one player in two factions, and a few wanderers), about three weeks of play history, and optionally players who stay online.

```sh
go run ./cmd/devseed -world <world_id> -server <server_id>              # history only
go run ./cmd/devseed -world <world_id> -server <server_id> -live -days 0  # keep 6 players online; ctrl-c to log them off
```

Each fake player has a knack (building, mining, hunting, travelling, fighting...), so titles spread across the realm as they would on a real server, and each faction has a home region, so the live map shows territories. More options:

- `-world-name <name>` sends a `server_start` naming the world, with its spawn, so the Chronicle opens with "Here begins..." and every player's arrival.
- `-realm <name> -tz <zone>` reports a session schedule (weekday evenings, and all day on Fridays and Saturdays) and keeps history to those sessions, for the Sessions tab.
- `-players A,B,C` keeps exactly those players online in `-live` mode, rather than a changing few.
- `-ago <days>` ends the history that many days ago, for a past realm.

The screenshots in the root README come from two realms seeded into their own schema (`search_path=showcase` on `DATABASE_URL`), with a session open and nine players online. The whole procedure, capture included, is the `screenshots` skill in `.claude/skills/screenshots/`:

```sh
go run ./cmd/devseed -world <old world> -server <id> -world-name Kivenranta -days 21 -ago 30 -seed 7
go run ./cmd/devseed -world <world> -server <id> -world-name Lumivaara -realm "The Long Winter" -tz America/Chicago -days 21 -seed 3 \
  -live -players Aldric_Stone,Brynja,Gwendolyn,Rowena,Maelis,Perrin_Wade,Isolde_Ash,Kestrel,Nyx_Thorn
```

Pass the world's real `server_id`, because every batch updates `worlds.server_id`. Re-running on the same day is a no-op, because history event ids come from the seed and the date. Fake players' uids start with `devseed-`; to remove them:

```sql
BEGIN;
-- The Chronicle mentions fake players too. Forgetting every projector's version rebuilds it from
-- the logs on the next start, and forgetting the titles has them judged again from the stats.
DELETE FROM chronicle_projector_versions;
DELETE FROM title_changes;
DELETE FROM title_judging;
DELETE FROM player_arrivals WHERE player_uid LIKE 'devseed-%';
DELETE FROM player_milestones WHERE player_uid LIKE 'devseed-%';
DELETE FROM player_group_members WHERE player_uid LIKE 'devseed-%';
DELETE FROM player_group_history WHERE player_uid LIKE 'devseed-%';
DELETE FROM player_groups g WHERE NOT EXISTS (SELECT 1 FROM player_group_members m WHERE m.world_id = g.world_id AND m.group_uid = g.group_uid);
DELETE FROM player_deaths WHERE player_uid LIKE 'devseed-%' OR killer_player_uid LIKE 'devseed-%';
DELETE FROM player_action_counts WHERE player_uid LIKE 'devseed-%';
DELETE FROM player_snapshots WHERE player_uid LIKE 'devseed-%';
DELETE FROM player_joins WHERE player_uid LIKE 'devseed-%';
DELETE FROM player_leaves WHERE player_uid LIKE 'devseed-%';
DELETE FROM player_respawns WHERE player_uid LIKE 'devseed-%';
DELETE FROM world_players WHERE player_uid LIKE 'devseed-%';
DELETE FROM players WHERE player_uid LIKE 'devseed-%';
DELETE FROM ingested_events WHERE event_id LIKE 'devseed-%';
COMMIT;
```

## Data model

Every stat is namespaced by **world**: one playthrough, i.e. one fresh save. `world_id` is the savegame's own UUID, sent by the mod, so resetting a server starts a new world automatically and the old world's stats stay as they were. `server_id` (the mod's `ServerId` setting) groups the worlds one server has run over time. One instance of this service can take events from any number of servers at once.

| Table | Shape | Contents |
|---|---|---|
| `worlds` | namespace | One row per world. `label` is the realm's name ("December 2026"), from the mod's `Realm.Name`; the site shows it in place of the save's name. `spawn_x`/`spawn_z` come from `server_start` and are what the in-game HUD measures coordinates from. |
| `players`, `world_players` | dimensions | Players are global (latest name wins); `world_players` records who played in which world. |
| `player_action_counts` | **counters** | Per-minute buckets (matching `player_snapshots`; use `date_trunc` for coarser views) of `block_broken`, `block_placed`, `creature_killed` and `chat_message`, per player, per `subject` (block or creature code; `''` for chat). |
| `player_joins`, `player_leaves`, `player_deaths`, `player_respawns`, `server_lifecycle_events` | **discrete events** | Every occurrence, full fidelity. PvP kills are the `player_deaths` rows with `killer_player_uid` set. |
| `player_snapshots` | **gauges** | Timeseries of sampled player state (position, health, saturation and game mode) at one row per player per minute. The mod samples every 5s, and only the latest sample in each minute is kept. `bucket` is the minute and `captured_at` is the real time of the kept sample. |
| `player_groups`, `player_group_members` | **current state** | Vintage Story player groups, shown as factions, and who is in them with their level (`owner` is the leader, `op` an officer, or `member`). Mirrored from the `groups` list in each player's latest snapshot: a newer snapshot replaces the player's memberships, an older one arriving late is ignored (`world_players.groups_observed_at`), and a snapshot without the field leaves them alone. Offline players keep their last known memberships. `player_groups` also holds each faction's heraldry (`primary_color`, `secondary_color`, `crest`, `motto`), set in game with `/faction` and mirrored the same way: the newest snapshot wins, and NULL means unset. Colours and crests are stored as names from `internal/factions/heraldry.json`, which the mod embeds too; the site resolves them and ignores unknown names, so a colour can be retuned there without touching any save. |
| `player_group_history` | **log** | Every faction each player has ever been seen in, at its first sighting (rows are only added), since `player_group_members` only holds current membership. Feeds the Fickle accolade and the Chronicle. |
| `player_arrivals`, `player_milestones`, `title_changes` | **logs** | Facts for the Chronicle, appended once and never updated: a player's first appearance in a world, a running total first reaching a threshold, and an accolade changing hands at a checkpoint (`title_judging` records the last checkpoint judged). Like `player_deaths` and `player_group_history`, each has a `seq` in commit order. |
| `chronicle_entries` | **projection** | The Chronicle (see above), derived entirely from the logs. `projector_state` (Monotonic's) holds each projector's cursor and `chronicle_projector_versions` the version of its logic; delete a projector's row in the latter to have it rebuild its entries on the next start. |
| `realm_schedules`, `realm_sessions` | **latest report** | The realm's schedule as the mod last reported it (`realm_schedule`), and its sessions. Each report replaces the running and coming sessions and leaves past ones, so `realm_sessions` keeps the realm's history of sessions. |
| `ingested_events` | bookkeeping | Every accepted event id (see below). |

**Idempotency.** The mod delivers at least once, because it resends a batch whose response it didn't get. Counters are increments, so a replay would double-count. Each batch therefore claims its event ids in `ingested_events` first and writes only the events that weren't already there, all in one transaction. `ingested_events` can be pruned after a few days if it grows large, since the mod never retries for that long.

### Example queries

```sql
-- Blocks broken per player in a world
SELECT p.name, sum(c.count) AS blocks
FROM player_action_counts c JOIN players p USING (player_uid)
WHERE c.world_id = $1 AND c.action = 'block_broken'
GROUP BY p.name ORDER BY blocks DESC;

-- PvP kill leaderboard
SELECT k.name AS killer, count(*) AS kills
FROM player_deaths d JOIN players k ON k.player_uid = d.killer_player_uid
WHERE d.world_id = $1
GROUP BY k.name ORDER BY kills DESC;

-- Total playtime per player
SELECT p.name, round((sum(l.session_seconds) / 3600)::numeric, 1) AS hours
FROM player_leaves l JOIN players p USING (player_uid)
WHERE l.world_id = $1
GROUP BY p.name ORDER BY hours DESC;
```

## Credits

- **Icons** by [Lorc](https://lorcblog.blogspot.com) and [Delapouite](https://delapouite.com) from [game-icons.net](https://game-icons.net), licensed under [CC BY 3.0](https://creativecommons.org/licenses/by/3.0/). The site footer credits them on every page, deriving the artist names from the icons in use. Only each icon's path data is kept, in `internal/site/icons_gen.go`; regenerate it or add icons with `tools/genicons` (instructions at the top of that file), and credit any new artist here.
- **[Datastar](https://data-star.dev)** v1.0.5 (MIT), vendored in `internal/site/static/datastar.js`, with its license notice beside it in `datastar.LICENSE.txt` (a `.txt` rather than `.md` so the Nix package, which leaves out Markdown, still embeds it with the script).
