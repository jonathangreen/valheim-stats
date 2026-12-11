# valheim-stats

Sidecar for a dedicated Valheim server running in
[community-valheim-tools/valheim-server](https://github.com/community-valheim-tools/valheim-server-docker)
(or anything else that can forward its log over syslog). It reads the server log over UDP syslog,
keeps per-player stats in SQLite, and posts to a Discord webhook:

- `🛡️ X joined the server · N online` (or `is back` within 15 min of leaving)
- `💀 X died (N times)`: lifetime count = seed + tracked deaths
- `👋 X left after 2h 14m · N online`: posts at the leave (or the 90 s ZRpc timeout)
- `🌙 That's a wrap: ...` when the server has been empty 15 min, if 2+ were on at once
- `⚔️ Praise Odin! The server is up.` with the join address

## Image

    docker pull ghcr.io/jonathangreen/valheim-stats:latest

Built for `linux/amd64` and `linux/arm64` on every push to `main` (`latest`, `sha-<commit>`)
and for `v*` tags (`1.2.3`, `1.2`).

## Compose

```yaml
services:
  valheim:
    image: ghcr.io/community-valheim-tools/valheim-server
    environment:
      - SYSLOG_REMOTE_HOST=valheim-stats
      - SYSLOG_REMOTE_PORT=5514
    # ...

  valheim-stats:
    image: ghcr.io/jonathangreen/valheim-stats:latest
    restart: always
    environment:
      - TZ=America/Halifax
      - DISCORD_WEBHOOK=${DISCORD_WEBHOOK}
      - JOIN_ADDRESS=valheim.example.com:2456   # optional, shown in the "server is up" post
      # - DISCORD_USERNAME=Valheim              # optional webhook display name
    volumes:
      - ./stats:/data
    networks:
      default:
        ipv4_address: 172.21.0.10
```

Pin the sidecar's IP (and give the network a fixed subnet that contains it): busybox `syslogd` in the
server image resolves `SYSLOG_REMOTE_HOST` once and never again, so the log stops arriving if the
sidecar is recreated with a different address.
The image runs as distroless `nonroot` (uid 65532); set `user:` to match the owner of the data directory.

## Rules

- Join = `Got character ZDOID from <name> : <peer>:<n>` with a new peer uid; `0:0` = death.
- Leave = first `Destroying abandoned non persistent zdo … owner <peer>`.
- A rejoin within 15 min continues the session (the gap isn't counted as playtime).
- Server restart/crash closes sessions at the last log line before it (`restart`),
  `OnApplicationQuit` at the quit (`shutdown`). `Connections 0` with players tracked closes them (`lost`).
- Seeded deaths (from before tracking started, see `seed-deaths.example.tsv`) count
  toward lifetime totals only, never rates.

## Commands

    valheim-stats report -db /data/stats.db         # table of deaths, sessions, hours, rates
    valheim-stats replay -db x.db < docker.log      # rebuild from a log; prints posts, never sends
    valheim-stats seed   -db x.db seed-deaths.tsv

In compose: `docker compose exec valheim-stats /valheim-stats report -db /data/stats.db`

## Develop

    go test ./...
    TZ=America/Halifax go run . replay -db /tmp/x.db < valheim.log
    ./dry-run.sh < valheim.log                      # replay into a temp DB, print posts + report

## License

MIT, see [LICENSE](LICENSE).
