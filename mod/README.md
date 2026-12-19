# Realmkeeper mod

Notes for working on the mod. Installing it, its settings and its commands are in the [main README](../README.md#setting-up-the-mod).

A server-only Vintage Story mod: it hooks game events, queues them, and POSTs them in batches to the site (`../web`). It also enforces the realm's sessions and exile, and lets faction leaders set heraldry with `/faction`.

## Layout

| Path | What's there |
|---|---|
| `src/RealmkeeperModSystem.cs` | Entry point: loads `ModConfig/realmkeeper.json`, wires everything up, registers `/realmkeeper` |
| `src/RealmkeeperConfig.cs`, `src/Sessions/RealmConfig.cs` | The settings file's shape and defaults. `Sanitize()` clamps bad values rather than failing. |
| `src/Events/` | `EventHooks` turns game events into `GameEvent`s for the sink |
| `src/Transport/EventSink.cs` | The queue and the background sender. See [Delivery](#delivery). |
| `src/Sessions/` | `RealmSchedule` and `SessionSchedule` work out session windows and exile return times with no game types, so they're unit tested. `SessionGate` applies them in game: refusing joins, warnings, closing-time kicks, exile, `/realm`. `ExileStore` keeps deaths in the world save. |
| `src/Factions/` | `/faction` commands, the heraldry set, and `FactionStyleStore` (the world save) |
| `tests/` | xunit tests for the schedule logic |

## Building and testing

Requires the .NET 10 SDK and a Vintage Story 1.22.7+ install. The mod compiles against `VintagestoryAPI.dll` and `VintagestoryLib.dll` (the latter for the disconnect workaround below).

```sh
export VINTAGE_STORY=/path/to/vintagestory   # folder containing VintagestoryAPI.dll and VintagestoryLib.dll
cd mod
dotnet build -c Release                     # -> dist/realmkeeper_<version>.zip
dotnet test tests
```

To try the mod on a real server without installing anything, `compose.dev.yaml` at the repo root builds it into a dedicated server image, alongside the site. See [the whole stack in Docker](../web/README.md#the-whole-stack-in-docker).

`modinfo.json` declares 1.22.7 as the minimum game version, so an older server reports the mod as needing a newer game instead of failing in some less obvious way.

## Versions and releases

The mod's version lives in one place, `"version"` in `modinfo.json`. The game reads it from there, and the build takes it from there for the assembly and the zip's name. It's bumped by hand, since only a person can judge whether a change is a fix or a feature, but CI makes sure it isn't forgotten:

- **On a pull request** that changes anything that goes into the zip (`src/`, `modinfo.json`, `Realmkeeper.csproj`, or `web/internal/factions/heraldry.json`, which the mod embeds), the **Mod version** check fails unless the version has gone up. Changes to docs and tests don't count.
- **On merge to `main`**, a new version is released automatically: the **Mod release** job publishes a GitHub release `mod-v<version>` with `realmkeeper_<version>.zip` attached. Pushes that don't change the version leave the releases alone.

## Sessions and exile

- **An invalid `Realm` leaves the realm open.** An unknown time zone or a day that doesn't exist is logged, and nothing is enforced, so a typo can't lock everyone out. With no schedules and no bounds (the default) nothing is enforced either.
- **The mod enforces the schedule itself,** so it holds whether or not the site is reachable. It reports the schedule to the site at startup and hourly as `realm_schedule`.
- **Exile keeps only when each player died,** in the world save (key `realmkeeper:exiles`). When they may return is worked out from that and the schedule (`RealmSchedule.ExileEndsAt`), so a changed schedule or `ExileDuration` applies to exiles already running, and a new world starts with none.
- **The `joinanytime` privilege** bypasses both the schedule and exile. Admins have it automatically.
- **Closing-time kicks only apply to players in the `Playing` state.** A player still joining when a session ends would otherwise be sent away with the session-end message, racing the join check.
- **Disconnect messages go through `ServerMain.DisconnectPlayer`.** `IServerPlayer.Disconnect(message)` shows its message only to other players and the log, and the player being sent away sees "unknown". The internal method takes a message for each. If the game's internals change, `SessionGate` falls back to the API, so the player is still sent away.
- **Time zones on NixOS:** .NET needs `TZDIR` set (e.g. to `/etc/zoneinfo`) to find the zone database.

## Faction heraldry

Colours and crests come from a fixed set in `web/internal/factions/heraldry.json`, which the mod embeds at build time; the site embeds the same file, so the names always agree. Choices are stored by name in the world save (key `realmkeeper:factions`), so they belong to that world, and are sent in each `player_snapshot`'s `groups`. Only a group's owner can change them, since the game server already knows who is speaking and who leads which group.

## Delivery

- Game event handlers only build a small object and enqueue it. A background task does all HTTP.
- Failed sends (network errors, 5xx, 408, 429) are retried with exponential backoff (up to 60s), and newer events stay queued behind them. Other 4xx responses drop the batch, since a retry would fail the same way.
- Delivery is at-least-once. **The backend should de-duplicate on `events[].id`.**
- On shutdown the mod makes one final flush attempt, capped at 5s.
- Any 2xx response counts as success.
- With no `Endpoint` (dry-run), batches are summarized in the server log instead. `LogPayloads` logs the full JSON of each.

## Wire format

`POST <Endpoint>` with `Content-Type: application/json` and `Authorization: Bearer <ApiKey>`:

```json
{
  "schema_version": 1,
  "server_id": "my-server",
  "world_id": "3f1c…",
  "mod_version": "0.1.0",
  "sent_at": "2026-12-09T20:15:03.123Z",
  "events": [
    {
      "id": "9b2e5c0d4f6a4c1e8a7b3d2f1e0c9b8a",
      "type": "block_placed",
      "occurred_at": "2026-12-09T20:15:01.456Z",
      "game_time": { "total_days": 12.4375, "year": 0, "month": 5, "day_of_year": 132, "hour_of_day": 10.5 },
      "player": { "uid": "abc123…", "name": "Steve" },
      "position": { "x": 512010, "y": 112, "z": 511987, "dimension": 0 },
      "data": { "block_code": "game:cobblestone-granite", "replaced_block_code": null }
    }
  ]
}
```

Notes:
- `server_id` falls back to the world's savegame id when `ServerId` isn't set.
- `id` is unique per event. `occurred_at` is real UTC time and `game_time` is the in-game calendar.
- `position` uses absolute world coordinates. The in-game HUD shows coordinates relative to the map centre (`map_size / 2` from `server_start`). For player events it is the player's position, and for block or kill events it is where the block or victim was.
- Fields with null values may be left out. `world_id` changes when the world is reset, which makes it usable as a "season" key.

### Event types

| `type` | `player` | `data` fields |
|---|---|---|
| `server_start` | none | `game_version`, `world_name`, `seed`, `map_size` `[x,y,z]`, `default_spawn` |
| `server_stop` | none | none. A `player_leave` with reason `server_stop` is sent first for everyone online. |
| `player_first_join` | ✓ | none. Sent the first time a player ever joins this world. |
| `player_join` | ✓ | `role` |
| `player_leave` | ✓ | `reason` (`disconnect`, `server_stop`, `session_end` when a session ended, or `exiled` when sent away after dying), `session_seconds`. A player turned away at the door gets no `player_join` or `player_leave`. |
| `player_respawn` | ✓ | none |
| `player_death` | victim | `damage_source`, `damage_type`, `pvp` (bool), `killer_entity_code`?, `killer_player` `{uid,name}`?, `source_entity_code`? (a projectile etc.) |
| `creature_killed` | killer | `entity_code`, `entity_id`, `damage_source`, `damage_type`, `source_entity_code`? |
| `block_placed` | ✓ | `block_code`, `replaced_block_code` |
| `block_broken` | ✓ | `block_code`, `held_item_code` (whatever was in hand, not necessarily a tool) |
| `chat_message` | ✓ | `channel_id`, `length`, `message` (only with `IncludeChatContent`). Both are for the typed text only, without the game's `<strong>Name:</strong>` prefix. |
| `player_snapshot` | ✓ | `game_mode`, `health`, `max_health`, `saturation`, `groups` (every `PlayerSnapshotIntervalSeconds`; the backend keeps only the latest per player per minute). `groups` is the player's current group memberships, `[{"uid": 3, "name": "The Iron Pact", "level": "owner", "primary_color": "gules", "secondary_color": "or", "crest": "swords", "motto": "Steel before silver"}]`, where `level` is `owner`, `op` or `member`, and the heraldry fields (set with `/faction`) are omitted when unset. It's an empty list when the player is in no group. |
| `realm_schedule` | none | Sent at startup and hourly. `realm` (the configured name, or null), `enforced` (false when there's no schedule or it's invalid), `time_zone`, `starts_at`, `ends_at`, `schedules` `[{"days_of_week": ["MON", "TUE"], "days_of_month": [], "at": "19:00", "duration_minutes": 240, "description": "Mondays and Tuesdays at 7:00 PM"}]`, and `sessions` `[{"starts_at": …, "ends_at": …}]`: the running and coming sessions for the next six weeks, merged and cut to the bounds. Fields after `enforced` are omitted when the config is invalid. |

`damage_source` and `damage_type` are the game's `EnumDamageSource` and `EnumDamageType` names (`Player`, `Entity`, `Fall`, `Drown`, …; `BluntAttack`, `PiercingAttack`, `Fire`, …). Block, item and entity codes are full asset codes such as `game:rock-granite` or `game:wolf-male`.
