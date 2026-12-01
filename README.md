# Live TV Home DVR

A small DVR server for HDHomeRun tuners and IPTV playlists, built to run in Docker on a NAS. It records shows, keeps a library, and serves live TV and recordings to [Live TV Home](https://github.com/davehess0/LiveTVLauncher), the Android TV launcher it was made for, or to any player that takes an M3U playlist with an XMLTV guide.

It's one Go program with no outside libraries. It uses about 20–50 MB of memory, and the image runs on Intel/AMD, 64-bit ARM and 32-bit ARM. That covers most NAS boxes and the Raspberry Pi.

> **Early version (0.6).** Recording, live TV and the guide work and have been tested against a real HDHomeRun. It hasn't been run on many NAS models yet. If something doesn't work on yours, please [open an issue](https://github.com/davehess0/LiveTVHomeDVR/issues) with the container's log.

## What it does

- **Sources:** HDHomeRun tuners, found automatically or added by address, with HDHomeRun's free 24-hour guide. Also IPTV playlists (M3U, including Xtream `get.php` links) with XMLTV guides, plain or `.gz`. For an IPTV source, **Sources → Categories** picks which of the playlist's categories (groups) become channels, with search, All / None and a channel count. Categories the provider adds later are included until you leave them out.
- **Recording:** click a show in the guide and choose:
  - **Record this episode:** just that airing.
  - **Record new episodes:** every first airing of the show from now on.
  - **Record every episode I don't have:** any airing of an episode you haven't recorded yet, reruns included. Episodes are told apart by season and episode number, or by episode title. One you recorded and later deleted still counts as recorded.
  - Series can follow the show on any channel or stay on one. Cancelling one airing of a series doesn't bring it back.
- **Start and end times:** recordings start 1 minute early and run 3 minutes late, because guide times are often a little off. Change both under **Sources → Recording times**; 0 and 0 stops exactly at the guide's times. If the stream drops, the recording picks up again and notes the gap.
- **File names Plex and Jellyfin understand:** `Show/Show - S02E05 - Episode (2026-11-30 2000).ts`, so your recordings folder can also be a library in either.
- **Shared tuners:** every stream goes through the server, so recordings and TVs never fight over tuners. Everyone watching or recording the same channel shares one tuner. Recordings come first: when one needs a tuner and they're all busy, the TVs on the most recently opened channel give theirs up.
- **IPTV over HLS** (Pluto and most providers): players get the provider's playlist to stream directly, and recordings join its segments into one file.
- **Commercial breaks:** after each recording, the server finds the breaks (each ad starts and ends on a moment of black and silence, and ads run standard lengths). Live TV Home then shows *Commercial · OK to skip* during a break. It's a simple method, so it misses some breaks and can mark a scene that isn't one; it never skips anything by itself.
- **Smaller files (optional):** convert recordings to H.264, about a third the size of broadcast MPEG-2, using the NAS's Intel graphics or the processor. The original is replaced only once the copy is complete. Captions carried in the broadcast are lost in the conversion.
- **Disk space:** keep at least a set amount free (20 GB by default): when space runs low, the oldest recordings you've watched are deleted. Unwatched recordings never are. Each series can also keep only its newest 1, 3, 5, 10 or 20 episodes.
- **Live TV:** watch any channel through the server.
- **Works with IPTV players:** `/channels.m3u` and `/xmltv.xml` give any IPTV player (TiviMate, Kodi's IPTV Simple Client, Live TV Home) the server's channels with the guide.
- **Recordings play with seeking** and remember where you stopped, even while they're still recording.
- **A web page** on port 8866 (with the version number at the top): what's recording now, each tuner's status (recording, or which TV is watching, with its data rate), storage, a 3-hour guide, an event log, what's coming up, recordings, series and sources.

**Works with Live TV Home** (1.10 and later): live TV through the DVR, a Record button in the Full Guide, a Recordings row with resume, and (1.11) skipping commercial breaks.

## Quick start (any machine with Docker)

```sh
docker run -d --name livetvhomedvr --network host --restart unless-stopped \
  -e TZ=America/Chicago \
  -v "$PWD/config:/config" -v "$PWD/recordings:/recordings" \
  ghcr.io/davehess0/livetvhomedvr:latest
```

Then open `http://<that machine>:8866`. Your HDHomeRun should appear under **Sources** within a few seconds. Add IPTV playlists there too.

Or with Docker Compose, using [`docker-compose.yml`](docker-compose.yml) from this repo: `docker compose up -d`.

`--network host` matters. HDHomeRun tuners are found with a network broadcast that a container on Docker's private network can't send. Without it, add the tuner by its address under **Sources**.

## Install on a NAS

All of these use the same compose file. Change `TZ` to [your time zone](https://en.wikipedia.org/wiki/List_of_tz_database_time_zones), and point `/recordings` at the folder you want recordings in.

```yaml
services:
  dvr:
    image: ghcr.io/davehess0/livetvhomedvr:latest
    pull_policy: always              # each Build or redeploy downloads the newest version
    container_name: livetvhomedvr
    network_mode: host
    environment:
      - TZ=America/Chicago
    volumes:
      - ./config:/config
      - /volume1/recordings:/recordings
    restart: unless-stopped
```

### Synology (DS224+ and other Plus models)

1. In **Package Center**, install **Container Manager**.
2. In **File Station**, create a shared folder `recordings`, a folder `docker/livetvhomedvr`, and a folder `config` inside that one (`docker/livetvhomedvr/config`). Container Manager doesn't create missing folders: the container won't start without them.
3. Open **Container Manager → Project → Create**:
   - **Name:** `livetvhomedvr`
   - **Path:** `docker/livetvhomedvr`
   - **Source:** *Create docker-compose.yml*, and paste the file above.
4. Click **Next**, then **Done**, and open `http://<your NAS>:8866`.

### UGREEN (NASync, UGOS Pro)

1. Create a `recordings` shared folder, a `docker/livetvhomedvr` folder, and a `config` folder inside it. Create them before starting: NAS Docker apps often don't create missing folders.
2. In the **Docker** app, create a new **Project** in `docker/livetvhomedvr` and paste the compose file above. Set the recordings path to your share, such as `/volume1/recordings`.
3. Deploy it, then open `http://<your NAS>:8866`.

### Unraid, QNAP, Raspberry Pi and others

Use the compose file above, or the `docker run` command in [Quick start](#quick-start-any-machine-with-docker). Keep host networking, and map `/config` and `/recordings` to folders on your storage.

**Disk space:** HD channels from an antenna use about 6–8 GB per hour of recording.

## Watch in the browser

The web page (or the installed app) plays live TV and recordings: click a show in the guide → **Watch now**, or **Play / Resume** next to a recording. Closing the player saves where you stopped, so Live TV Home resumes from there too.

Browsers can't play broadcast TV as it arrives (MPEG-2 video, AC-3 sound), so the DVR converts it with ffmpeg while you watch:
- **Antenna channels, and recordings not converted to H.264:** the picture is converted to H.264 at 720p. With *Convert recordings → Using the NAS's Intel graphics* set (and `/dev/dri` added), the graphics do this easily. On the processor alone, a DS224+-class NAS manages about one stream at a time.
- **IPTV channels and H.264 recordings:** only the sound is converted, which takes almost nothing.

Up to three browsers can watch at once. A stream stops 45 seconds after its player closes. Live antenna channels share the tuner with TVs and recordings on the same channel, as always.

## Install it as an app

The web page works as an app on phones, tablets and computers: its own icon, full screen, and a "Can't reach the DVR" page instead of a browser error when it's out of reach.

- **iPhone and iPad:** open the page in Safari → Share → **Add to Home Screen**. This works with the plain `http://` address.
- **Android, Windows, Mac (Chrome or Edge):** browsers only install a site as an app over **HTTPS**. Over plain `http://` you get a home-screen shortcut that opens in the browser. For the real app, give the DVR an HTTPS address with Tailscale (below). It works away from home too.

**An HTTPS address with Tailscale** (after setting up Tailscale as in [Watching away from home](#watching-away-from-home)):

1. In the [Tailscale admin console](https://login.tailscale.com/admin/dns), turn on **MagicDNS** and **HTTPS Certificates**.
2. On the NAS, over SSH, run once: `sudo tailscale serve --bg 8866`. On Synology the command is `/var/packages/Tailscale/target/bin/tailscale`.
3. Open `https://<your NAS's name>.<your tailnet>.ts.net` (the Tailscale app shows the name) on any device signed in to Tailscale, and choose **Install app** (Chrome: menu → *Add to Home screen* → *Install*).

## Converting recordings with the NAS's graphics

*Sources → Recording times → Convert recordings to H.264 → Using the NAS's Intel graphics* needs the graphics device in the container. Add this to the compose file under `dvr:` and rebuild:

```yaml
    devices:
      - /dev/dri:/dev/dri
```

This works on Intel-based NAS boxes (Synology Plus models like the DS224+, UGREEN NASync, most Unraid and home servers). ARM boxes and Raspberry Pis can use *the processor* instead, which is slow: expect a recording to take longer to convert than it ran.

## Watching away from home

Don't open the DVR's port on your router. Use [Tailscale](https://tailscale.com) (free for personal use), which links your devices privately without exposing anything:

1. Install Tailscale on the NAS (Synology: Package Center → *Tailscale*) and sign in.
2. Install it on the phone, tablet or TV you'll watch on, with the same account.
3. Use the NAS's Tailscale address (shown in the Tailscale app, like `100.101.102.103`) instead of its home address: the web page at `http://100.101.102.103:8866`, or in Live TV Home, Settings → DVR server → enter that address.

Recordings converted to H.264 need roughly 3–6 Mb/s, which most connections handle. Live antenna channels are sent as broadcast (8–19 Mb/s), so watching them away from home needs a fast connection at both ends. Setting `DVR_API_KEY` adds a password on top.

## Use it with Live TV Home

Until the launcher has its own DVR source, add the server as an IPTV source: on the TV, **Settings → IPTV → Add IPTV source**, with the playlist `http://<your NAS>:8866/channels.m3u`. The guide comes with it, and live TV then plays through the server.

The server's channels show up next to any tuner the launcher already reads directly. The coming DVR source will replace both, and add recording and the Recordings row.

## Updating

- **Synology:** Container Manager → **Project** → `livetvhomedvr` → **Action → Stop**, then **Action → Build**. This downloads the newest version only if the compose file has `pull_policy: always` (as above). Without it, Build reuses the copy already on the NAS. Add the line, or change `:latest` to the version you want (like `:0.2.0`).
- **UGREEN:** redeploy the project. As with Synology, it needs `pull_policy: always` to download the newest version.
- **Command line:** `docker compose pull && docker compose up -d`.

Settings and the recordings list are kept in `/config`, so they survive updates.

## Settings

| Variable | Default | What it does |
|---|---|---|
| `TZ` | UTC | Your time zone, used for recording names |
| `DVR_API_KEY` | none | Require this key on every request (`X-Api-Key` header or `?key=`). Set it if the server can be reached from outside your home. |
| `DVR_LISTEN` | `:8866` | Address and port to serve on |
| `DVR_CONFIG` | `/config` | Settings and the recordings list |
| `DVR_RECORDINGS` | `/recordings` | Where recordings are saved |
| `DVR_DNS` | (system) | `host:53`, a DNS server to use on systems without `/etc/resolv.conf` |

Recording start and end padding is set on the web page (**Sources → Recording times**) and kept in `/config/settings.json`. Series are kept in `/config/rules.json`.

## Troubleshooting

- **"Bind mount failed: … does not exist":** create the folder it names (usually `config` inside the project folder, or the recordings share), then start the project again.
- **No HDHomeRun under Sources:** the container probably isn't on the host network. Turn on host networking, or add the tuner by its address (shown in the HDHomeRun app, or on your router).
- **A recording says "the tuner says it's busy":** another device is using the HDHomeRun directly, like a TV app or Live TV Home with the tuner set up on its own. Streams that go through the server are shared fairly; direct ones aren't.
- **Guide is empty for an antenna channel:** HDHomeRun's free guide doesn't list every subchannel. An XMLTV guide covers more.
- **Anything else:** the container's log (Container Manager → Container → Log, or `docker logs livetvhomedvr`) says what went wrong.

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
| `GET /api/sources/<id>/categories` | An IPTV source's categories, with channel counts and which are left out |
| `PUT /api/sources/<id>/categories` `{"hidden": [...]}` | Which categories to leave out (channels reload) |
| `GET /api/rules` | Series |
| `POST /api/rules` `{"channelId", "start", "mode", "anyChannel"}` | Record the series of the show on at that time. `mode`: `new` (new episodes) or `all` (every episode not recorded yet). |
| `DELETE /api/rules/<id>` | Remove a series and the recordings it scheduled that haven't started |
| `GET /api/settings`, `PUT /api/settings` `{"padBeforeSec", "padAfterSec"}` | How early recordings start and how late they run (0–1800 s) |
| `GET /api/events` | The event log, newest first |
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

Pushing a tag like `v0.1.0` builds and publishes the image for all three processor types ([`.github/workflows/docker-image.yml`](.github/workflows/docker-image.yml)).

## License

[MIT](LICENSE)
