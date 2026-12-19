# A Vintage Story dedicated server with the Realmkeeper mod built from this checkout, for
# compose.dev.yaml. Build context: the repo root (the mod embeds web/internal/factions/heraldry.json).
# The game version is the one the mod declares in mod/modinfo.json ("dependencies.game").

# The server, at the mod's game version.
FROM alpine:3.22 AS server
RUN apk add --no-cache curl jq
COPY mod/modinfo.json /tmp/modinfo.json
RUN version="$(jq -r '.dependencies.game' /tmp/modinfo.json)" \
 && mkdir /server \
 && curl -fsSL "https://cdn.vintagestory.at/gamefiles/stable/vs_server_linux-x64_${version}.tar.gz" \
    | tar -xz -C /server

# The mod, compiled against that server's API and packaged as dist/realmkeeper_<version>.zip.
FROM mcr.microsoft.com/dotnet/sdk:10.0 AS mod
COPY --from=server /server/VintagestoryAPI.dll /server/VintagestoryLib.dll /vs/
WORKDIR /src
COPY web/internal/factions/heraldry.json web/internal/factions/heraldry.json
COPY mod/ mod/
RUN dotnet build mod/Realmkeeper.csproj -c Release -p:VintageStoryPath=/vs

FROM mcr.microsoft.com/dotnet/runtime:10.0
COPY --from=server /server /server
COPY --from=mod /src/mod/dist/ /opt/realmkeeper/
COPY dev/vs-server/entrypoint.sh /entrypoint.sh
# The save, logs and settings live in /data (a named volume in compose.dev.yaml).
RUN mkdir /data && chown app:app /data
USER app
EXPOSE 42420/tcp 42420/udp
ENTRYPOINT ["/entrypoint.sh"]
