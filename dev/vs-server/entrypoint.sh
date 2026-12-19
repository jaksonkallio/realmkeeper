#!/bin/sh
# Installs this image's build of the mod and the dev mod config into the data folder, then starts the
# server. Both are copied fresh on every start: the mod writes its config back, and that shouldn't
# touch the checked-in dev/realmkeeper.json.
set -eu
mkdir -p /data/Mods /data/ModConfig
rm -f /data/Mods/realmkeeper_*.zip
cp /opt/realmkeeper/realmkeeper_*.zip /data/Mods/
cp /dev-config/realmkeeper.json /data/ModConfig/realmkeeper.json
exec dotnet /server/VintagestoryServer.dll --dataPath /data "$@"
