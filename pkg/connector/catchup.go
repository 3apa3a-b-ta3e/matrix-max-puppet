// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/simplevent"
	"maunium.net/go/mautrix/event"

	"matrix-max-puppet/pkg/maxclient"
)

// Catching up on the messages missed while the bridge was disconnected starts at the last bridged
// message. So once a newer one is bridged, those missed before it are never asked for. That's why
// each chat is caught up on before its first new message on a connection, whether that comes from MAX
// (queueCatchUp) or from Matrix (catchUpBeforeSending), and not only when the chats are synced: that
// takes a while, and doesn't include all chats.

type catchUpState int

const (
	catchUpNone catchUpState = iota
	catchUpQueued
	catchUpDone
)

// catchUps contains how far catching up on each chat is, for one connection.
type catchUps struct {
	lock  sync.Mutex
	chats map[int64]catchUpState
}

func newCatchUps() *catchUps {
	return &catchUps{chats: make(map[int64]catchUpState)}
}

func (c *catchUps) get(chatID int64) catchUpState {
	c.lock.Lock()
	defer c.lock.Unlock()
	return c.chats[chatID]
}

func (c *catchUps) set(chatID int64, state catchUpState) {
	c.lock.Lock()
	defer c.lock.Unlock()
	c.chats[chatID] = state
}

// newestMessageTime is given to FetchMessages with a resync: the time (unix ms) of the newest
// message the chat is known to have.
type newestMessageTime int64

// queueCatchUp is called before a new message is queued, and queues a resync if the chat hasn't been
// caught up on yet.
func (mc *MaxClient) queueCatchUp(ctx context.Context, portalKey networkid.PortalKey, chatID int64, msgTime time.Time) {
	catchUps := mc.catchUps.Load()
	if catchUps.get(chatID) != catchUpNone {
		return
	}
	// A new room gets the latest messages when it's created. This reads the database because the
	// portal's own fields must not be read while the room is being created.
	portal, err := mc.main.Bridge.DB.Portal.GetByKey(ctx, portalKey)
	if err != nil {
		zerolog.Ctx(ctx).Err(err).Int64("chat_id", chatID).Msg("Failed to check whether the chat has a room")
	} else if portal == nil || portal.MXID == "" {
		return
	}
	catchUps.set(chatID, catchUpQueued)
	mc.userLogin.QueueRemoteEvent(&simplevent.ChatResync{
		EventMeta: simplevent.EventMeta{
			Type:         bridgev2.RemoteEventChatResync,
			PortalKey:    portalKey,
			CreatePortal: true,
			Timestamp:    msgTime,
			LogContext: func(c zerolog.Context) zerolog.Context {
				return c.Int64("chat_id", chatID).Str("reason", "catching up before a new message")
			},
		},
		LatestMessageTS:     msgTime,
		BundledBackfillData: newestMessageTime(msgTime.UnixMilli()),
	})
}

// catchUpBeforeSending is called before a message from Matrix is sent, and catches up on the chat
// right away if that hasn't been done yet: a resync that is only queued would come too late.
func (mc *MaxClient) catchUpBeforeSending(ctx context.Context, portal *bridgev2.Portal, chatID int64) {
	if !mc.main.Bridge.Config.Backfill.Enabled || mc.catchUps.Load().get(chatID) == catchUpDone {
		return
	}
	last, err := mc.main.Bridge.DB.Message.GetLastPartAtOrBeforeTime(ctx, portal.PortalKey, time.Now().Add(10*time.Second))
	if err != nil {
		zerolog.Ctx(ctx).Err(err).Msg("Failed to get the last bridged message to catch up before sending")
		return
	} else if last == nil {
		return
	}
	// This runs in the portal's event loop, like the resyncs. bridgev2 has no public function for it.
	//lint:ignore SA1019 see above
	portal.Internal().DoForwardBackfill(ctx, mc.userLogin, last, newestMessageTime(time.Now().UnixMilli()))
}

// noteMissed is called when a new message is bridged. If catching up on the chat has failed before,
// it's too late for that now, so the room is told.
func (mc *MaxClient) noteMissed(ctx context.Context, portal *bridgev2.Portal, chatID int64) {
	if _, missed := mc.missed.LoadAndDelete(chatID); !missed {
		return
	}
	zerolog.Ctx(ctx).Warn().Int64("chat_id", chatID).Msg("Messages missed while disconnected could not be fetched and are skipped")
	mc.sendNotice(ctx, portal, "The messages that arrived here while the bridge was disconnected could not be fetched. "+
		"Open MAX to see whether there are any.")
}

// sendNotice sends a message by the bridge bot to a room.
func (mc *MaxClient) sendNotice(ctx context.Context, portal *bridgev2.Portal, text string) {
	_, err := mc.main.Bridge.Bot.SendMessage(ctx, portal.MXID, event.EventMessage, &event.Content{
		Parsed: &event.MessageEventContent{MsgType: event.MsgNotice, Body: text},
	}, nil)
	if err != nil {
		zerolog.Ctx(ctx).Warn().Err(err).Msg("Failed to send a notice to the room")
	}
}

// historyFetcher is the part of maxclient.Client that reads the messages of a chat.
type historyFetcher interface {
	GetHistory(ctx context.Context, chatID, from int64, backward, forward int) ([]*maxclient.Message, error)
}

var historyRetryDelay = 2 * time.Second

// getHistory is GetHistory with a second and third attempt: what isn't caught up on now is not
// asked for again once newer messages are bridged.
func getHistory(ctx context.Context, cli historyFetcher, chatID, from int64, backward, forward int) ([]*maxclient.Message, error) {
	for attempt := 1; ; attempt++ {
		msgs, err := cli.GetHistory(ctx, chatID, from, backward, forward)
		if err == nil || attempt == 3 || ctx.Err() != nil ||
			errors.Is(err, maxclient.ErrClosed) || errors.Is(err, maxclient.ErrNotConnected) {
			return msgs, err
		}
		zerolog.Ctx(ctx).Warn().Err(err).Int("attempt", attempt).Msg("Failed to fetch MAX history, retrying")
		select {
		case <-time.After(historyRetryDelay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// fetchNewer fetches the messages of a chat from the given time (unix ms) on, oldest first, without
// the last bridged one (0 for none). If there are more than limit, it returns the newest ones, and
// skipped is true. newest is the time of the newest message the chat is known to have, 0 if that
// isn't known.
func fetchNewer(ctx context.Context, cli historyFetcher, chatID, since, lastBridged, newest int64, limit int) (msgs []*maxclient.Message, skipped bool, err error) {
	seen := map[maxclient.Int]bool{maxclient.Int(lastBridged): true}
	add := func(page []*maxclient.Message) {
		for _, msg := range page {
			if int64(msg.Time) >= since && !seen[msg.ID] {
				seen[msg.ID] = true
				msgs = append(msgs, msg)
			}
		}
	}
	// Usually everything fits in the first page. It starts a millisecond earlier in case MAX leaves
	// out the start: others may have been sent in the same millisecond as the last bridged message.
	page, err := getHistory(ctx, cli, chatID, since-1, 0, maxHistoryBatch)
	if err != nil {
		return nil, false, err
	}
	add(page)
	reached := since // everything up to here has been fetched
	if len(page) > 0 {
		reached = max(reached, int64(page[len(page)-1].Time))
	}
	// The rest is fetched from the end backwards, so that it's the oldest messages that are missing
	// if there are too many. One less than asked for may already be a full page: MAX may count the
	// message at the start.
	complete := len(page) < maxHistoryBatch-1 && reached >= newest
	from := max(time.Now().UnixMilli(), newest, reached) + 1
	for fromEnd := 0; !complete && fromEnd < limit; {
		if page, err = getHistory(ctx, cli, chatID, from, maxHistoryBatch, 0); err != nil {
			return nil, false, err
		}
		if len(page) == 0 {
			complete = true // there is nothing older
			break
		}
		before := len(msgs)
		add(page)
		fromEnd += len(msgs) - before
		oldest := int64(page[0].Time)
		complete = oldest <= reached
		// One more than the oldest, for others sent in the same millisecond
		next := oldest + 1
		if next >= from {
			next = oldest
		}
		if next >= from {
			// Only the oldest one again: there is nothing older. Anything else is a server that
			// doesn't go back further.
			complete = int64(page[len(page)-1].Time) <= from
			break
		}
		from = next
	}
	slices.SortFunc(msgs, func(a, b *maxclient.Message) int {
		return cmp.Or(cmp.Compare(a.Time, b.Time), cmp.Compare(a.ID, b.ID))
	})
	if len(msgs) > limit {
		msgs = msgs[len(msgs)-limit:]
		complete = false
	}
	return msgs, !complete, nil
}
