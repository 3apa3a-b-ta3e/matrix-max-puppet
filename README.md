# matrix-max-puppet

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
> **Status: works against live MAX.** CI builds the image
> `ghcr.io/<owner>/matrix-max-puppet` for amd64 and arm64.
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
| Media | Photos, files, video, audio, stickers | Same, plus captions and voice messages |
| History backfill | ✗ | ✓ (bridgev2 backfill queue) |
| Messages during downtime | Lost in the Matrix → MAX direction | Caught up through backfill |
| Encrypted Matrix rooms | Refused | ✓ (end-to-bridge encryption) |

## Features

**MAX → Matrix**
- [x] Text with formatting (UTF-16 offsets handled correctly for Cyrillic and emoji)
- [x] Photos, videos, files, voice messages, stickers, locations, contacts
- [x] Replies and forwards (forward shown with a "Forwarded from" header)
- [x] Edits and deletions
- [x] Reactions, your own (from other devices) and other users' (chats are subscribed to so MAX pushes them)
- [x] Typing notifications and read receipts
- [x] Service messages (member added/removed, title changed, …) as notices, followed by a member list resync
- [x] Chat names, topics, avatars, members, admins (power levels)
- [x] User names, avatars, phone numbers
- [x] Backfill of history (when enabled in the config)

**Matrix → MAX**
- [x] Text, notices, emotes with formatting
- [x] Images, videos, files, audio (sent as files), GIFs (sent as files to keep animation)
- [x] Captions
- [x] Replies, edits, redactions
- [x] Reactions (MAX allows one reaction per user and message, so a new one replaces the old)
- [x] Read receipts and typing notifications
- [x] Locations (sent as a map link)
- [x] Starting DMs by MAX user ID or phone number (`start-chat`)
- [x] Starting DMs by inviting a `@max_<id>` ghost from a Matrix client
- [x] Phone/SMS login and new-account registration without the MAX app (mobile protocol)

**Known limitations / TODO**
- Reaction pushes only carry counters; who reacted comes from a separate
  request. When MAX doesn't return that list, reactions in DMs are attributed
  from the counters, while in groups only your own reaction is synced.
- Sending voice messages and stickers from Matrix (they're sent as files).
- Polls, calls, stories and bot keyboards are shown as notices or skipped.
- Creating MAX group chats from Matrix.
- Channel post comments.

## Setup

Requirements: Go 1.26+ with CGO (for SQLite) or Docker, and a Matrix
homeserver where you can register appservices (Synapse, Conduit, …).

```sh
./build.sh                                  # produces ./matrix-max-puppet
./matrix-max-puppet -e -c config.yaml             # write example config
$EDITOR config.yaml                         # homeserver, database, permissions, network section
./matrix-max-puppet -g -c config.yaml -r registration.yaml
# register registration.yaml with your homeserver, then:
./matrix-max-puppet -c config.yaml
```

With Docker, run `docker compose up` three times: the first start writes
`data/config.yaml`, the second writes `data/registration.yaml`, and the third
runs the bridge.

General bridge setup (homeserver registration, permissions, encryption) works the same as
for every mautrix bridge: see <https://docs.mau.fi/bridges/go/setup.html>.

### Logging in

Start a chat with the bridge bot (`@maxbot:your.server`) and send `login`.
Three login flows are available:

| Flow | How |
|---|---|
| `login phone` | **Works without the MAX app.** Phone number and SMS code, like the Telegram bridge. Uses MAX's mobile protocol, so there's no captcha. Two-factor cloud passwords are supported, and an unregistered number can create an account by entering a name. |
| `login qr` | Scan the QR code with the MAX app on your phone (needs the app). |
| `login token` | Paste an existing web session token (advanced). |

After logging in, the bridge creates portal rooms for your most recent chats
(`network.chat_sync_limit`, default 100).

### Double puppeting

Double puppeting is handled entirely by bridgev2. The easiest setup is the
appservice method: add your homeserver to `double_puppet.secrets`. See
<https://docs.mau.fi/bridges/general/double-puppeting.html>.

### Backfill

Enable `backfill.enabled: true` in the config to fetch history when portals
are created and to catch up on messages missed while the bridge was offline.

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
  types.go              protocol types
pkg/connector/          bridgev2 network connector
  connector.go          NetworkConnector
  client.go             NetworkAPI: lifecycle, reconnect, chat sync, caches
  login.go              QR / phone / token login flows
  handlemax.go          MAX events → bridgev2 remote events
  tomatrix.go           MAX message → Matrix content (formatting, media)
  handlematrix.go       Matrix events → MAX requests
  fromatrix.go          Matrix HTML → MAX text + formatting elements
  chatinfo.go           chats/users → bridgev2 ChatInfo/UserInfo
  backfill.go           history fetching
  startchat.go          resolve user IDs and phone numbers, contact list
  capabilities.go       room features advertised to Matrix clients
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
PyMax project) combined with a per-connection seed, and the handshake presents
the same app version and its build number. Without the matching build number
MAX still accepts the SMS request (it returns a token) but never sends the code.
When MAX stops accepting the embedded app versions, refresh that file from PyMax
and rebuild; the newest version in it is what phone logins present. A login remembers its transport, so
reconnects use the same one.

If something stops working after a MAX update, set the log level to `trace`
to see raw frames, and compare with the current web client or PyMax.

## Tests

```sh
go test -race ./...
```

The tests cover formatting conversion in both directions, protocol type
decoding, and the WebSocket client (request/response matching, errors,
concurrency, upload notifications) against an in-process fake server.

## Acknowledgements

Claude Code was very helpful making this.

## License

AGPL-3.0-or-later, like mautrix-telegram. See [LICENSE](LICENSE).
