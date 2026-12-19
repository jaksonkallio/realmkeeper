# Realmkeeper site

Notes for working on the site. Running it, its settings and Chronicle webhooks are in the [main README](../README.md#setting-up-the-site).

One Go service that ingests the event batches POSTed by the Vintage Story mod (`../mod`) into an event log in Postgres, projects the log into stats and the Chronicle, and serves a live stats site.

## Layout

| Path | What's there |
|---|---|
| `main.go` | Reads the settings from the environment, runs migrations, starts the server and the background workers |
| `internal/ingest` | `POST /api/v1/events`: the mod's wire types, and turning a batch into events and state |
| `internal/events` | The world event log: event types and their payloads |
| `internal/projection` | Runs the projectors that keep the read models up to date from the log |
| `internal/store` | Postgres queries, the stats projection, and the migrations in `internal/store/migrations/` |
| `internal/site` | The pages, their templates and static files, and the live streams |
| `internal/live` | The in-process hub that tells open streams which players changed |
| `internal/accolades` | Title definitions and standings |
| `internal/chronicle` | The Chronicle: its projectors, and the judges (titles, playtime) |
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

### The whole stack in Docker

`compose.dev.yaml` at the repo root runs everything for local development:
- **db:** Postgres, published on `localhost:5433`.
- **web:** the site, built from this checkout, on `localhost:8080`.
- **vs-server:** a Vintage Story server running the mod built from this checkout, on `localhost:42420`.

The server's game version comes from `"dependencies.game"` in `mod/modinfo.json`, and its mod settings from `dev/realmkeeper.json`. They point at the site with the dev API key and set no schedule, so the realm is always open. No local Go, .NET or game install is needed.

```sh
docker compose -f compose.dev.yaml up -d --build             # start everything
docker compose -f compose.dev.yaml up -d --build web         # after changing the site
docker compose -f compose.dev.yaml up -d --build vs-server   # after changing the mod
docker compose -f compose.dev.yaml attach vs-server          # server console, e.g. /op <you>; ctrl-p ctrl-q to detach
docker compose -f compose.dev.yaml --profile seed run --rm devseed   # fake players, in a world of their own
docker compose -f compose.dev.yaml down                      # stop; add -v to wipe the database and the world
```

- **First start:** the server generates its world, which takes a minute or two. The realm appears on the site once the server is up.
- **Joining:** you need your own Vintage Story client and account, and you connect to `localhost`.
- **Faster site edits:** templates and CSS are compiled into the binary, so for quick visual changes `go run .` with `DATABASE_URL='postgres://realmkeeper:realmkeeper@localhost:5433/realmkeeper?sslmode=disable'` is quicker than rebuilding the image. Stop the `web` container first, because both use port 8080.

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
| Adventurers in a world by faction, live: one box per faction (1 or 2 per row by width), leader first, then officers, then members, with players in no faction under Wanderers. The tab counts the adventurers online ("Adventurers 3"); every page's live stream keeps the tabs current. While the realm is closed, a banner at the top says when it next opens. | `/worlds/:worldID/players` |
| One adventurer: stats, live vitals, vitals charts (1h/6h/24h), days-played heatmap, top blocks and creatures, deaths | `/worlds/:worldID/players/:username` |
| Accolades, live: each title's current champion and runner-up | `/worlds/:worldID/accolades` |
| Map, live: online overworld players as named dots in their faction's colour, on a view that fits them all at one scale (north up) and refits as they move | `/worlds/:worldID/map` |
| Chronicle, live: the realm's history, newest first, a day at a time (60 entries a page, with older pages behind it) | `/worlds/:worldID/chronicle` |
| Sessions: whether the realm is open now, and its coming and past sessions, as the mod's `Realm` config schedules them. The tab appears on every page of a realm that keeps a schedule, with how long the running session has left ("Sessions 2h"). Times are in the realm's own time zone. | `/worlds/:worldID/sessions` |

**Live updates.** Each page opens one stream (`/worlds/:worldID/live/players[/:username]`) with `data-init="@get(...)"`. When a batch is stored, the ingest handler tells an in-process hub (`internal/live`) which players changed, and the stats projector tells it again once it has projected the batch's events (projectors poll every 2 seconds). Each open stream then re-renders its live fragment from Postgres, and Datastar morphs it in by element id. A stream renders at most once a second, plus every 10s regardless, so a player who stops sending snapshots drops offline without any other activity.

**Online status and time played come from snapshots,** not join/leave events, which can be missed. A player is online if they sent a snapshot (or joined) in the last 30s with no leave after it. Time played is the number of stored snapshot minutes.

**Accolades** are titles held by the world's best at something, defined in `internal/accolades` and computed only from stats already collected (no extra game events). They are Wayfarer (farthest travelled), Builder (blocks placed and broken), Ruthless (adventurers slain), Hunter (animals slain), Paladin (drifters and other monsters slain), Farmer (crops harvested), Miner (ore mined), Delver (deepest Y reached), Mountaineer (highest Y reached), Northerner and Southerner (farthest north and south reached in the overworld; north is -Z, shown as blocks north or south of the world's spawn once a `server_start` has supplied it), Devoted (time played), Herald (messages sent), and two gently mocking ones listed last so they never displace a better title beside a name: Ill-Fated (most deaths) and Fickle (most distinct factions joined, counted from `player_group_history`).

Each title has a minimum (`Minimum` in its definition), in the same figure the Accolades page shows: a count, blocks, hours, a Y, or blocks north or south of spawn. Below it a player is neither champion nor runner-up, and an unclaimed title says what it needs. The minimums aim for no title in a world's first 15 minutes, when the first player to wander about would otherwise take most of them, and every title by the end of its first hour or so:

| Title | Minimum | Title | Minimum |
|---|---|---|---|
| Wayfarer | 4,000 blocks | Delver | Y 80 or lower |
| Builder | 300 blocks | Mountaineer | Y 160 or higher |
| Ruthless | 1 adventurer | Northerner | 1,000 blocks north of spawn |
| Hunter | 5 animals | Southerner | 1,000 blocks south of spawn |
| Paladin | 3 monsters | Devoted | 1 hour |
| Farmer | 8 crops | Herald | 25 messages |
| Miner | 5 ore | Ill-Fated | 3 deaths |
| | | Fickle | 2 factions |

Ruthless and Fickle don't follow the hour: player kills and faction changes come when they come. Northerner and Southerner can't be claimed until a `server_start` has told the site where spawn is.

- **Order matters.** The order of `accolades.Definitions` decides which title appears beside a player's name in lists when they hold several. Their own page and the Accolades page show all of them.
- **Ties** go to whoever arrived in the world first, so a newcomer has to beat a record, not just match it.
- **Travel** is the horizontal distance between consecutive stored minutes. Steps across an offline gap, into another dimension, or longer than 1,500 blocks (a teleport or respawn) are dropped.
- **Monsters and animals** are told apart by creature code (see `accolades.Query`); straw dummies, armour stands and boats count as neither.
- **Standings are cached for 5 seconds per world,** so every list and stream shares one set of aggregate queries rather than running them on each render.

**The Chronicle** tells a world's history: its founding, arrivals, deaths (by creature, fall, drowning, fire, hunger, poison, or another player's hand), factions founded and joined, titles changing hands, and milestones (10, 25, 50, 100… hours played; 1,000, 10,000… blocks placed). Each entry gets a game-icons.net icon and a sentence picked from a few phrasings (by a hash of the entry, so it always reads the same).

- **It is a projection of the world event log.** Several [Monotonic](https://github.com/jaksonkallio/monotonic) projectors in `internal/chronicle` each read the event types they tell and write into `chronicle_entries`, under deterministic keys (`death:<event_id>`, `founded:<group_uid>`, `hours:<player_uid>:100`…), each owning its own entry kinds. Their cursors live in Monotonic's `projector_state` table, committed with the entries. Changing how one derives entries only needs its version bumped in `projectors.go`; on startup that projector, and only that one, is truncated and replays the log.
- **Firsts need no state.** The first entry stored under a key wins, so a world begins at its first event, a player arrives at the first event that names them (`player-first-joined`, when this service saw it), and a faction's founder is its first `faction-joined`. Facts are never revised: a late, older event doesn't move an arrival earlier.
- **Milestones.** Blocks placed are totalled by the milestones projector itself (`chronicle_block_totals`), and a threshold is told at the minute it was crossed. Hours played come from snapshots, which aren't events, so the playtime judge counts them and appends a `playtime-reached` event once per milestone (remembering them in `playtime_milestones`).
- **Titles are judged, then logged.** Who held each accolade is decided by recomputing the standings (from the stats projection) as they were at fixed checkpoints (every 10 minutes on the clock, for intervals in which anyone was online), each judged 2 minutes after it passes so late batches have arrived and been projected. The judge appends a `title-changed` event for every change of hands, and remembers the holders in `title_judging`, in the same transaction. Judging three weeks of history takes about 20 seconds. Two players trading a title back and forth are told once: after one takes it from the other, their further exchanges of it are still logged, but go unchronicled for 6 hours.
- **It runs on its own goroutines:** projectors poll the log every 2 seconds, so new deaths, arrivals and memberships appear within moments; titles within about 13 minutes. Open Chronicle pages update live.
- **Not chronicled (yet):** leaving a faction (it is in the log, as `faction-left`), renaming one, and anything else that isn't an event.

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
-- The log is append-only in production; this is for a dev database. Forgetting every projector's
-- version rebuilds every projection from what's left of the log on the next start, and
-- forgetting the judges' memory has them judge again.
DELETE FROM events WHERE payload->>'player_uid' LIKE 'devseed-%' OR payload->>'event_id' LIKE 'devseed-%';
DELETE FROM projector_versions;
DELETE FROM title_judging;
DELETE FROM playtime_milestones;
DELETE FROM player_group_members WHERE player_uid LIKE 'devseed-%';
DELETE FROM player_groups g WHERE NOT EXISTS (SELECT 1 FROM player_group_members m WHERE m.world_id = g.world_id AND m.group_uid = g.group_uid);
DELETE FROM player_snapshots WHERE player_uid LIKE 'devseed-%';
DELETE FROM world_players WHERE player_uid LIKE 'devseed-%';
DELETE FROM players WHERE player_uid LIKE 'devseed-%';
DELETE FROM ingested_events WHERE event_id LIKE 'devseed-%';
COMMIT;
```

## Data model

Every stat is namespaced by **world**: one playthrough, i.e. one fresh save. `world_id` is the savegame's own UUID, sent by the mod, so resetting a server starts a new world automatically and the old world's stats stay as they were. `server_id` (the mod's `ServerId` setting) groups the worlds one server has run over time. One instance of this service can take events from any number of servers at once.

There are three kinds of table: the **event log**, which is the source of truth for history; **state**, which ingest keeps current in the same transaction that appends a batch's events; and **projections**, which projectors derive from the log and can rebuild at any time.

**The event log** is Monotonic's `events` table. Everything that happens in a world is an event on the `world` aggregate whose id is the world id, with a JSON payload (types and payloads in `internal/events`):

| Event | From | Payload highlights |
|---|---|---|
| `server-started`, `server-stopped` | `server_start`, `server_stop` | game version, world name, seed, spawn |
| `player-first-joined` | `player_first_join` | the game's own word that this is the player's first visit to the save |
| `player-joined`, `player-left`, `player-respawned` | `player_join`, `player_leave`, `player_respawn` | role; leave reason and session length |
| `player-died` | `player_death` | damage source and type, killer player or creature, position |
| `creature-killed` | `creature_killed` | creature code, damage |
| `chat-message-sent` | `chat_message` | channel and length, never the text |
| `blocks-placed`, `blocks-broken` | `block_placed`, `block_broken` | one per player per batch: counts per minute and block code |
| `faction-joined`, `faction-left` | the `groups` list in snapshots | a membership appearing in, or gone from, the player's latest snapshot |
| `title-changed` | the title judge | accolade, new and previous holder, checkpoint |
| `playtime-reached` | the playtime judge | hours, when reached |

Every event has the reported event's `at` (game server time); the log's own order is the order events were appended. `realm_schedule` and `player_snapshot` are not events: they're state.

| Table | Kind | Contents |
|---|---|---|
| `worlds` | state | One row per world. `label` is the realm's name ("December 2026"), from the mod's `Realm.Name`; the site shows it in place of the save's name. `world_name`, `seed` and `spawn_x`/`spawn_z` come from the latest `server_start`; the spawn is what the in-game HUD measures coordinates from. |
| `players`, `world_players` | state | Players are global (latest name wins); `world_players` records who played in which world, and when they were first and last seen. |
| `player_snapshots` | state (gauges) | Timeseries of sampled player state (position, health, saturation and game mode) at one row per player per minute. The mod samples every 5s, and only the latest sample in each minute is kept. `bucket` is the minute and `captured_at` is the real time of the kept sample. |
| `player_groups`, `player_group_members` | state | Vintage Story player groups, shown as factions, and who is in them with their level (`owner` is the leader, `op` an officer, or `member`). Mirrored from the `groups` list in each player's latest snapshot: a newer snapshot replaces the player's memberships (appending `faction-joined` and `faction-left` events for the difference), an older one arriving late is ignored (`world_players.groups_observed_at`), and a snapshot without the field leaves them alone. Offline players keep their last known memberships. `player_groups` also holds each faction's heraldry (`primary_color`, `secondary_color`, `crest`, `motto`), set in game with `/faction` and mirrored the same way: the newest snapshot wins, and NULL means unset. Colours and crests are stored as names from `internal/factions/heraldry.json`, which the mod embeds too; the site resolves them and ignores unknown names, so a colour can be retuned there without touching any save. |
| `realm_schedules`, `realm_sessions` | state | The realm's schedule as the mod last reported it (`realm_schedule`), and its sessions. Each report replaces the running and coming sessions and leaves past ones, so `realm_sessions` keeps the realm's history of sessions. |
| `title_judging`, `playtime_milestones` | state | The judges' memory, written with the events they append. |
| `ingested_events` | bookkeeping | Every accepted event id (see below). |
| `player_action_counts` | projection (`stats`) | Per-minute counts (matching `player_snapshots`; use `date_trunc` for coarser views) of `block_broken`, `block_placed`, `creature_killed` and `chat_message`, per player, per `subject` (block or creature code; `''` for chat). |
| `player_joins`, `player_leaves`, `player_deaths` | projection (`stats`) | One row per event. PvP kills are the `player_deaths` rows with `killer_player_uid` set. |
| `player_group_history` | projection (`stats`) | Every faction each player has ever joined, at the first join. Feeds the Fickle accolade and "member since". |
| `chronicle_entries`, `chronicle_block_totals` | projection (`chronicle-*`) | The Chronicle (see above), and the milestones projector's running totals. |

`projector_state` (Monotonic's) holds each projector's cursor, and `projector_versions` the version of its logic; delete a projector's row in the latter to have its tables truncated and rebuilt from the log on the next start. A new read model is a new projector: it starts from the beginning of the log, so it covers all of history from the moment it's added.

**Idempotency.** The mod delivers at least once, because it resends a batch whose response it didn't get, and nothing in the log deduplicates. Each batch therefore claims its event ids in `ingested_events` first, and writes state and appends events only for the ones that weren't already there, all in one transaction (Monotonic's `AppendNextTx`, last, since it holds the log's global lock until commit). `ingested_events` can be pruned after a few days if it grows large, since the mod never retries for that long.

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
