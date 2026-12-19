# Realmkeeper
Adds a new interface for Vintage Story multiplayer worlds for better community building and roleplay. A server mod records what players do, and a site shows live stats, factions, accolades, and a chronicle of the realm. The server mod also adds configurable session schedules, player death exile durations, and other features.

## Screenshots

**Adventurers:** everyone in the realm by faction, who's online, and their titles.

![The Adventurers page: four factions with their heraldry, nine adventurers online with their health and hunger, and titles such as Builder and Hunter](screenshots/adventurers.png)

**An adventurer's page:** their stats, titles and vitals over the last hour.

![Aldric_Stone's page: leader of the Iron Pact and the realm's Builder, with time played, blocks broken and placed, creatures and players slain, and charts of health and satiety](screenshots/player.png)

**The map:** where everyone is right now, in their faction's colours, with trails of where they've been.

![The live map: adventurers in four faction colours around their territories, with dotted trails, the spawn point, a compass and a scale bar](screenshots/map.png)

**Accolades:** titles held by whoever leads, with the runner-up close behind. Each has a minimum to reach first, so a title means something.

![The Accolades page: Wayfarer, Builder, Ruthless, Hunter, Paladin, Farmer, Miner, Delver, Mountaineer and more, each with its holder and runner-up](screenshots/accolades.png)

**The Chronicle:** the realm's history, told as it happened.

![The Chronicle on the realm's first day: arrivals, factions founded and joined under their banners, titles changing hands, and deaths](screenshots/chronicle.png)

**Sessions:** when the realm is open, and how long the current session has left.

![The Sessions page: open until 10 PM, with the coming sessions on weekday evenings and all day on Fridays and Saturdays](screenshots/sessions.png)

**Realms:** the current realm, and the ones before it.

![The home page: The Long Winter as the current realm, and Kivenranta as a realm of old](screenshots/realms.png)

## Features

- **Adventurers, live:** everyone who has played the realm, grouped by faction, with who's online right now, their health and hunger, play time, and when they were last seen.
- **Player pages:** each adventurer's stats, live vitals charts, playtime heatmap, and accolades.
- **Factions with heraldry:** Vintage Story player groups become factions. Their leaders choose colours, a crest and a motto in game with `/faction`, and the site draws them as shields.
- **Accolades:** titles such as Builder, Ruthless and Wayfarer based on stats. Update live as a new adventurer takes the lead.
- **Live map:** where online adventurers are, in their faction's colours, with short trails of where they've just been.
- **The Chronicle:** the realm's history told as a story: arrivals, deaths, factions founded and joined, titles changing hands, and milestones. It can also be posted to a Discord channel or any webhook.
- **Session schedules:** open the server only at set times ("Mondays and Tuesdays at 7 PM for 4 hours"), within optional start and end dates. Players are warned before a session ends and told when the next one starts.
- **Exile:** players who die must sit out a configurable amount of session time. Admins can pardon.
- **Realms of old:** when you start a new world, the old world's stats stay on the site as a past realm indefinitely.
- **Server-side only:** players install nothing. If the site is down, the mod queues its reports and sends later.

## How it fits together

```mermaid
flowchart LR
    players["players"] -->|join| server["Vintage Story server<br/>+ Realmkeeper mod"]
    server -->|"writes stats"| site["Realmkeeper site"]
    site <-->|stores stats in| db[("database")]
    viewers["web browser"] -->|"view"| site
    site -.->|"optional: posts Chronicle feed"| discord["Discord channel"]
    site -.->|"optional: posts Chronicle feed"| generic_webhook["generic webhook"]
```

There are two parts to run:

- **The mod** goes on your Vintage Story server. It watches what players do and sends data to the site. It's server-side only: players don't install anything.
- **The site** is a small program with its own database. It stores the stats that the mod sends. It shows a webpage that anyone can visit to see adventurers, accolades, chronicle feed, etc. It can run on the same machine as the game server or a different one.

## Setting up the site

There are two ways to run it. Most people should use **Docker Compose**. If your server runs NixOS, use the **NixOS module** instead.

### Option 1: With Docker Compose

You need [Docker](https://docs.docker.com/engine/install/) installed (Docker Desktop on Windows or Mac). Docker Compose comes with it.

1. Make a folder for the site, and download [`compose.yaml`](compose.yaml) into it:

   ```sh
   mkdir realmkeeper && cd realmkeeper
   curl -O https://raw.githubusercontent.com/jaksonkallio/realmkeeper/main/compose.yaml
   ```

2. Open `compose.yaml` in a text editor and change two things:
   - `REALMKEEPER_API_KEY`: generate a long random secret, like a password. The mod will send it with every report, so nobody else can send made-up stats to your site. You'll put the same value in the mod's config.
   - `TZ`: the time zone to show times in, e.g. `America/New_York` or `Europe/London`.

3. Start it:

   ```sh
   docker compose up -d
   ```

4. Open http://localhost:8080 (or `http://<that machine's IP>:8080` from another computer). It will say no realms are recorded yet, until the mod reports in.

The stats are kept in a Docker volume, so they survive restarts and updates. `docker compose down -v` would delete them.

### Option 2: With NixOS

The repository is a Nix flake with a NixOS module. Add it to your system flake's inputs and turn it on:

```nix
# flake.nix
inputs.realmkeeper = {
  url = "github:jaksonkallio/realmkeeper";
  inputs.nixpkgs.follows = "nixpkgs";
};
```

```nix
# configuration.nix (with `inputs` passed in as a module argument)
{
  imports = [ inputs.realmkeeper.nixosModules.default ];

  services.realmkeeper-web = {
    enable = true;
    # A file containing REALMKEEPER_API_KEY=<a long random secret>. Keep it out of the Nix store.
    environmentFile = "/run/secrets/realmkeeper.env";
    timeZone = "America/Chicago";
    # To reach it from other machines without a reverse proxy in front:
    # address = "0.0.0.0";
    # openFirewall = true;
  };
}
```

It sets up its own PostgreSQL database on the same machine, with no password to manage, and runs as its own sandboxed user. By default it only listens on `127.0.0.1:8080`, for a reverse proxy such as Caddy or nginx to put in front.

| Option | What it does |
|---|---|
| `enable` | Run the site. |
| `environmentFile` | A file of secret settings, such as `REALMKEEPER_API_KEY=…` or `DATABASE_URL=…`. Give it as a string, not a Nix path, which would be copied into the world-readable Nix store. It can stay readable by root alone. |
| `timeZone` | The time zone the site shows times in. Default: the system's `time.timeZone`. |
| `address`, `port` | Where to listen. Default: `127.0.0.1` and `8080`. |
| `openFirewall` | Open the port in the firewall. Default: `false`. |
| `publicUrl` | The address people use to reach the site (`REALMKEEPER_PUBLIC_URL`). |
| `webhooksFile` | The [Chronicle webhooks](#chronicle-webhooks) file, as a string like `environmentFile`. |
| `database.createLocally` | Run PostgreSQL on this machine for the site. Default: `true`. Turn it off to use a database elsewhere, and set `DATABASE_URL` in `environmentFile`. |
| `database.url` | The database's address, when it isn't created locally and the address holds no password. |
| `debug` | Log a line for every batch of reports. |
| `package` | The realmkeeper-web package to run. |

### Site settings

Both ways take the same settings, as environment variables. In `compose.yaml` they go under `environment:`; on NixOS, use the module's options or `environmentFile`.

| Setting | What it does |
|---|---|
| `REALMKEEPER_API_KEY` | The secret the mod must send. Strongly recommended. Without it, anyone who can reach the site can send it stats. |
| `TZ` | The time zone the site shows times in (`timeZone` on NixOS). |
| `REALMKEEPER_PUBLIC_URL` | The address people use to reach the site, e.g. `https://realmkeeper.example.com`. Only needed for links in Discord messages. |
| `REALMKEEPER_WEBHOOKS_FILE` | A file listing Discord channels (or other webhooks) to post Chronicle news to. See [Chronicle webhooks](#chronicle-webhooks). |
| `DATABASE_URL` | Where the database is. Already set up for you by both. |
| `LISTEN_ADDR` | The address and port to listen on. Default: `:8080`, every address on port 8080. |
| `DEBUG` | Any value logs a line for every batch of reports. |

The site is a normal website on port 8080. People on the LAN can visit `http://<IP address>:8080`. To share it over the internet, you can forward that port on your router, but you should also use a reverse proxy in front like [nginx](https://nginx.org/), [Traefik](https://doc.traefik.io/traefik/getting-started/), or [Caddy](https://caddyserver.com) in order to use HTTPS.

### Chronicle webhooks

The site can post new Chronicle entries to a Discord channel, or to anything else that takes JSON. List the webhooks in a file:

```json
{"webhooks": [
  {"name": "discord", "format": "discord", "url": "https://discord.com/api/webhooks/<id>/<token>",
   "servers": ["my-server"], "kinds": ["slain", "accolade_claimed", "faction_founded"]},
  {"name": "bot", "format": "json", "url": "https://example.com/realmkeeper", "secret": "<random string>"}
]}
```

Then point the site at it:
- **Docker Compose:** save it as `webhooks.json` beside `compose.yaml`. Under the `realmkeeper` service, add `volumes: ["./webhooks.json:/etc/realmkeeper/webhooks.json:ro"]`, and add `REALMKEEPER_WEBHOOKS_FILE: /etc/realmkeeper/webhooks.json` under its `environment:`. The site runs as an unprivileged user inside the container, so the file must be readable by everyone on the machine (`chmod 644 webhooks.json`).
- **NixOS:** set `webhooksFile` to the file's path, as a string. The site reads it as root, so it can stay readable by root alone.

A webhook URL lets anyone who has it post to your channel, so don't share the file or commit it anywhere.

| Field | What it does |
|---|---|
| `name` | Names the webhook in the site's logs (its URL never appears there). Default: `webhook 1`, `webhook 2`… |
| `url` | Where to post. For Discord, the channel's webhook URL: channel settings → Integrations → Webhooks. |
| `format` | `discord`, or `json` for anything else (below). |
| `servers` | Only entries from these servers (the mod's `ServerId`, so a webhook follows a server across world resets). Empty or left out: all. |
| `kinds` | Only these kinds of entry: `world_begun`, `arrived`, `died`, `slain`, `faction_founded`, `faction_joined`, `accolade_claimed`, `milestone`. Empty or left out: all. |
| `username` | Discord only: who the messages appear to come from. Default: `The Chronicle`. |
| `secret` | JSON only: signs each message (below). |

**Only news is posted.** The webhook gets entries as they happen, never the Chronicle's history, and only those from the last 5 minutes, so reports the mod held while the site was down don't flood the channel when they arrive. Posting is best-effort: if the channel can't be reached for long, some entries won't be posted. The Chronicle on the site always has everything.

**The JSON format.** Each post is a batch of up to 10 entries:

```json
{"world": {"id": "<world uuid>", "server_id": "my-server", "name": "The Long Winter", "url": "https://…/worlds/…/chronicle"},
 "entries": [{"key": "death:<event id>", "kind": "slain", "occurred_at": "2026-12-10T17:06:13Z",
              "text": "Aldric_Stone struck down Nyx_Thorn.", "icon": "bloody-sword", "emoji": "⚔️",
              "player": {"uid": "…", "name": "Nyx_Thorn", "url": "https://…"},
              "other_player": {"uid": "…", "name": "Aldric_Stone", "url": "https://…"}}]}
```

- `key` is unique within the world and never changes, so a receiver can use it to drop duplicates.
- `player` is who the entry is about. `other_player` is a killer or a title's previous holder.
- These fields appear only when they have a value: `note` (e.g. the value a title was won with), `faction` (`{"uid", "name", "url"}`, on faction entries), `subject`, `detail` and `value`.
- Links are only included when `REALMKEEPER_PUBLIC_URL` is set.
- With a `secret`, requests carry `X-Realmkeeper-Timestamp` (Unix seconds) and `X-Realmkeeper-Signature: sha256=<hex>`. The signature is the HMAC-SHA256, keyed by the secret, of the timestamp, a `.`, and the raw body. Check it with a constant-time comparison, and reject old timestamps to stop replays.

## Setting up the mod

You need a Vintage Story **1.22.7 or newer** dedicated server.

1. Download the newest `realmkeeper_<version>.zip` from this repository's [Releases](https://github.com/jaksonkallio/realmkeeper/releases), under the latest `mod-v…` release.
2. Put the zip, as it is, in your server's `Mods` folder.
3. Start the server once. The mod creates its settings file, `ModConfig/realmkeeper.json`, in the server's data folder, and runs in "dry-run" mode: it only writes to the server log until you tell it where the site is.
4. Stop the server, edit `ModConfig/realmkeeper.json` (see [Mod settings](#mod-settings) below), and start it again.

To check it's working, type `/realmkeeper status` in the server console: it shows how many reports have been sent. The site's front page should then show your world.

### Mod settings

All of the mod's settings live in `ModConfig/realmkeeper.json`. Here's a full example: a server for the month of December, open on Monday and Tuesday evenings and Saturday afternoons, where dying costs an hour of play. Only `Endpoint`, `ApiKey` and `ServerId` are needed to get started; everything else can stay at its default.

```json
{
  "Endpoint": "http://localhost:8080/api/v1/events",
  "ApiKey": "the same secret as REALMKEEPER_API_KEY on the site",
  "ServerId": "my-server",
  "FlushIntervalSeconds": 5,
  "MaxBatchSize": 500,
  "MaxQueueSize": 50000,
  "RequestTimeoutSeconds": 10,
  "PlayerSnapshotIntervalSeconds": 5,
  "IncludeChatContent": false,
  "LogPayloads": false,
  "DisabledEvents": [],
  "Realm": {
    "Name": "December 2026",
    "TimeZone": "America/Chicago",
    "Start": "2026-12-01",
    "End": "2027-01-01",
    "Schedules": [
      { "DaysOfWeek": ["MON", "TUE"], "At": "19:00", "Duration": "4h" },
      { "DaysOfWeek": ["SAT"], "At": "15:00", "Duration": "8h" }
    ],
    "WarnMinutesBefore": [60, 15, 5, 1],
    "ExileDuration": "1h"
  }
}
```

| Setting | What it does |
|---|---|
| `Endpoint` | The site's address with `/api/v1/events` on the end. Use `localhost` if the site runs on the same machine as the game server, or the site machine's IP address if not, e.g. `http://192.168.1.20:8080/api/v1/events`. Empty means dry-run: nothing is sent. |
| `ApiKey` | Must match the site's `REALMKEEPER_API_KEY` exactly. |
| `ServerId` | Any name for your server. It ties your worlds together, so the stats of a world you reset stay listed as an older realm of the same server. |
| `FlushIntervalSeconds` | How often, in seconds, the mod sends what it has recorded. Default: 5. |
| `MaxBatchSize` | The most reports sent at once. Default: 500. |
| `MaxQueueSize` | How many reports to hold while the site can't be reached. Past this, the oldest are dropped. Default: 50000. |
| `RequestTimeoutSeconds` | How long to wait for the site to answer. Default: 10. |
| `PlayerSnapshotIntervalSeconds` | How often, in seconds, to report where online players are and their health and hunger, for the live map and vitals. `0` turns it off. Default: 5. |
| `IncludeChatContent` | Send what players say in chat, not just how much they say. Default: `false`. |
| `LogPayloads` | Write every report to the server log, for debugging. Default: `false`. |
| `DisabledEvents` | Kinds of report not to send, e.g. `["chat_message"]`. |
| `Realm` | The realm's name, when it's open, and exile. Leave it out and the server is always open, with no exile. |
| `Realm.Name` | The realm's name, shown on the site instead of the world's name. |
| `Realm.TimeZone` | The time zone the schedule is written in, e.g. `America/Chicago`. Default: `UTC`. |
| `Realm.Start`, `Realm.End` | No sessions before `Start` or after `End`; a session that would run past `End` is cut short. Both are optional. Either a date (`2026-12-01`, meaning midnight) or a date and time (`2026-12-01T19:00`). `End` isn't included: `2027-01-01` means the realm runs through December 31. |
| `Realm.Schedules` | When sessions run. Each has days (`DaysOfWeek` like `"MON"` or `"Monday"`, and/or `DaysOfMonth` like `29`; with neither, every day), a start time `At` in 24-hour time, and a `Duration` like `"4h"`, `"90m"` or `"1h30m"`. For two sessions on the same day, add two schedules. With no schedules, the server is always open. |
| `Realm.WarnMinutesBefore` | When to warn players before a session ends, in minutes. `[]` turns warnings off. Default: 60, 15, 5 and 1. |
| `Realm.ExileDuration` | How long a player who dies must stay away, counting only time the server is open, so an exile can't be skipped by waiting for the next session. Empty means no exile. |

Outside a session, players who try to join are told when the next one starts, and anyone online is sent away when it ends. Every death counts toward exile: other players, creatures, falls, hunger. Admins can always join, and aren't exiled; other roles can be given the same freedom with the `joinanytime` privilege. If the `Realm` settings have a mistake, such as an unknown time zone, the server log says what's wrong and the server stays open, so a typo can't lock everyone out.

### Commands

Every command works the same way: on its own it only shows things (the choices, or what's set now), and with a value it changes them. `none` clears a value.

| Command | Who | What it does |
|---|---|---|
| `/realm` | anyone | Whether the realm is open, its next sessions, and the exile for dying |
| `/faction` | anyone | Show your factions' heraldry (also `/faction show`) |
| `/faction colors` | anyone | List the colours |
| `/faction colors <primary> <secondary>` | faction leader | Set the faction's colours (`/faction colors none` clears them) |
| `/faction crest` | anyone | List the crests |
| `/faction crest <name>` | faction leader | Set the crest (`/faction crest none` clears it) |
| `/faction motto` | anyone | Show your factions' mottos |
| `/faction motto <text>` | faction leader | Set a motto of up to 80 characters (`/faction motto none` clears it) |
| `/faction choose` | leader of several | Show which faction the commands above change |
| `/faction choose <faction name>` | leader of several | Choose which faction the commands above change |
| `/realmkeeper` | admin | Where reports go, how many have been sent or are waiting, and the last error (also `/realmkeeper status`) |
| `/realmkeeper flush` | admin | Send waiting reports now |
| `/realmkeeper pardon` | admin | Who's in exile, and until when |
| `/realmkeeper pardon <player>` | admin | End a player's exile early, e.g. after a death to a glitch. Works while they're offline. |

A faction is a Vintage Story player group, and its leader is the group's owner.

The crests a leader can choose with `/faction crest <name>`, shown here in a few of the colour pairings:

![Every faction crest on a shield with its name: swords, fleur, tower, horse, hammers, anchor, scales, sun, moon, star, cross, snowflake, clover, rose, heart, skull, banner, trident, pick, gear, alembic, chains, orb, knot, quatrefoil, lozenge, waves, cloud, quill, serpent, urn, notes and ankh](screenshots/crests.png)

## Manifest

- `mod/`: the Vintage Story server mod (C#), which reports what players do. See `mod/README.md` for working on it.
- `web/`: the Go backend that stores those stats and serves the live site. See `web/README.md` for working on it.
- `compose.yaml`: runs the site and its database with Docker Compose, from the image CI builds from `web/Dockerfile` and publishes to `ghcr.io/jaksonkallio/realmkeeper-web`.

## Use of AI Statement
I'm an experienced backend engineer that uses Go every day for work, and have been for several years. I have kids and a full-time job so I find AI valuable to iterate on passion projects such as this one in the little free time I have. I do not "vibe code": all AI output is checked thoroughly, unit tested, and I'm very critical/opinionated about code style, cleanliness, and technical correctness.

## License
[MIT](LICENSE), covering both the mod and the web backend. Two third-party pieces keep their own licenses: the icons are from [game-icons.net](https://game-icons.net) (CC BY 3.0, credited on every page of the site), and the vendored [Datastar](https://data-star.dev) script is MIT, with its notice in `web/internal/site/static/datastar.LICENSE.txt`.
