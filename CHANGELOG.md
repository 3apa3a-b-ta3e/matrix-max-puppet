# Changelog

The newest version is at the top. Each version is a
[release](https://github.com/3apa3a-b-ta3e/matrix-max-puppet/releases) and an image,
`ghcr.io/3apa3a-b-ta3e/matrix-max-puppet:v<version>`. Commits between releases have an image too, `sha-…`, for
trying them. What they bring is under "Unreleased" here.

## 0.1.0 (January 2027)

The first numbered release. What follows is new compared with the images from before January 2027.

**Before you update:** message IDs in the database get the chat's ID in front at the first start
([#30](https://github.com/3apa3a-b-ta3e/matrix-max-puppet/pull/30)). Versions from before that can't use
the database any more, so make a backup first.

**Added**
- Newer Android app versions can be used without updating the bridge
  (`network.connection.fingerprints_file`), and the bridge says when MAX refuses its version.
- Mentions in both directions. Channel posts are shown as the channel's.
- A wrong SMS code or password can be entered again. Logins that aren't finished end by themselves.
- Messages missed while disconnected are caught up on in all chats, with a notice if some are missing.
- HTTP and SOCKS5 proxies for everything, also for phone logins and media.
- A health check in the image, and a Russian README.
- All members of large groups, up to `max_member_sync`, and not only those that MAX sends along.
- Chats marked as unread in MAX, and changes of your own name there.
- The log says what events look like that the bridge doesn't know, without their contents.
- `start-chat` takes Russian mobile numbers without `+7`. Clients can show the MAX address book.
- Voice messages from Matrix are voice messages in MAX.
- Names, topics, pictures and members of groups and channels can be changed from Matrix, and new groups
  made with `create-group`. **Note:** until now, such changes only happened in the Matrix room. Now they
  change the chat in MAX for everyone, so removing someone from the room removes them from the group.
- Polls, in both directions. You can vote from Matrix, and `poll-results` shows how a poll stands.
- The log says what each of MAX's servers agrees on for TLS: the key exchange, whether it is post-quantum,
  and the certificates' keys.

**Changed**
- After a reconnect, only the chats in which something has happened are synced. Pauses are random, and
  several logins don't connect at the same moment.
- `app_version` and `user_agent` are empty in the config by default. The former default values are
  ignored, so that the built-in ones are used.
- Large files go through temporary files instead of memory, at most four at a time in each direction.
- Settings under `network.connection` that can't work stop the start with a clear message. That includes
  `ping_interval_seconds` under 5 or over 300.
- After a rate limit or an unknown error the session is kept, and the login is tried again later.
- The Go module is `github.com/3apa3a-b-ta3e/matrix-max-puppet`.
- Go 1.27 is needed to build the bridge. The image is based on Alpine 3.25, and mautrix-go is 0.34: it
  adds to the database at the first start, and versions from before can still use it.

**Fixed**
- Messages from different chats with the same ID were mixed up.
- Events of a chat could be handled in the wrong order, and many reactions caused as many requests.
- Voice messages and stickers from Matrix were refused, and so were images and videos in formats like
  HEIC and MKV.
- Edits fetched and sent the same media again.
- The size limit only applied to files from Matrix if the client gave their size correctly. Empty files
  are refused now.
- An edit on the phone within a minute after one in Matrix could be ignored.
- Reading an older message could mark the newer ones as read in MAX.
- Code blocks, quotes and links with formatting inside came apart into several.
- The contact list had everyone the bridge had heard of.
- Files on MAX's servers with Russian certificates couldn't be downloaded.
- Data from MAX could make the bridge use any amount of memory; now there are limits.
- Tokens, phone numbers and passwords could get into the log.
