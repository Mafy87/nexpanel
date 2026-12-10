# XC VM compatible APIs

Three HTTP APIs answer at the same addresses, with the same requests and answers, as on an XC VM panel, so tools written
for XC VM keep working after the move to NexPanel without any change.

| Address | Purpose |
|---|---|
| `/trial_api` (or `/trial_api.php`) | Trial API: create, list, delete trial lines and read the account's trial limits |
| `/line_api` (or `/line_api.php`) | Line API: create and renew paid lines, find them by username or email, channel status of a category |
| `/xaapi/stream/...` | XAccel-compatible stream API: channel state, sources, start / stop / restart |

## Trial API and Line API

- Authentication: `api_key` parameter (query string or form body), the API key of an enabled admin or reseller account.
  Keys are in **Settings > API keys** (administrators) and in each reseller's form (Resellers > Edit): Show, Copy,
  Regenerate, and an *API on / off* switch (off refuses the key and keeps it; a reseller cannot turn it back on). A
  fresh install gives the first administrator a random key; every reseller has one: 40 random characters, made with
  the reseller (since 1.2.187 the XC VM import gives imported resellers a new key instead of their XC VM key).
- Resellers see their own key in **My account** (Show, Copy, *New key*: the old key stops working at once) with the
  Trial API and Line API addresses.
- Allowed callers, admin keys: the servers of the cluster, `127.0.0.1`, and the IPs of **Settings > API keys** (until
  1.2.149: `/etc/nexpanel/xc_api.json`, read once by 1.2.150). Other IPs get `403 IP_NOT_ALLOWED`.
- Allowed callers, reseller keys (1.2.186): any IP by default. The reseller (My account) or the admin (Resellers >
  Edit > API key) can limit the key to some IPs or ranges (CIDR); other IPs then get `403 IP_NOT_ALLOWED`.
- An admin key works on lines without a reseller (created by the API or by an administrator); a reseller key works on
  its lines and those of its sub-resellers, and pays the package credits.

### Trial API (`action=`)

| Action | Parameters | Answer |
|---|---|---|
| `create` | `max_connections` (1), `duration_hours` (24), `email` (saved in the line notes) | `line_id`, `username`, `password`, `exp_date` (`Y-m-d H:i:s`, panel time zone), `max_connections`, `created_by` |
| `list` | `limit` (100) | `trials` (id, username, password, exp_date, expired, max_connections, created_at, created_by), `count` |
| `delete` | `line_id` | `deleted` |
| `info` | | `trial_limit`, `trials_created`, `trials_remaining` (`unlimited` for an admin) |

A trial line gets the bouquets of the trial package (all bouquets if there is none) except the one named `RESTREAMER`,
formats TS + HLS. The reseller's group "trials allowed" is the limit (`TRIAL_LIMIT_REACHED`).

### Line API (`action=`)

| Action | Parameters | Answer |
|---|---|---|
| `create` | `months`, `max_connections` (1), `email` | `username`, `password`, `exp_date` (unix time), `max_connections` |
| `renew` | `username`, `months`, `max_connections` (the line's) | `exp_date`, `was_trial` (a trial becomes a paid line) |
| `info` | `username` | `exists`, `exp_date`, `status` (active / expired / disabled / banned), `max_connections`, `is_trial` |
| `list_by_email` | `email` (exact address in contact / notes) | `accounts` |
| `stream_status` | `category` (admin key only) | one row per channel and server: `running`, `bitrate` (kb/s), `width`, `height`, `fps`, codecs |

The package is the enabled non-trial package of `months x 30` days and `max_connections` connections (`NO_PACKAGE`
otherwise); its bouquets and formats are given to the line, its credits are taken from a reseller
(`INSUFFICIENT_CREDITS`). A renewal adds calendar months to the later of the expiry date and now.

## XAccel-compatible stream API

- `Authorization: Token <token>` and a caller IP listed in **Settings > API keys > XAccel stream API**, with the API
  on / off switch, *changes applied* or dry run, and the wait after a change (until 1.2.149: `/etc/nexpanel/xaapi.json`,
  read once by 1.2.150). A fresh install gets a random token and no allowed IP (`403 forbidden ip`); `403 API disabled`
  while the API is off.
- Slots: `/etc/nexpanel/xaapi_slots.json` maps each XAccel slot to a channel: `{"101": {"xc_id": 2001}, ...}`.
- `GET /xaapi/stream/stats` (all slots), `GET /xaapi/stream/<slot>/stats|config`,
  `POST /xaapi/stream/<slot>/update` (`{"input_urls": [...], "name": "..."}`), `start`, `stop`, `restart`,
  `dynamic-url` (JSON list of URLs: replaces the sources and restarts; refused with `409` while the channel plays,
  unless `?force=1`).
- Status: `running` (online), `starting` (connecting), `restarting` (source down), `stopped`; `bitrate` in kb/s.
  While the panel has no fresh statistics from the channel's server (no heartbeat for "Mark a server offline after", or
  the first seconds after a panel restart), its channels show `starting`, never `stopped`.
- `source_error`: `401` or `403` while the channel's source refuses it (an expired address or token: its manifest, its
  playlist or its segments, MPEG-TS, HLS and DASH), `null` otherwise; `source_error_since`: since when (Unix time).
  It shows up within seconds, often while the channel still plays from its buffer, and goes back to `null` once the
  source gives again. A script renewing addresses can wait some seconds (not a short refusal, such as one ad) and then
  send the new address with `dynamic-url?force=1`.
- A ClearKey in the address, as XAccel takes it (`?decryption_key=KID:KEY`, or `drmkey=` / `clearkey=` / `license_key=`,
  several keys separated by commas), goes to the channel's keys and the address is saved without it. New addresses
  without a key (placeholder, relay, plain source) leave the channel without key.
- A source `http://127.0.0.1/stream/<slot>/channel.ts` (XAccel's local copy of another slot) becomes the signed internal
  relay of that slot's channel on the same server.
- Writes are logged in the panel journal (`xaapi <ip> UPDATE slot=...`), passwords and keys masked.

## Playlists and TV guide

The app addresses of XC VM / XUI answer the same way, on the main server and through the load balancers.

| Address | Answer |
|---|---|
| `/get.php?username=U&password=P&type=m3u_plus&output=ts` | M3U+ playlist (`type=m3u`: plain M3U, `output=m3u8`: HLS links) |
| `/playlist/U/P` or `/playlist/U/P/m3u_plus` | M3U+ playlist (`/playlist/U/P/m3u`: plain M3U) |
| `/player_api.php?username=U&password=P[&action=...]` or `/player_api/U/P[/action]` | Xtream player API |
| `/xmltv.php?username=U&password=P` or `/epg/U/P` | XMLTV guide (`epg.xml`) |
| `/xmltv.php?...&gzip=1` or `/epg/U/P/gz` | gzipped XMLTV guide (`epg.xml.gz`) |

M3U+ lines carry `tvg-id`, `tvg-name`, `tvg-logo`, `group-title` and, on channels with catch-up, `timeshift="days"`;
the header carries the line's guide address (`url-tvg` and `x-tvg-url`). Categories come in the order set in
Categories > Reorder. The guide language of a channel is a preference: when the guide has no programme in that
language, the programme in the language it has is sent.

### Logos and posters saved on the server

Like XC VM and XUI.one, a logo or a poster does not have to be an address: it can be a file of the logo folders
(Settings > Playlists & API > **Logo folders**, `/var/lib/nexpanel/logos` by default, one folder per line). Write its
full path (`/var/lib/nexpanel/logos/sport/tf1.png`), its name in a folder (`sport/tf1.png`) or the XC VM / XUI form
(`s:1:/images/tf1.png`, its file name is looked for); lists imported from XC VM / XUI keep theirs, copy their images
folder into a logo folder. Apps get `http://<the address they use>/images/<name>` in the player API, M3U+, XMLTV,
Enigma2 and MAG answers; addresses (`https://...`) are sent as they are. The server only serves PNG, JPEG, GIF and
WebP pictures of these folders (8 MB at most), readable by the `nexpanel` user: any other file, path or folder
answers 404.
