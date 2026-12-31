# Xtream IPTV for Silo

Watch your IPTV subscription inside Silo. Enter the server URL, username and password your provider gave you (the Xtream Codes login most providers use) and you get a page in Silo with:

- **Live TV**: categories, search, channel logos, now/next programme info with a progress bar, and channel up/down (↑ ↓ keys) in the player.
- **Movies**: poster grid with plot, cast, rating and trailer, sorted by provider order, recently added, A–Z or rating.
- **Series**: seasons and episodes, playing on to the next episode automatically.
- **Favourites** for channels, movies and shows (saved in each browser).
- Your account status, expiry date and connections in use at the top.
- **VLC**, **Copy link**, **Download** and **M3U playlist** buttons for other players (admins only by default).

## Install

1. Download `silo-plugin-xtream-linux-amd64.zip` (or `linux-arm64` for ARM) from the [latest release](../../releases/latest). Use the file under **Assets**, not "Source code".
2. In Silo, go to **Admin → Plugins → Upload Plugin** and upload the zip.
3. Open the plugin's **Settings** and fill in:

| Setting | What to enter |
|---|---|
| Server URL | Your provider's server with the port, e.g. `http://line.example.com:8080`. You can also paste a whole `get.php?username=…&password=…` link and the username and password are taken from it. |
| Username / Password | From your provider. The password is stored as a secret setting. |

4. Open **Xtream IPTV** from Silo's menu.

## Multiple providers (1.9.1)

Keep your existing provider in **Admin → Plugins → Settings**. In the Xtream IPTV page, signed-in administrators can now press **Providers**, enter a name, server URL, username and password, and press **Save provider**. Repeat for additional subscriptions. A full `get.php` link is accepted too.

The **Provider** menu lets users choose a subscription. Each provider keeps its own channels, category edits, favourites and recent channels; the original provider keeps its existing saved data. The **Panel → Sharing & limits** rules apply across all providers, including chosen users, end dates and stream limits. Adding a provider does not automatically widen access.

Additional providers are saved through Silo's encrypted instance-state service. They survive plugin restarts. Saved passwords are never returned by the provider-management API; when editing, leave the password blank to keep it. Removing a provider removes it from the menu. Existing settings remain editable in Silo's plugin Settings.

To update, upload the new zip over the existing plugin in Silo rather than removing it first, so your saved data stays attached. Adding providers needs a Silo version with encrypted plugin state. Viewers use up the connection allowance of whichever provider they pick.

### Other settings

| Setting | What it does |
|---|---|
| Page name | The title at the top of the page (default "IPTV"). |
| Who can use it | **Admins only** (default) or **Everyone signed in**. Everyone shares your subscription and its connection limit. |
| Playback | **Through Silo** (default, recommended) or **Direct from provider**. See below. |
| Direct links | Who sees the VLC, Copy link, Download and M3U buttons: admins (default), everyone, or nobody. These links contain your password. |
| Hide categories | Comma-separated words, e.g. `adult, xxx`. Any category or channel whose name contains one is hidden everywhere, including M3U files. |
| User agent | Sent to your provider. The default looks like VLC because many providers only answer media players. Change it only if your provider asks for a specific app. |

## Sharing and stream limits

Admins get a **👥 Sharing** button at the top of the page (Omniplay can open it at `#share`).

- **Share with**: *Admins only*, *Everyone signed in*, or *Only people I choose*. With the last one, tick **Can watch** next to each person. Silo doesn't tell plugins who its users are, so people appear in the list once they've opened the page; someone without access shows up as **Asked for access**.
- **Streams per person**: how many streams someone can play at once, with a per-person override (or *No limit*). Admins are only limited if you set a limit on their row.
- **Everyone together**: a cap across all people, e.g. your provider's connection limit.
- **Watching now** lists who is playing what, with a **Stop** button.

When someone starts one stream more than their limit, their oldest stream stops, so changing channel works and a second device takes over from the first. People with a limit always play through Silo and don't get VLC, copy-link or M3U links, which would skip the count. Removing someone's access stops what they're watching.

## Edit channels

Admins see **✎ Edit channels** on the Live TV tab. You can rename, reorder and hide channels and groups, move channels to another group, and make your own groups.

Edits are saved on the Silo server, so the website, Omniplay on phone and TV, and the M3U playlists all show the same line-up. Hidden channels and groups disappear for everyone. Saving needs a Silo version that stores plugin data.

## How playback works

Silo plugin pages answer each request with one complete reply, so a plugin can't pipe an endless live stream through Silo. This plugin works around that:

- **Live TV** uses your provider's HLS (`.m3u8`) output. The plugin rewrites each playlist so every few-second segment comes back through Silo, and the page plays it with [hls.js](https://github.com/video-dev/hls.js) (bundled, Apache-2.0). Your account needs `m3u8` in its allowed output formats; almost all do.
- **Movies and episodes** are fetched in 3 MB pieces as you watch, so seeking works as long as your provider supports byte ranges (Xtream panels do).
- Because everything goes through your Silo server, an `http://` provider plays fine on an `https://` Silo page, CORS doesn't matter, and the browser never sees your password. Segment and file links are encrypted with a key that changes each time the plugin starts.
- The video comes from your provider to your Silo server, then to the viewer, so it uses your server's bandwidth. Choose **Direct from provider** to skip that. Browsers often block direct playback (mixed content or missing CORS headers), and the password shows up in the browser's network log.
- Browsers can't play every file type. MP4 movies play; MKV, AVI and HEVC files often won't, so use **VLC** or **Download** for those.
- Closing the player stops the stream, so it doesn't keep using one of your connections.
- The page works in Silo's web app and in Omniplay on phones and TVs. Silo's own TV and mobile apps don't show plugin pages; use the M3U button with an IPTV app (TiviMate, VLC, Kodi) there.

Each viewer counts as one connection to your provider while they watch, and providers cut you off past your limit.

Catch-up and the full TV guide grid are in the Omniplay app, not on this page.

## API

Every route requires a signed-in Silo user and lives under `/api/v2/plugin-content/plugins/<installation>/xtream`:

| Route | Returns |
|---|---|
| `GET /` | The page |
| `GET /api/state[?fresh=1]` | Account status (never the password) and the viewer's permissions. `fresh=1` clears every cache. |
| `GET /api/categories?type=live\|movie\|series` | Categories with item counts |
| `GET /api/list?type=&category=&q=&sort=&offset=&limit=` | One page of channels, movies or shows. `ids=1,2,3` fetches specific items. |
| `GET /api/series?id=` | A show's details, seasons and episodes |
| `GET /api/movie?id=` | A movie's details |
| `GET /api/epg?ids=` | Now/next for up to 60 channels |
| `GET /api/play?type=live\|movie\|episode&id=[&ext=]` | What the player should load, plus a direct `link` if the viewer may see links |
| `GET /p/<token>` | The stream proxy |
| `GET /playlist.m3u?type=live\|movie&category=` / `?type=series&id=[&season=]` | An M3U playlist with direct links |

Lists are cached for 15 minutes, account status for 2 and EPG for 5. ↻ Refresh on the page reloads them.

Channel edits: `GET /api/edits?type=live` (the edits and every group), `GET /api/edit-channels?type=live&group=ID` (a group's channels, hidden ones included) and `POST /api/edits?type=live` with the whole edits object (admins only).

## Build

```sh
make test                       # vet + tests
make package                    # dist/silo-plugin-xtream-linux-amd64.zip
make package GOOS=linux GOARCH=arm64
```

Needs Go 1.26 and `jq`. To make a release, push a tag that starts with `v`, for example `v1.0.0`. GitHub Actions then attaches the zips for every platform to the release.

## License

MIT. `web/hls.light.min.js` is hls.js 1.6.15, Apache-2.0.

Build the install zip only with `make package`: Silo refuses to start a plugin whose packaged manifest differs from the built-in one in anything but version and checksum.
