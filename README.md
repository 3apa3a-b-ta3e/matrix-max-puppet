# matrix-max-puppet

**English** | [Русский](README.ru.md)

A Matrix ↔ [MAX](https://max.ru) **puppeting** bridge, built on the
[mautrix-go bridgev2](https://github.com/mautrix/go) framework (the same
framework as [mautrix-telegram](https://github.com/mautrix/telegram)).

Not affiliated with the mautrix project or with MAX; it only uses the mautrix-go library.

Unlike the bot-based `Matrix-Max-Bridge`, this bridge logs in to MAX **as your
own user account**, the same way the web client at web.max.ru does. That means:

* **No bot token and no business verification.** The official MAX Bot API
  requires a verified Russian legal entity. This bridge uses the web client
  protocol instead, so any MAX account works.
* **All your chats**: DMs, groups and channels, without adding a bot or giving
  it admin rights.
* **Real puppeting**: every MAX user appears as a separate Matrix "ghost" user
  with their own name and avatar, instead of `**Name**: text` relay messages.
* **Double puppeting**: messages you send from MAX on your phone show up in
  Matrix as sent by *your* Matrix account, and vice versa.

> [!NOTE]
> **Status: works against live MAX.** To try it, see the [quick start](#quick-start).
> [Releases](https://github.com/3apa3a-b-ta3e/matrix-max-puppet/releases) come with the image
> `ghcr.io/3apa3a-b-ta3e/matrix-max-puppet`, for amd64 and arm64.
>
> **Verified live:** binary-protocol handshake and session, token login, the
> app-free **phone/SMS login** with a two-factor cloud password (mobile
> transport: SMS code, password, then LOGIN and LOGIN2), chat sync, sending and
> receiving messages (text, media, formatting, replies, edits, deletions),
> starting DMs, and **Matrix → MAX reactions**.
>
> **Not yet verified against live MAX:** new-account registration over SMS (an
> unregistered number) and QR login, which is implemented but secondary.
>
> **Not yet verified live:** **MAX → Matrix reactions** from other users. MAX
> only pushes reaction changes for chats a client has *subscribed* to (as the
> apps do for the open chat), so the bridge subscribes to every bridged chat,
> fetches who reacted (opcode 181) and also uses the chat's `lastReaction` field
> as a fallback signal. Debug logs (`source=...`) show which path fired.
> **Mentions sent from Matrix** aren't verified either: if MAX refuses a message
> with mentions, the bridge sends it again without them.

> [!WARNING]
> MAX's protocol is **unofficial and undocumented**. Using it is probably
> against MAX's terms of service and **could get the account restricted or
> banned**. The protocol can change at any time. Consider using a secondary
> account.
>
> MAX is a Russian service subject to Russian law. With this bridge, your MAX
> session token is stored in the bridge database on your server, and all
> bridged messages pass through MAX's servers as usual.

## Comparison with the bot-based bridge

| | Matrix-Max-Bridge (bot) | **matrix-max-puppet** |
|---|---|---|
| MAX credentials | Bot token (verified legal entity only) | Your own account (QR or SMS) |
| Chats | Groups where the bot is admin | DMs, groups, channels |
| Matrix side | One relay account, `Name: text` | Appservice, one ghost per MAX user |
| Double puppeting | ✗ | ✓ (bridgev2) |
| Replies | ✗ | ✓ both ways |
| Edits | ✗ | ✓ both ways |
| Deletes | ✗ | ✓ both ways |
| Reactions | ✗ | ✓ both ways (MAX → Matrix not yet verified live) |
| Read receipts and typing | ✗ | ✓ both ways |
| Formatting | Plain text | Bold, italic, underline, strike, code, links, quotes |
| Mentions | ✗ | ✓ both ways (Matrix → MAX not yet verified live) |
| Media | Photos, files, video, audio, stickers | Same, plus captions and voice messages |
| History | ✗ | ✓ (the latest messages when a room is created) |
| Messages during downtime | Lost in the Matrix → MAX direction | Caught up on (with `backfill.enabled`) |
| Encrypted Matrix rooms | Refused | ✓ (end-to-bridge encryption) |

## Features

**MAX → Matrix**
- [x] Text with formatting (UTF-16 offsets handled correctly for Cyrillic and emoji)
- [x] Mentions, which notify you in Matrix
- [x] Photos, videos, files, voice messages, stickers, locations, contacts
- [x] Replies and forwards (forward shown with a "Forwarded from" header)
- [x] Edits and deletions
- [x] Channel posts, which come from the channel itself if MAX doesn't say who wrote them
- [x] Reactions, your own (from other devices) and other users' (chats are subscribed to so MAX pushes them)
- [x] Typing notifications, read receipts, and chats marked as unread (with [double puppeting](#double-puppeting))
- [x] Service messages (member added/removed, title changed, …) as notices, followed by a member list resync
- [x] Chat names, topics, avatars, members, admins (power levels). Of large groups, up to `max_member_sync` members
- [x] User names, avatars, phone numbers
- [x] Polls, which you can vote in from Matrix. *Not yet verified live, see [Polls](#polls).*
- [x] History and messages missed during downtime (with `backfill.enabled` in the config)

**Matrix → MAX**
- [x] Text, notices, emotes with formatting
- [x] Mentions of MAX users and of other users of the bridge
- [x] Images, videos, files, audio (sent as files), GIFs (sent as files to keep animation). Images and
  videos in formats that MAX may not know (HEIC, MKV, …) are sent as files too
- [x] Stickers (sent as pictures, animated ones as files)
- [x] Voice messages (Ogg Opus, which Element and most clients record). With a caption, in another format,
  or if MAX refuses them, they're sent as files. *Not yet verified live.*
- [x] Captions
- [x] Replies, edits, redactions
- [x] Reactions (MAX allows one reaction per user and message, so a new one replaces the old)
- [x] Read receipts and typing notifications
- [x] Locations (sent as a map link)
- [x] Starting DMs by phone number or MAX user ID (`start-chat`). Russian mobile numbers also work without
  `+7`; put `id:` before an ID that looks like one.
- [x] Your MAX address book as a contact list, in clients that show one
- [x] Starting DMs by inviting a `@max_<id>` ghost from a Matrix client
- [x] Groups and channels: changing the name, topic and picture, inviting `@max_<id>` ghosts and removing
  people, as far as you may in MAX. Leaving a room only leaves the chat in MAX with
  `bridge.bridge_matrix_leave: true`. *Not yet verified live.*
- [x] New groups: `create-group` in a room with a name and the ghosts you have invited makes a group in MAX
  of it. *Not yet verified live.*
- [x] Polls. *Not yet verified live.*
- [x] Phone/SMS login and new-account registration without the MAX app (mobile protocol)

**Known limitations / TODO**
- Reaction pushes only carry counters; who reacted comes from a separate
  request. When MAX doesn't return that list, the bridge asks for your own
  reaction: in DMs the others are then the other user's, while in groups only
  your own reaction is synced.
- Removing the picture of a chat from Matrix (it can only be replaced).
- Calls, stories and bot keyboards are shown as notices or skipped. Polls can't be closed from Matrix.
- When you leave a chat or are removed from it in MAX, and when its history is deleted there, nothing happens
  in Matrix yet. MAX doesn't document what it sends then; the log says what it looks like, without contents.
- Texts over 4000 characters: MAX may refuse them, and the bridge then says so in the room.
- Channel post comments.

### Polls

MAX doesn't tell the bridge when someone votes, and a Matrix client only counts the votes in the room. So:

- An open poll from MAX says in Matrix that its results are hidden until the end. After you vote, the bridge
  writes them into the room, as MAX shows them then too. Everyone in the room sees that.
- `!max poll-results`, as a reply to a poll, shows how it stands. Your own polls in MAX need it too: your
  Matrix client only shows the votes from Matrix.
- A closed poll is a text with its results.
- In polls that you make from Matrix, votes can be changed, and people in MAX see who voted for what. Polls
  whose results stay hidden until the end don't exist in MAX, so they become ordinary ones.

## Setup

You need a Matrix homeserver where you can register appservices (Synapse, Conduit, …).

### Quick start

With Docker, as root or as a user who may use Docker:

1. Get [docker-compose.yml](docker-compose.yml) into a directory of its own. If your homeserver runs in Docker,
   change the file as its comments say, so that the two share a network.

   ```bash
   mkdir -m 700 matrix-max-puppet && cd matrix-max-puppet && curl -O https://raw.githubusercontent.com/3apa3a-b-ta3e/matrix-max-puppet/main/docker-compose.yml
   ```

2. Let the bridge write its config, `data/config.yaml`:

   ```bash
   docker compose run --rm matrix-max-puppet
   ```

3. Set these in it, and leave the rest as it is:

   | Setting | Value |
   |---|---|
   | `homeserver.address` | where the bridge reaches the homeserver: `http://synapse:8008` on a shared Docker network, otherwise its public address, `https://matrix.example.com` |
   | `homeserver.domain` | the server's name: `example.com` for `@alice:example.com` |
   | `appservice.address` | where the homeserver reaches the bridge: `http://matrix-max-puppet:29340` on a shared Docker network, otherwise `http://localhost:29340` |
   | `appservice.hostname` | `0.0.0.0`; with the default, nothing outside the container reaches the bridge |
   | `database.type`, `database.uri` | `sqlite3-fk-wal` and `file:/data/bridge.db?_txlock=immediate`, or a Postgres database of its own |
   | `bridge.permissions` | who may use the bridge: your domain as `user`, and yourself as `admin` |
   | `backfill.enabled` | `true`, or messages are missed whenever the bridge is offline ([Backfill](#backfill)) |
   | `encryption.allow` | `true` if you want to talk to the bot, and use its rooms, encrypted; Element encrypts new chats by itself |

4. Let it write `data/registration.yaml`, with the same command:

   ```bash
   docker compose run --rm matrix-max-puppet
   ```

5. Register it with the homeserver. For Synapse: copy the file to where Synapse can read it, add its path to
   `app_service_config_files` in `homeserver.yaml`, and restart Synapse. Keep the file secret: its tokens let
   anyone act as the bridge.
6. Start the bridge:

   ```bash
   docker compose up -d
   ```

Then [log in](#logging-in). `docker compose ps` says `healthy` when the bridge has reached the homeserver; if
it doesn't, see `docker compose logs`. If `appservice.port` isn't 29340, set `MAX_BRIDGE_PORT` to it for that
check.

Everything else (Postgres, encryption, double puppeting, other homeservers) works the same as for every mautrix
bridge: see <https://docs.mau.fi/bridges/go/setup.html>.

### Without Docker

Go 1.27+ with CGO (for SQLite) is needed to build the bridge. The settings are the same, except that
`appservice.hostname` can stay as it is if the homeserver runs on the same machine.

```sh
./build.sh                                  # produces ./matrix-max-puppet
./matrix-max-puppet -e -c config.yaml       # writes the config: change it as above
./matrix-max-puppet -g -c config.yaml -r registration.yaml
# register registration.yaml with your homeserver, then:
./matrix-max-puppet -c config.yaml
```

### The encryption key

**Never change `encryption.pickle_key`** once the bridge has run with encryption on, and keep a copy of it
with your backups. It encrypts the bridge's own encryption keys in the database: with another one, the
bridge can't read them any more. The first start puts a random one in place of `generate`.

### Logging in

Start a chat with the bridge bot (`@maxbot:your.server`) and send `login`.
Three login flows are available:

| Flow | How |
|---|---|
| `login phone` | **Works without the MAX app.** Phone number and SMS code, like the Telegram bridge. Uses MAX's mobile protocol, so there's no captcha. Two-factor cloud passwords are supported, and an unregistered number can create an account by entering a name. |
| `login qr` | Scan the QR code with the MAX app on your phone (needs the app). |
| `login token` | Paste an existing web session token (advanced). |

If the SMS code or the password is wrong, the bridge asks for it again, and shows the
password's hint. A login that isn't finished ends after 30 minutes, one with QR codes
after 10.

Logging in again to the same account replaces the earlier session, and the bridge logs
that one out in MAX. Otherwise it would stay in the account's list of devices.

After logging in, the bridge creates portal rooms for your most recent chats
(`network.chat_sync_limit`, default 100).

### Updating

Update by replacing the binary or the image: the database is migrated at the start. Make a
backup of it first, because **there is no way back to a version from before January 2027**:
message IDs then got the chat's ID in front (MAX's IDs are only unique within a chat), and
older versions don't find messages stored in this way. The first start with a newer version takes
about a minute longer per million messages.

[CHANGELOG.md](CHANGELOG.md) says what else has changed. Where the bridge stays, name a version
(`:v0.1.0`) rather than `latest`, and read what's new before you raise it.

A backup of the database is as sensitive as the database: both have the session tokens of your MAX accounts.
[SECURITY.md](SECURITY.md) says what else has to stay secret, and how to report a security problem privately.

### Double puppeting

Double puppeting is handled entirely by bridgev2. The easiest setup is the
appservice method: add your homeserver to `double_puppet.secrets`. See
<https://docs.mau.fi/bridges/general/double-puppeting.html>.

### Backfill

Set `backfill.enabled: true` in the config. It's off by default in bridgev2, and without
it every message sent while the bridge was offline, even for a moment, is missing in
Matrix.

- **New rooms** get the latest `backfill.max_initial_messages` messages of the chat,
  however old they are. Older history isn't fetched: bridgev2's backfill queue
  (`backfill.queue`) only works with Beeper's homeserver, not with Synapse, Dendrite or
  Conduit.
- **After a disconnect** the bridge catches up on every chat that got messages since, also
  on those beyond `network.chat_sync_limit`. A chat without a room gets one, as it would
  have when the message arrived.

Up to `backfill.max_catchup_messages` (default 500) are caught up on in each chat.
If more were missed, the newest ones are bridged and a notice in the room says that
older ones are missing; the same goes for messages that couldn't be fetched. Both
can still be read in MAX.

### Proxy

`network.connection.proxy` is used for everything the bridge exchanges with MAX: all
three kinds of login, and media. It takes `http://`, `https://` and `socks5://`
addresses, with a username and password if needed (special characters in them have to
be percent-encoded). HTTP proxies have to allow `CONNECT` to port 443. The bridge
doesn't start if the address is invalid, and never connects around the proxy.

### Reconnecting

When the connection is lost, the bridge connects again after a few seconds, then after longer
pauses of up to five minutes. Every pause is made longer by a random 20 to 50 %, and several
logins connect one after another, so that they don't all reach MAX at once after an outage.

Then it only syncs the chats in which something has happened in the meantime. The most recent
`network.chat_sync_limit` chats are all synced when the bridge starts, and with the first
reconnect after more than a day.

### When MAX refuses the login

If MAX says that the session is no longer valid, the bridge stops and asks you to log
in again. After a rate limit it keeps the session and tries again after a minute, then
after longer and longer pauses of up to an hour. An error it doesn't know, but which
could mean an invalid session, is retried in the same way seven times (about an hour)
before it's taken for one. The error code is in the log. MAX doesn't document its codes: please
report ones that are handled wrongly.

If MAX already refuses the handshake, before the login, the app version that the bridge presents
is probably too old. The bridge says so, keeps the session and goes on trying, at most once an
hour. [App versions](#app-versions) says what to do.

## Architecture

```
cmd/matrix-max-puppet/        entry point (mxmain)
pkg/maxclient/          MAX protocol client (binary MessagePack frames)
  client.go             connection, request/response matching, keepalive pings
  transport.go          web (WebSocket) and mobile (TLS to api2.oneme.ru) transports
  frame.go              binary framing, LZ4/zstd (de)compression
  msgpack.go            MessagePack <-> JSON
  fingerprint.go        Android device attestation (fingerprints.json, from PyMax)
  auth.go               handshake, SMS, QR, 2FA password, registration, token login
  api.go                messages, edits, reactions, history, chats, contacts
  media.go              photo/file/video upload and media download
  proxy.go              connections through HTTP and SOCKS5 proxies
  redact.go             keeps tokens and the like out of logs and errors
  types.go              protocol types
pkg/connector/          bridgev2 network connector
  connector.go          NetworkConnector
  client.go             NetworkAPI: lifecycle, reconnect, chat sync
  cache.go              known chats and users, limit for media files at the same time
  login.go              QR / phone / token login flows
  handlemax.go          MAX events → bridgev2 remote events
  queue.go              one queue of events per chat, bundled reaction updates
  tomatrix.go           MAX message → Matrix content (formatting, media)
  edits.go              edits made in MAX, without fetching the same media again
  handlematrix.go       Matrix events → MAX requests
  polls.go              polls, votes and results
  groups.go             changes of groups and channels from Matrix, new groups
  fromatrix.go          Matrix HTML → MAX text + formatting elements
  chatinfo.go           chats/users → bridgev2 ChatInfo/UserInfo
  members.go            members of large groups, page by page
  backfill.go           history fetching
  catchup.go            messages missed while disconnected
  startchat.go          resolve user IDs and phone numbers, contact list
  capabilities.go       room features advertised to Matrix clients
update-fingerprints.sh  takes over newer Android app versions from PyMax
```

### Protocol notes

The web client connects to `wss://api.oneme.ru/websocket` (older clients used
`wss://ws-api.oneme.ru/websocket`) with `Origin: https://web.max.ru`. MAX used
to send JSON frames; it now uses a **binary framing**: a 10-byte header
(version byte `10`, `cmd`, int16 `seq`, int16 `opcode`, a compression byte,
24-bit payload length) followed by a **MessagePack** payload. The compression
byte selects none (`0x00`), zstd (`0xFF`) or an LZ4-block factor; the bridge
handles all three (`pkg/maxclient/frame.go`, `msgpack.go`). `cmd` is 0 for
requests and server-pushed events, 1 for responses and 3 for errors.

A session starts with opcode 6 (handshake with user agent and device ID; the
response carries the per-connection `callsSeed`). Then comes either
authentication (17/18 for SMS, 115 for a two-factor password, 288/289/291 for
QR, 23 for registration) or opcode 19 (login with a saved token). On the mobile
transport, login may answer with `login2Flags` instead of the profile and
contacts; the bridge then fetches them with opcode 8 (LOGIN2), as the Android
app does. The connection is kept alive with opcode
1 every 30 seconds. Notifications arrive as opcode 128 (message), 129 (typing),
130 (read mark), 142 (delete), 155/156 (reactions), and so on. See
`pkg/maxclient/opcodes.go`.

The bridge has two transports. QR and token logins use the web WebSocket
(`wss://api.oneme.ru/websocket`). Phone/SMS logins use the **mobile** transport:
a TLS stream to `api2.oneme.ru:443` (anchored to the bundled Russian Trusted
Root CA), presenting the Android app's device attestation. The attestation is
SHA-256 hashes of a known app build (`pkg/maxclient/fingerprints.json`, from the
[PyMax](https://github.com/MaxApiTeam/PyMax) project) combined with a per-connection
seed, and the handshake presents the same app version and its build number. Without the
matching build number MAX still accepts the SMS request (it returns a token) but never
sends the code. A login remembers its transport, so reconnects use the same one.

Some of MAX's file servers also have certificates from the Russian Trusted Root CA. The bridge accepts
them for media from `oneme.ru` and `max.ru` only, never for other hosts or a proxy.

The bridge offers post-quantum key exchange first and P-256 alone last. What MAX agrees on is in the log,
once for each server (`TLS connection`, with `key_exchange`, `post_quantum` and `certificate_keys`).
Nothing is refused for it.

### App versions

What the bridge tells MAX it is:

| Login | Presents | Comes from |
|---|---|---|
| `login phone` | Android app **26.37.1** (build 6900) | the newest entry of `pkg/maxclient/fingerprints.json`, or of `network.connection.fingerprints_file` |
| `login qr`, `login token` | web client **26.11.11** | the bridge, or `network.connection.app_version` in the config |

Last compared on 2027-01-01 with PyMax 2.5.1 (released 2026-12-27), the newest release:
its newest Android version is the same, and the hashes of all eight embedded versions
(26.33.1 to 26.37.1) match. PyMax presents 26.11.8 as its web version.

A workflow compares them every Monday and opens an issue when PyMax has a newer one.

When MAX stops accepting a version, update the bridge. If there's no newer bridge yet:

- **Android:** download PyMax's
  [`apk_fingerprints.json`](https://github.com/MaxApiTeam/PyMax/blob/main/src/pymax/_data/apk_fingerprints.json),
  set `network.connection.fingerprints_file` to its path, and restart the bridge.
  `./update-fingerprints.sh` updates the built-in file in the source.
- **Web:** set `network.connection.app_version` to the version that web.max.ru has now.

Leave both empty otherwise, so that the built-in versions are used and updated with the bridge.
Earlier versions wrote their web version into the config; the bridge ignores the values that
were the defaults then.

### When something breaks

If something stops working after a MAX update, set the log level to `trace`
to see raw frames, and compare with the current web client or PyMax.

**Trace logs contain private data**: messages, names and phone numbers. Look through
them before you share them. Left out are the contents of login requests (phone number,
SMS code, password), tokens, and the query part of links, which gives access to media.

## Tests

```sh
go test -race ./...
```

The tests cover formatting conversion in both directions, protocol type
decoding, and the WebSocket client (request/response matching, errors,
concurrency, upload notifications) against an in-process fake server.
`bridge_test.go` runs the connector in a real bridgev2 bridge between a fake MAX
and a fake Matrix, for catching up after downtime, reconnecting, refused logins, the login
steps, channels, reactions, mentions and what is synced after a reconnect. The proxy tests connect the mobile transport through
fake proxies.

What comes from MAX is decoded with limits on size and depth. Fuzz tests look for data that gets
around them:

```sh
go test ./pkg/maxclient -fuzz FuzzDecodeFrame -fuzztime 1m
go test ./pkg/maxclient -fuzz FuzzMsgpackRoundTrip -fuzztime 1m
```

## Releases

To release, raise `Version` in `cmd/matrix-max-puppet/main.go`, add a section for it to `CHANGELOG.md` (CI
insists on it), and merge. `.github/workflows/build.yml` then pushes the image as `v<version>` and `latest`, and
makes the GitHub release with that section as its text. Other merges only push `sha-<commit>`, and their
version has the commit in it (`v0.1.0+dev.…`).

The workflows name GitHub actions by commit, as a tag can be moved to other code. Dependabot updates the commit
and the version behind it.

## Acknowledgements

Claude Code was very helpful making this.

## License

AGPL-3.0-or-later, like mautrix-telegram. See [LICENSE](LICENSE).
