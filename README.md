# Live TV Home DVR

A small DVR server for HDHomeRun tuners and an IPTV playlist, built to run in Docker on a NAS. It records shows, keeps a library, and serves live TV and recordings to [Live TV Home](https://github.com/davehess0/LiveTVLauncher), the Android TV launcher it was made for, or to any player that takes an M3U playlist with an XMLTV guide.

It's one Go program with no outside libraries. It uses about 20–50 MB of memory, and the image runs on Intel/AMD, 64-bit ARM and 32-bit ARM. That covers most NAS boxes and the Raspberry Pi.

> **Early version (0.6).** Recording, live TV and the guide work and have been tested against a real HDHomeRun. It hasn't been run on many NAS models yet. If something doesn't work on yours, please [open an issue](https://github.com/davehess0/LiveTVHomeDVR/issues) with the container's log.

## What it does

- **Sources:** HDHomeRun tuners, found automatically or added by address, with HDHomeRun's free 24-hour guide. Also one IPTV playlist (M3U, including Xtream `get.php` links) with an XMLTV guide, plain or `.gz`; to switch to another, remove the current one first. For an IPTV source, **Sources → Categories** picks which of the playlist's categories (groups) become channels, with search, All / None and a channel count. Categories the provider adds later are included until you leave them out.
- **Recording:** click a show in the guide and choose:
  - **Record this episode:** just that airing.
  - **Record new episodes:** every first airing of the show from now on.
  - **Record every episode I don't have:** any airing of an episode you haven't recorded yet, reruns included. Episodes are told apart by season and episode number, or by episode title. One you recorded and later deleted still counts as recorded.
  - Series can follow the show on any channel or stay on one. Cancelling one airing of a series doesn't bring it back.
- **Start and end times:** recordings start 1 minute early and run 3 minutes late, because guide times are often a little off. Change both under **Sources → Recording times**; 0 and 0 stops exactly at the guide's times. If the stream drops, the recording picks up again and notes the gap.
- **Games that run over:** sports events (as the guide marks them) record 60 minutes longer, on top of the usual padding. Change it under **Sources → Recording times**; 0 turns it off.
- **Conflicts:** when more recordings overlap than a source has tuners, the one that starts last can't record. The Recordings tab marks it with ⚠ and what's using the tuners, and offers a later airing of the same episode that fits (**Record … instead**). Recordings of the same channel share one tuner. The launcher's Recordings screen shows the same warning.
- **File names Plex and Jellyfin understand:** `TV Shows/Show/Show - S02E05 - Episode (2026-11-30 2000).ts`, and movies in `Movies/Film/…`. Point a TV Shows library at the `TV Shows` folder and a Movies library at the `Movies` folder. Recordings from older versions move into these folders when the DVR starts.
- **Shared tuners:** every stream goes through the server, so recordings and TVs never fight over tuners. Everyone watching or recording the same channel shares one tuner. Recordings come first: when one needs a tuner and they're all busy, the TVs on the most recently opened channel give theirs up.
- **IPTV over HLS** (Pluto and most providers): players get the provider's playlist to stream directly, and recordings join its segments into one file.
- **Commercials on Pluto and similar IPTV (exact):** these channels stitch their ads into the stream, and each piece says where it came from: the show's own clip, or an ad. While recording, the server notes which is which, so it knows exactly where every ad break is, and also which bits at each end are the previous or next show (from the padding). Live TV Home offers *Commercial · OK to skip* for each. With **Sources → Recording times → Cut them out of the recording** on, they're removed from the file instead, so the recording is just the show. This can't be undone. Since the padding's extra minutes are trimmed too, generous padding costs nothing: Pluto often starts a show a couple of minutes before its guide time, so start 3 minutes early.
- **Commercials everywhere else:** after each recording, the server finds the breaks (each ad starts and ends on a moment of black and silence, and ads run standard lengths). Live TV Home then shows *Commercial · OK to skip* during a break. It's a simple method, so it misses some breaks and can mark a scene that isn't one; it never skips anything by itself, and these breaks are never cut out.
- **Smaller files (optional):** convert recordings to H.264, about a third the size of broadcast MPEG-2, using the NAS's Intel graphics or the processor. The original is replaced only once the copy is complete. Captions carried in the broadcast are lost in the conversion.
- **Disk space:** keep at least a set amount free (20 GB by default): when space runs low, the oldest recordings you've watched are deleted. Unwatched recordings never are. Each series can also keep only its newest 1, 3, 5, 10 or 20 episodes.
- **Scores in the guide:** once a game starts, the guide shows its score (*DAL 17 · SEA 21 · 4:12 - 3rd*), then *Final*. Scores come from ESPN's public scoreboard; only the league and the date are sent. It covers the NFL, NBA, WNBA, NHL, MLB, college football and basketball, MLS, NWSL and the big European soccer leagues, for games the guide lists as "Team at Team" or "Team vs. Team". A game you're recording, or have recorded, never shows its score.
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

Then open `http://<that machine>:8866`. Your HDHomeRun should appear under **Sources** within a few seconds. Add an IPTV playlist there too.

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
- **Android, Windows, Mac (Chrome or Edge):** browsers only install a site as an app over **HTTPS**. Over plain `http://` you get a home-screen shortcut that opens in the browser. For the real app, give the DVR an HTTPS address (below). It works away from home too.

For the real app on Android, Windows and Mac, give the DVR an HTTPS address: either [on the internet with an API key](#watching-away-from-home), or private with Tailscale ([step 6 of the Tailscale guide](#6-optional-an-https-address-for-the-app)). Then open that address and choose **Install app** (Chrome on Android: menu → *Add to Home screen* → *Install*; Chrome or Edge on a computer: the install icon at the right of the address bar).

## Converting recordings with the NAS's graphics

*Sources → Recording times → Convert recordings to H.264 → Using the NAS's Intel graphics* needs the graphics device in the container. Add this to the compose file under `dvr:` and rebuild:

```yaml
    devices:
      - /dev/dri:/dev/dri
```

This works on Intel-based NAS boxes (Synology Plus models like the DS224+, UGREEN NASync, most Unraid and home servers). ARM boxes and Raspberry Pis can use *the processor* instead, which is slow: expect a recording to take longer to convert than it ran.

## Watching away from home

There are two ways to reach the DVR from outside your home:

- **[Tailscale](#watching-away-from-home-with-tailscale)** (below this section): a private network for your own devices. Nothing is opened to the internet, but every phone, tablet or TV you watch on needs the Tailscale app.
- **An HTTPS address on the internet** (this section): an address like `https://yourname.synology.me:8443` that works on any device, anywhere, with nothing to install. The DVR is then reachable from the internet, protected by its API key.

This section covers the second way. It takes about 30 minutes.

### Before you start

- **Check your upload speed** at home (for example on [speed.cloudflare.com](https://speed.cloudflare.com)). Each device watching from outside needs about 3–5 Mb/s of upload.
- **Check that your router can forward ports.** Some internet providers (often fixed wireless, 5G home internet and some fiber) share one public address among many customers, called CGNAT. Then forwarding a port can't work. To check, compare the WAN or Internet address on your router's status page with what [ifconfig.me](https://ifconfig.me) shows. If they differ, or the router's starts with `100.64`–`100.127`, you're behind CGNAT. Use [Tailscale](#watching-away-from-home-with-tailscale) instead, or ask your provider for a public IP address.
- **Never forward port 8866 itself.** Only the HTTPS port in the steps below goes through the router.

### 1. Give the DVR an API key

The key is all that stands between the internet and your DVR. A DVR without one turns away every request from outside, so this step can't be skipped.

1. Make a long random key. For example, run `openssl rand -hex 24` on a Mac or Linux computer, or use a password manager to make a 40-character password of letters and numbers.
2. In the compose file, under `environment:`, add:
   ```yaml
      - DVR_API_KEY=paste-your-key-here
   ```
3. Rebuild or redeploy the project (as in [Updating](#updating)).
4. Open the DVR's page at home. It asks for the key once.
5. On each Live TV Home TV: **Settings → DVR server → API key**.

Once the key is set, from outside:
- An address that gets the key wrong 10 times in 15 minutes is shut out for 15 minutes.
- At most 2 devices can watch from outside at the same time, so nobody away from home can take all your tuners. Change this with `DVR_OUTSIDE_STREAMS`.

Devices at home aren't affected by either limit.

### 2. Make the HTTPS address

Pick the steps for your NAS. Each gives the DVR an `https://` address, with a free certificate from Let's Encrypt.

#### Synology (DSM 7)

1. **An address:** go to **Control Panel → External Access → DDNS → Add**.
   - **Service provider:** Synology.
   - **Hostname:** pick a name, such as `yourname`.synology.me.
   - Tick **Get a certificate from Let's Encrypt and set it as the default certificate**.
   - Click **OK**. The address now always points to your home, even when your internet provider changes your address.
2. **The proxy:** go to **Control Panel → Login Portal → Advanced → Reverse Proxy → Create**.
   - **Reverse proxy name:** `DVR`
   - **Source:** protocol **HTTPS**, hostname `yourname.synology.me`, port **8443**.
   - **Destination:** protocol **HTTP**, hostname `localhost`, port **8866**.
   - Click **Save**.
3. **The certificate:** go to **Control Panel → Security → Certificate → Settings**. Next to the `yourname.synology.me:8443` entry, pick the `yourname.synology.me` certificate, then click **OK**.
4. Go on to [step 3](#3-forward-the-port-on-your-router), forwarding port **8443**.

Your address is `https://yourname.synology.me:8443`.

Also turn on **Control Panel → Security → Protection → Auto Block** and 2-factor sign-in for your DSM account. The DSM sign-in page isn't opened by these steps, but it's worth having.

#### QNAP (QTS 5 / QuTS hero)

1. **An address and certificate:** open **myQNAPcloud**.
   - Sign in, and register a device name. This gives you `yourname.myqnapcloud.com`.
   - Under **SSL Certificate**, download and install the free Let's Encrypt certificate.
   - Turn off **Auto Router Configuration**: you'll forward the port yourself.
2. **The proxy:** go to **Control Panel → Network & File Services → Network Access → Reverse Proxy → Add**.
   - **Source:** protocol **HTTPS**, domain name `yourname.myqnapcloud.com`, port **8443**.
   - **Destination:** protocol **HTTP**, `localhost`, port **8866**.
   - Click **Apply**.
3. Go on to [step 3](#3-forward-the-port-on-your-router), forwarding port **8443**.

Your address is `https://yourname.myqnapcloud.com:8443`.

If your QTS version has no Reverse Proxy page, use [any NAS with Docker](#any-nas-with-docker-ugreen-asustor-terramaster-truenas-unraid) below.

#### Any NAS with Docker (UGREEN, Asustor, TerraMaster, TrueNAS, Unraid…)

This works the same everywhere the DVR runs, including Synology and QNAP. Two small containers run next to the DVR:
- [Caddy](https://caddyserver.com) makes the HTTPS address and renews its certificate by itself.
- [DuckDNS](https://www.duckdns.org) gives you a free name that follows your home's address.

1. **A name:** go to [duckdns.org](https://www.duckdns.org) and sign in. Add a subdomain, such as `yourname-dvr`, then copy your **token** from the top of the page.
2. In the folder with the DVR's `docker-compose.yml` (`docker/livetvhomedvr`), make a file named `Caddyfile`:
   ```
   {
       http_port  8880
       https_port 8443
   }
   yourname-dvr.duckdns.org {
       reverse_proxy 127.0.0.1:8866 {
           flush_interval -1
       }
   }
   ```
   This uses ports 8880 and 8443, which keeps it clear of the NAS's own web pages on 80 and 443.
3. Add these two services to the compose file, under the `dvr:` service:
   ```yaml
     https:
       image: caddy:2
       container_name: livetvhomedvr-https
       network_mode: host
       volumes:
         - ./Caddyfile:/etc/caddy/Caddyfile:ro
         - ./caddy:/data
       restart: unless-stopped
     duckdns:
       image: lscr.io/linuxserver/duckdns:latest
       container_name: livetvhomedvr-duckdns
       environment:
         - SUBDOMAINS=yourname-dvr
         - TOKEN=your-duckdns-token
       restart: unless-stopped
   ```
   Make the `caddy` folder first: NAS Docker apps often don't create missing folders.
4. Redeploy the project.
5. Go on to [step 3](#3-forward-the-port-on-your-router). On the router, forward outside port **443** to the NAS's port **8443**. Let's Encrypt checks the name on port 443 before it issues the certificate.

Your address is `https://yourname-dvr.duckdns.org`.

Where to do this on each NAS:
- **UGREEN (UGOS Pro):** **Docker → Project**. Edit the `livetvhomedvr` project, add the two services, and make `Caddyfile` with **Files** (or upload it).
- **Asustor (ADM):** install **Portainer** from App Central, then add the services to the stack.
- **TerraMaster (TOS 6):** **Docker Manager → Compose**.
- **TrueNAS SCALE:** **Apps → Discover Apps → Custom App**, or install the compose file from the shell.
- **Unraid:** the **Compose Manager** plugin. Or install **Nginx Proxy Manager** from Community Apps, which sets up the same proxy from a web page.

The first visit can take a minute while Caddy gets the certificate. If it doesn't work, the log is under the `livetvhomedvr-https` container.

#### WD My Cloud

Current WD My Cloud models (My Cloud OS 5) can't run Docker containers, so the DVR can't run on them. Instead:
- Run the DVR on a small always-on computer, such as a mini PC or a Raspberry Pi 4 or 5.
- Keep the recordings on the WD: mount its share on that computer and point `/recordings` at it.
- Follow [any NAS with Docker](#any-nas-with-docker-ugreen-asustor-terramaster-truenas-unraid) on that computer.

Older My Cloud models running OS 3 with Docker added by the community aren't supported.

### 3. Forward the port on your router

In your router's settings, find **Port forwarding** (sometimes under *NAT*, *Firewall*, *Virtual servers* or *Advanced*). Add a rule:

| | |
|---|---|
| Protocol | TCP |
| Outside (external) port | **8443** (Synology, QNAP) or **443** (Caddy) |
| Inside address | your NAS (give it a fixed address on the router first, under *DHCP reservation*) |
| Inside port | **8443** |

On mesh systems such as eero, Google Nest Wifi, Deco and Orbi, this is in the phone app, under *Advanced* or *NAT forwarding*.

### 4. Check it

Turn Wi-Fi off on your phone and open your address (`https://…`). The DVR's page should load with a padlock in the address bar and ask for the key. It can be installed as an app from there: see [Install it as an app](#install-it-as-an-app).

### 5. Live TV Home

On each TV, go to **Settings → DVR server → Address away from home** and enter your `https://` address.

The TV keeps using the NAS directly at home. When that doesn't answer, for example a TV at a cabin or a phone on mobile data, it switches to this address by itself and back again when it's home. **Settings → DVR server** says *(away from home)* while it's using it.

Away from home:
- **Antenna channels** play as a 720p H.264 stream (about 3 Mb/s), converted by the DVR, instead of the broadcast's 8–19 Mb/s. Changing channels starts a new one.
- **IPTV channels** come from the provider directly, as at home, so they use none of your home's upload.
- **Recordings** play as they're saved. Turn on **Sources → Recording times → Convert recordings to H.264** so they're small enough. Recordings that are still MPEG-2 need 8–19 Mb/s of upload.
- **Links** to channels and recordings never carry the API key itself, only a signature for that one link, which expires after a week.

### 6. Plex

Plex has its own way out. On the NAS, open Plex's settings, go to **Remote Access**, and click **Enable Remote Access**. It should say **Fully accessible outside your network**. If it can't set up the router by itself, tick **Manually specify public port**, enter `32400`, and forward TCP 32400 to the NAS on the router.

Live TV Home finds the outside address itself: when Plex's home address doesn't answer, it asks plex.tv for the server's other addresses. For a slow connection, set **Remote streaming → Internet upload speed** and **Limit remote stream bitrate** in Plex.

### If something doesn't work

- **"This DVR can only be used from its home network":** the server has no `DVR_API_KEY` ([step 1](#1-give-the-dvr-an-api-key)).
- **"Too many wrong API keys":** that address got the key wrong 10 times. It works again 15 minutes after the last try. Check the key in Live TV Home or the page.
- **"Already playing on 2 devices away from home":** stop one, or raise `DVR_OUTSIDE_STREAMS`.
- **The address doesn't load from outside, but works at home:** the router rule is missing or points at the wrong address. Or you're behind CGNAT (see [Before you start](#before-you-start)).
- **A certificate warning:** the certificate isn't set for that address (Synology step 3, QNAP step 1), or Caddy couldn't get one because port 443 isn't forwarded to 8443.
- **Live TV stops after a few seconds away from home:** check the [upload speed](#before-you-start). Then look in the DVR's event log (**Status**) for *small stream … away from home*.

## Watching away from home with Tailscale

Don't forward the DVR's port 8866 on your router: that puts it on the internet without HTTPS. Use [Tailscale](https://tailscale.com), or an [HTTPS address](#watching-away-from-home) with an API key. It's free for personal use, and it links your own devices into a private network (a "tailnet") that only you can get into, wherever they are. Nothing is opened to the internet.

Once it's set up:
- The DVR's web page and app work on your phone anywhere, live TV and recordings included.
- A Live TV Home TV somewhere else (a cabin, a second home) can use the DVR as if it were at home.
- The DVR gets an HTTPS address, so the web page installs as an app on any device.

It takes about 15 minutes. You'll need: your Tailscale login, a computer for one step, and your NAS's admin login.

### 1. Make a Tailscale account

Go to [tailscale.com](https://tailscale.com) → **Get started**, and sign up. Signing in with Google, Microsoft or Apple is simplest. Every device you add signs in with this same account.

### 2. Put Tailscale on the NAS

**Synology (DSM 7, e.g. DS224+):**
1. Open **Package Center**, search for **Tailscale**, and install it.
2. Open **Tailscale** from the DSM main menu. It opens a Tailscale sign-in page in your browser: sign in and **Connect** the NAS.
3. Open the [Tailscale admin console → Machines](https://login.tailscale.com/admin/machines). The NAS is listed with a **name** (like `mynas`) and an **address** starting `100.` (like `100.101.102.103`). Write both down.
4. On the NAS's **⋯** menu there, choose **Disable key expiry**. Otherwise the NAS drops off your tailnet every few months until you sign it in again.

**UGREEN (UGOS Pro) and others:** if your NAS's app center offers Tailscale, install it from there and sign in. If not, follow Tailscale's [Docker guide](https://tailscale.com/kb/1282/docker) to run it as a container next to the DVR, with host networking. Then do steps 3–4 above.

### 3. Put Tailscale on the devices you'll watch on

Install the **Tailscale** app, sign in with the same account, and switch it on (the toggle should read *Connected*):

| Device | Where to get it |
|---|---|
| iPhone, iPad | App Store: *Tailscale* |
| Android phone or tablet | Google Play: *Tailscale* |
| Google TV, NVIDIA Shield, Android TV | Play Store on the TV: *Tailscale* |
| Windows | [tailscale.com/download](https://tailscale.com/download): it runs in the system tray |
| Mac | Mac App Store or [tailscale.com/download](https://tailscale.com/download) |

Your TVs and computers at home don't need Tailscale to use the DVR at home. They keep using its home address.

### 4. Check it works

Take a phone off Wi-Fi (use mobile data) with Tailscale on, and open `http://100.101.102.103:8866` (your NAS's `100.` address). The DVR page should appear.

The browser may say **"Not secure"** next to the address. That's only because the address starts with `http://`, which browsers label that way. With Tailscale the connection is still private and encrypted end to end. Step 6 gives the DVR an `https://` address that browsers show as secure.

### 5. Use it

- **Web page and app:** `http://<NAS's 100. address>:8866`, or the HTTPS address from step 6.
- **Live TV Home on a TV that's away from home:** install Tailscale on that TV (step 3), then in Live TV Home: Settings → Sources → **DVR server** → *Enter an address…* → the NAS's `100.` address. *Find the DVR on the network* won't find it, because that only searches the TV's own home network. Live TV, the guide, recording, the Recordings row and commercial skip all work. If the DVR can't be reached, there's no fallback to the HDHomeRun, because the tuner itself isn't on Tailscale.
- **IPTV apps (TiviMate, VLC, Kodi):** playlist `http://<100. address>:8866/channels.m3u`, guide `http://<100. address>:8866/xmltv.xml`.
- **Plex or Jellyfin:** if your recordings folder is in your library, their own apps already work away from home, and they shrink the video to fit the connection.

### 6. Optional: an HTTPS address, for the app

This gives the DVR an address like `https://mynas.tail1234.ts.net`. It works on any device with Tailscale on, at home or away, and browsers install it as an app.

1. In the admin console, open [DNS](https://login.tailscale.com/admin/dns):
   - **MagicDNS** must be on (it is by default on new accounts).
   - Under **HTTPS Certificates**, click **Enable HTTPS**.
   - Note your **tailnet name** at the top of the page, like `tail1234.ts.net`.
2. Turn on SSH on the NAS for a minute. Synology: **Control Panel → Terminal & SNMP → Enable SSH service → Apply**.
3. From a computer at home, open a terminal (Windows: *Terminal* or *PowerShell*; Mac: *Terminal*) and connect, using your NAS's home address and DSM user:
   ```sh
   ssh yourDSMuser@192.168.1.20
   ```
4. Run this once (it asks for your DSM password):
   ```sh
   sudo /var/packages/Tailscale/target/bin/tailscale serve --bg 8866
   ```
   On a NAS where `tailscale` is on the path, `sudo tailscale serve --bg 8866` is the same. It prints the HTTPS address. The setting survives restarts.
5. Check it with `sudo /var/packages/Tailscale/target/bin/tailscale serve status`. It should list `https://<name>.<tailnet>.ts.net` → `http://127.0.0.1:8866`.
6. Type `exit`, and turn SSH off again if you like.
7. On a device with Tailscale on, open `https://<NAS name>.<tailnet>.ts.net`. The first visit can take up to a minute while Tailscale gets the certificate.

To undo it later: `sudo /var/packages/Tailscale/target/bin/tailscale serve reset`.

### Speed

- **Direct or relayed:** Tailscale normally connects your devices directly. If it can't, it relays the traffic through its own servers, which is often too slow for video. The Tailscale app shows **direct** or **relay** next to each device. From the NAS, `tailscale ping <device name>` says which.
- **What each kind of video needs:**
  - **Watching in the DVR's page or app:** antenna channels are converted to 720p (roughly 3–4 Mb/s). IPTV channels are sent as the provider sends them.
  - **Live TV Home live TV:** antenna channels are sent as broadcast (8–19 Mb/s), which needs a fast upload at home and a good connection where you are. Set the Tailscale address as the TV's **Address away from home** (Settings → DVR server) to get 720p H.264 instead (about 3 Mb/s) when it isn't home.
  - **Recordings converted to H.264:** roughly 3–6 Mb/s.

### Troubleshooting

- **`DNS_PROBE_FINISHED_NXDOMAIN` / "This site can't be reached" for a `.ts.net` address:** this device doesn't know Tailscale names. Check:
  - Tailscale is installed and **Connected** on this device.
  - It's using Tailscale's DNS. On Windows, right-click the tray icon → **Settings** → tick **Use Tailscale DNS settings**. On Android and iPhone, it's on by default.
  - **MagicDNS** is on in the admin console's DNS page.
  - The `100.` address works (`http://100.x.x.x:8866`). If it does, the problem is only the name.
- **The `100.` address doesn't load either:** in the admin console, check both devices show as *Connected* and are signed in to the same account. Check the DVR is running (its page loads at home).
- **The `https://` address loads Tailscale's error page:** step 6 isn't set up, or `serve status` doesn't list port 8866. Run step 6.4 again.
- **"Not secure" in the address bar:** normal for `http://` addresses; see step 4.
- **The NAS disappeared from the tailnet after a few months:** its key expired. Sign in again from the Tailscale package, and set **Disable key expiry** (step 2.4).
- **Choppy video away from home:** see [Speed](#speed). Watch in the DVR's page (converted to 720p), or convert recordings to H.264.

### Extra protection (optional)

Only devices signed in to your Tailscale account can reach the DVR. To also require a password, set `DVR_API_KEY` in the compose file. The web page then asks for it once, and Live TV Home has a field for it (Settings → DVR server → API key).

## Use it with Live TV Home

On the TV, go to **Settings → DVR server → Find the DVR on the network**, or enter its address (`http://<your NAS>:8866`). Live TV then plays through the server, which shares the tuners with recordings. You can record from the Full Guide, and recordings get their own row. If the server has an API key, enter it under **Settings → DVR server → API key**. For watching outside the house, also set **Address away from home** (see [Watching away from home](#watching-away-from-home)).

Other players can use the server as an IPTV source: the playlist is `http://<your NAS>:8866/channels.m3u`, with the guide at `/xmltv.xml`.

## Updating

- **Synology:** Container Manager → **Project** → `livetvhomedvr` → **Action → Stop**, then **Action → Build**. This downloads the newest version only if the compose file has `pull_policy: always` (as above). Without it, Build reuses the copy already on the NAS. Add the line, or change `:latest` to the version you want (like `:0.2.0`).
- **UGREEN:** redeploy the project. As with Synology, it needs `pull_policy: always` to download the newest version.
- **Command line:** `docker compose pull && docker compose up -d`.

Settings and the recordings list are kept in `/config`, so they survive updates.

## Settings

| Variable | Default | What it does |
|---|---|---|
| `TZ` | UTC | Your time zone, used for recording names |
| `DVR_API_KEY` | none | Require this key on every request (`X-Api-Key` header, a signed link from the server, or `?key=`). Without one, the server only answers its home network and Tailscale. |
| `DVR_OUTSIDE_STREAMS` | `2` | How many devices can watch at once from outside the home (through a reverse proxy or forwarded port). Home and Tailscale devices don't count. |
| `DVR_LISTEN` | `:8866` | Address and port to serve on |
| `DVR_CONFIG` | `/config` | Settings and the recordings list |
| `DVR_RECORDINGS` | `/recordings` | Where recordings are saved |
| `DVR_DNS` | (system) | `host:53`, a DNS server to use on systems without `/etc/resolv.conf` |
| `SENTRY_DSN` | the developer's project | Where error reports go (see below). `off` turns them off; a DSN of your own sends them to your Sentry project. |
| `DVR_USAGE` | on | `off` stops the daily anonymous usage summary (see below), keeping error reports. |

Recording start and end padding is set on the web page (**Sources → Recording times**) and kept in `/config/settings.json`. Series are kept in `/config/rules.json`.

## Posters

Guide pictures are often wide or square, so they crop badly on poster tiles. When a show is recorded, the DVR looks up a proper poster: TV series from [TVmaze](https://www.tvmaze.com), movies from Wikipedia (a film's article leads with its poster). Both are free and need no account, and only the show's title is sent. The poster is saved as `poster.jpg` in the show's folder, where Plex and Jellyfin use it too, and Live TV Home and the web page show it. If no title matches exactly, the guide's picture stays. Shows recorded before this get theirs once, a minute after the DVR starts.

## Error reports

The server sends crashes, the event log's lines and its warnings to the developer's [Sentry](https://sentry.io) project, plus a sample of API request timings, so problems can be found and fixed. Before anything is sent, every web address is cut to its host (`http://provider.example.com/…`), so IPTV usernames and passwords, tokens and API keys stay on your server. Request headers and cookies aren't sent. To turn it off, set `SENTRY_DSN=off` in the compose file's `environment:` section.

Once a day it also sends an anonymous usage summary: the version and processor type, how many sources of each kind, channels, recordings and series rules there are, which post-processing settings are on, and how many event-log lines of each kind (live streams, scheduled, done, warnings) there were that day. No names, titles, addresses or keys. Installs are told apart by a random ID made on first start (`install-id` in the config folder). To turn just this off, set `DVR_USAGE=off`.

## Troubleshooting

- **"Bind mount failed: … does not exist":** create the folder it names (usually `config` inside the project folder, or the recordings share), then start the project again.
- **No HDHomeRun under Sources:** the container probably isn't on the host network. Turn on host networking, or add the tuner by its address (shown in the HDHomeRun app, or on your router).
- **A recording says "the tuner says it's busy":** another device is using the HDHomeRun directly, like a TV app or Live TV Home with the tuner set up on its own. Streams that go through the server are shared fairly; direct ones aren't.
- **Guide is empty for an antenna channel:** HDHomeRun's free guide doesn't list every subchannel. An XMLTV guide covers more.
- **Anything else:** the container's log (Container Manager → Container → Log, or `docker logs livetvhomedvr`) says what went wrong.

## API

With `DVR_API_KEY` set, send it as an `X-Api-Key` header. A link a player opens itself can carry `?t=<expiry>.<signature>` instead: an HMAC-SHA256 of the path and expiry (Unix seconds) under the key, its first 18 bytes in unpadded URL-safe base64 (see `signPath` in `remote.go`). The server's own playlist and recording posters come signed. `?key=<key>` still works, for older players.

| Call | What it does |
|---|---|
| `GET /api/status` | Version, sources and their tuners, streams in use, free disk space |
| `GET /api/channels` | Every channel |
| `GET /api/guide?start=<unix>&hours=<n>&channel=<id>` | Channels with their airings in a window (default: now, 6 hours) |
| `GET /api/scores` | Scores of games in the guide that have started (`channelId`, `start`, `score`) |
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
| `GET /api/sources`, `POST /api/sources`, `DELETE /api/sources/<id>` | Sources. Adding a second IPTV source is refused (409) |
| `POST /api/refresh` | Reload channels and guides now (they reload every 2 hours on their own) |
| `GET /live/<channel id>` | A live channel's stream |
| `GET /small/live/<channel id>.m3u8?c=<device>` | The channel as 720p H.264 HLS, for away from home. Redirects to the stream's playlist. The device's previous one ends. |
| `GET /small/recordings/<id>.m3u8?start=<s>` | The same for a recording, from `start` seconds in |
| `GET /channels.m3u`, `GET /xmltv.xml` | Playlist and guide for IPTV players |

## Build it yourself

```sh
git clone https://github.com/davehess0/LiveTVHomeDVR && cd LiveTVHomeDVR
go test ./...   # needs Go 1.25+
docker build -t livetvhomedvr .
```

Pushing a tag like `v0.1.0` builds and publishes the image for all three processor types ([`.github/workflows/docker-image.yml`](.github/workflows/docker-image.yml)).

## License

[MIT](LICENSE)
