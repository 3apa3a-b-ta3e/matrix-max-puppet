// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"context"
	"slices"
	"time"

	"github.com/rs/zerolog"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

// MAX only sends some of the members along with a large group. The others are fetched page by page.

const (
	memberPage = 50
	// memberListAge is how long a list is kept, even if the number of members changes: in a large group
	// that happens all the time.
	memberListAge = time.Hour
	// memberListMaxAge is how long it's kept if the number of members doesn't change.
	memberListMaxAge = 24 * time.Hour
)

var memberPagePause = 300 * time.Millisecond

type memberList struct {
	ids     []int64
	count   int // how many members the group had then
	fetched time.Time
}

func (l *memberList) usable(count int) bool {
	age := time.Since(l.fetched)
	return age < memberListAge || l.count == count && age < memberListMaxAge
}

// chatMembers returns the members of a group or channel, at most max_member_sync of them, and whether these
// are all.
func (mc *MaxClient) chatMembers(ctx context.Context, chat *maxclient.Chat) (ids []int64, full bool) {
	ids = chat.ParticipantIDs()
	limit := mc.main.Config.MaxMemberSync
	wanted := chat.ParticipantsCount
	if limit > 0 {
		wanted = min(wanted, limit)
	}
	// In channels, only the admins can see who reads them
	if len(ids) < wanted && chat.Type == maxclient.ChatTypeChat {
		list := mc.memberLists.get(int64(chat.ID))
		if list == nil || !list.usable(chat.ParticipantsCount) {
			list = &memberList{ids: mc.fetchMembers(ctx, int64(chat.ID), wanted), count: chat.ParticipantsCount, fetched: time.Now()}
			if ctx.Err() == nil {
				mc.memberLists.put(int64(chat.ID), list)
			}
		}
		ids = append(ids, list.ids...)
		slices.Sort(ids)
		ids = slices.Compact(ids)
		// An older list may have members who have left
		full = list.count == chat.ParticipantsCount
	} else {
		full = true
	}
	if limit > 0 && len(ids) > limit {
		return ids[:limit], false
	}
	return ids, full && len(ids) >= chat.ParticipantsCount
}

// fetchMembers returns what it could get.
func (mc *MaxClient) fetchMembers(ctx context.Context, chatID int64, wanted int) (ids []int64) {
	log := zerolog.Ctx(ctx).With().Int64("chat_id", chatID).Logger()
	cli, err := mc.requireClient()
	if err != nil {
		return nil
	}
	seen := make(map[int64]bool)
	for marker := int64(0); len(ids) < wanted; {
		users, next, err := cli.GetChatMembers(ctx, chatID, marker, memberPage)
		if err != nil {
			log.Warn().Err(err).Int("members", len(ids)).Msg("Failed to get the members of a group")
			break
		}
		before := len(ids)
		for _, user := range users {
			if id := int64(user.ID); !seen[id] {
				seen[id] = true
				ids = append(ids, id)
				mc.cacheUser(user) // so that their names aren't requested one by one
			}
		}
		if next == 0 || next == marker || len(ids) == before {
			break
		}
		marker = next
		select {
		case <-ctx.Done():
			return ids
		case <-time.After(withJitter(memberPagePause)):
		}
	}
	log.Debug().Int("members", len(ids)).Int("wanted", wanted).Msg("Fetched the members of a group")
	return ids
}
