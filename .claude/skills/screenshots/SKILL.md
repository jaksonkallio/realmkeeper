---
name: screenshots
description: Regenerate the site screenshots in screenshots/ (used by the README and the mod's listing on mods.vintagestory.at) from realistic sample data. Use when the site's look has changed and the screenshots are out of date, or when asked to retake or add screenshots.
---

# Retaking the site screenshots

The screenshots in `screenshots/` show the site full of realistic, live-looking data: two realms, factions with heraldry, titles spread across players with different habits, an open session, nine players online and moving around their faction's lands, and a Chronicle reaching back three weeks. They come from `web/cmd/devseed` (fake players through the real ingest endpoint) and `capture.js` beside this file (Puppeteer).

Everything runs in its own Postgres schema and on its own port (8091), so the developer's local database and any site already running on 8080 are left alone.

## 1. Pick a time zone where a session is open now

devseed's schedule (`-realm`) runs sessions on Mondays and Wednesdays 7-11 PM and Fridays and Saturdays 8 AM-10 PM, in the zone given by `-tz`. The screenshots want a session open: players online, "Sessions 13h" in the tabs, no "Resting" banner. Prefer `America/Chicago`; if no session is open there right now, pick a zone where it is (check with `TZ=<zone> date`), and use the same zone for the backend's `TZ` below. Tell the user which zone you chose and why.

## 2. Fresh schema and backend

```sh
psql 'postgres:///localdev?host=/run/postgresql&user=localdev' -c 'DROP SCHEMA IF EXISTS showcase CASCADE' -c 'CREATE SCHEMA showcase'
cd web
CGO_ENABLED=0 go build -o /tmp/showcase-web . && CGO_ENABLED=0 go build -o /tmp/devseed ./cmd/devseed
DATABASE_URL='postgres:///localdev?host=/run/postgresql&user=localdev&search_path=showcase' \
  LISTEN_ADDR=127.0.0.1:8091 TZ=America/Chicago /tmp/showcase-web &      # run in the background
```

Use the scratchpad rather than `/tmp` where one is available. Wait for `curl -sf localhost:8091/healthz`.

## 3. Seed two realms

A past realm, then the current one, which stays running in live mode (run it in the background):

```sh
/tmp/devseed -url http://127.0.0.1:8091/api/v1/events -world 8c1d5f0e-3a2b-4e7c-9b61-0d4e2f7a9c13 -server lumivaara \
  -world-name Kivenranta -days 21 -ago 30 -seed 7
/tmp/devseed -url http://127.0.0.1:8091/api/v1/events -world 4f2a9c7e-1d3b-4a8e-b5c6-2e7f9a1b3c5d -server lumivaara \
  -world-name Lumivaara -realm "The Long Winter" -tz America/Chicago -days 21 -seed 3 \
  -live -players Aldric_Stone,Brynja,Gwendolyn,Rowena,Maelis,Perrin_Wade,Isolde_Ash,Kestrel,Nyx_Thorn
```

- The current realm's world id is the one `capture.js` uses; change both together.
- The line-up is two players from each faction plus a wanderer, so every faction shows on the map, with no logging off and on.
- Use invented names: the user asked not to reuse names that belong to something else (an earlier draft used "Hollowmere").

The backend dates a realm by when it first heard from it, which for seeded data is today. Correct both realms to their seeded play, so the home page says "Founded Oct 20" and the past realm doesn't look as if it was played today:

```sh
psql 'postgres:///localdev?host=/run/postgresql&user=localdev&options=-csearch_path%3Dshowcase' -c "
UPDATE worlds w SET
  first_seen_at = (SELECT min(occurred_at) FROM player_joins j WHERE j.world_id = w.world_id),
  last_seen_at = CASE WHEN w.world_name = 'Kivenranta'
    THEN (SELECT max(occurred_at) FROM player_leaves l WHERE l.world_id = w.world_id) ELSE w.last_seen_at END"
```

## 4. Wait about an hour

- **The Chronicle**'s titles are judged one realm at a time, after the judges' first minute; a realm's are caught up when `title_judging.judged_through` for its world id is within about 12 minutes of now (about 20 seconds of judging per realm). Everything else appears within seconds.
- **A player page's vitals charts** show the last hour, from live play only, so they need the live run going for about an hour before they look full.
- **The map's trails** are kept in memory: restarting the backend clears them, and they take a few minutes to build again.

Don't restart the live devseed run during the wait. Each restart moves players back to their faction's home and breaks up the charts.

## 5. Capture and review

```sh
PUP=$(nix build --no-link --print-out-paths nixpkgs#mermaid-cli)/lib/node_modules/@mermaid-js/mermaid-cli/node_modules/puppeteer
NODE=$(nix build --no-link --print-out-paths nixpkgs#nodejs)/bin/node
CHROME=$(readlink -f "$(command -v google-chrome-stable)")   # or chromium
$NODE .claude/skills/screenshots/capture.js "$PUP" "$CHROME" <scratch dir>
```

It saves `adventurers`, `player`, `accolades`, `map`, `chronicle`, `sessions` and `realms` PNGs at 1920x1080. Two pages need special framing:
- **Map:** scrolled so the whole map shows; it's taller than the frame along with the page's heading.
- **Chronicle:** paged back to the realm's founding, framed on the stretch where factions are founded and joined. Its newest days are mostly deaths, and its first minutes are one player taking every title at trivial values.

**Look at every image before copying it into `screenshots/`.** Things to check:
- **Map:** labels don't collide; if they do, wait a minute and retake.
- **Player page:** its charts look full.
- **Tabs:** they show "Adventurers 9" and a session countdown.
- **Overall:** nothing reads as test data.

## The crests image

`screenshots/crests.png`, in the README's Commands section, shows every crest from `web/internal/factions/heraldry.json` on a shield. It needs no seeded site, so it can be redrawn on its own whenever the crests change:

```sh
$NODE .claude/skills/screenshots/crests.js "$PUP" "$CHROME" screenshots/crests.png
```

Look at it before committing. Every crest should be clear at that size, and none should show as an empty box or a colour emoji. Also update the image's alt text in the README to list the crests.

## 6. Clean up

Stop the live devseed run (Ctrl-C, or SIGINT, so its players log off) and the showcase backend, then drop the schema:

```sh
psql 'postgres:///localdev?host=/run/postgresql&user=localdev' -c 'DROP SCHEMA showcase CASCADE'
```
