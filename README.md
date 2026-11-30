# Live TV Home DVR

A small DVR server for HDHomeRun tuners and IPTV playlists, built to run in Docker on a NAS. It records shows, keeps a library, and serves live TV and recordings to [Live TV Home](https://github.com/davehess0/LiveTVLauncher), or to any player that takes an M3U playlist with an XMLTV guide.

It's one Go program with no outside libraries. It uses about 20–50 MB of memory and runs on Intel/AMD, 64-bit ARM and 32-bit ARM.

## What works now (version 0.1)

- **Sources:** HDHomeRun tuners, found automatically or added by address, with their free 24-hour guide. Also IPTV playlists (M3U, including Xtream `get.php` links) with XMLTV guides, plain or `.gz`. Channel numbering and guide matching follow the same rules as the launcher.
- **Recording:** pick a show in the web page's guide, or post to the API. The recording starts 1 minute early and runs 3 minutes late. If the stream drops, it picks up again and counts the gap. Files are saved as `Show/Show - S02E05 - Episode (2026-11-30 2000).ts`, the way Plex and Jellyfin expect.
- **Tuners are shared:** the server hands out each source's tuners. Recordings come first: if one needs a tuner and they're all busy, the newest live viewer gives its tuner up.
- **Live TV:** `/live/<channel>` streams a channel through the server.
- **Playlist and guide for other players:** `/channels.m3u` and `/xmltv.xml`. Live TV Home can use them today: Settings → IPTV → Add IPTV source.
- **Recordings:** played over HTTP with seeking, with a saved resume position. They can be played while they're still recording.
- **A web page** at `http://<server>:8866` with the guide (click a show to record it), recordings and sources.

Coming next: a DVR source in Live TV Home (a Record button in the Full Guide, a Recordings row, resume), series recordings, sharing one tuner between viewers of the same channel, and commercial skip.

## Install on a Synology NAS (DS224+ and similar)

1. In **Package Center**, install **Container Manager**.
2. In **File Station**, create a shared folder `recordings`, and a folder `docker/livetvhomedvr`.
3. Open **Container Manager → Project → Create**:
   - **Name:** `livetvhomedvr`
   - **Path:** `docker/livetvhomedvr`
   - **Source:** *Create docker-compose.yml*, and paste the file below. Change `TZ` to your time zone.
4. Click **Next**, then **Done**. Then open `http://<your NAS>:8866`.

```yaml
services:
  dvr:
    image: ghcr.io/davehess0/livetvhomedvr:latest
    container_name: livetvhomedvr
    network_mode: host
    environment:
      - TZ=America/Chicago
    volumes:
      - ./config:/config
      - /volume1/recordings:/recordings
    restart: unless-stopped
```

**While the repository is private,** the image is private too, so the NAS has to sign in before it can download it:

1. On GitHub, create a token: **Settings → Developer settings → Personal access tokens → Tokens (classic)**, with only the **read:packages** permission.
2. Sign in with it:
   - **Synology:** Container Manager → **Registry** → **Settings** → **Add**. Name `GitHub`, URL `https://ghcr.io`, then your GitHub user name and the token.
   - **Any other NAS, over SSH:** `docker login ghcr.io -u <github user>`, and paste the token as the password.

`network_mode: host` matters: HDHomeRun tuners are found with a network broadcast that a container on Docker's private network can't send. Without it, add the tuner by its address under **Sources**.

## Use it from Live TV Home today

Settings → IPTV → **Add IPTV source**, with the playlist `http://<your NAS>:8866/channels.m3u`. The guide comes with it. This plays live TV through the server.

Until the launcher has its own DVR source, the server's channels sit next to any tuner the launcher already reads directly. Recording and the Recordings row arrive with that DVR source.

## Settings

| Variable | Default | What it does |
|---|---|---|
| `TZ` | UTC | Your time zone, for recording names |
| `DVR_API_KEY` | none | Require this key on every request (`X-Api-Key` header or `?key=`). Set it if the server can be reached from outside your home. |
| `DVR_LISTEN` | `:8866` | Address and port to serve on |
| `DVR_CONFIG` | `/config` | Settings, the recordings list |
| `DVR_RECORDINGS` | `/recordings` | Where recordings are saved |
| `DVR_DNS` | (system) | `host:53`, a DNS server to use on systems without `/etc/resolv.conf` |

`/config/settings.json` also holds `padBeforeSec` and `padAfterSec` (60 and 180), how long recordings run before and after the show.

## API

| Call | What it does |
|---|---|
| `GET /api/status` | Version, sources and their tuners, streams in use, free disk space |
| `GET /api/channels` | Every channel |
| `GET /api/guide?start=<unix>&hours=<n>&channel=<id>` | Channels with their airings in a window (default: now, 6 hours) |
| `GET /api/recordings` | Scheduled, in progress, recorded and failed |
| `POST /api/recordings` `{"channelId", "start"}` | Record the show on at that time. Add `end` and `title` for a stretch the guide doesn't list. |
| `DELETE /api/recordings/<id>` | Cancel, stop (what was recorded is kept), or remove. `?deleteFile=1` also deletes the file. |
| `GET /api/recordings/<id>/stream` | The recording, with seeking |
| `PUT /api/recordings/<id>/progress` `{"position", "watched"}` | Save where playback stopped |
| `GET /api/sources`, `POST /api/sources`, `DELETE /api/sources/<id>` | Sources |
| `POST /api/refresh` | Reload channels and guides now (they reload every 2 hours on their own) |
| `GET /live/<channel id>` | A live channel's stream |
| `GET /channels.m3u`, `GET /xmltv.xml` | Playlist and guide for IPTV players |

## Build it yourself

```sh
git clone https://github.com/davehess0/LiveTVHomeDVR && cd LiveTVHomeDVR
go test ./...
docker build -t livetvhomedvr .
```

Pushing a tag like `v0.1.0` builds and publishes the image for all three processor types (`.github/workflows/docker-image.yml`).
