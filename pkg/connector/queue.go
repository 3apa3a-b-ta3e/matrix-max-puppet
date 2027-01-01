// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"context"
	"sync"
	"time"
)

// maxConcurrentChats is how many chats' events are handled at the same time. Most need no requests to
// MAX, so this is for when MAX is slow.
const maxConcurrentChats = 16

// maxQueuedEvents is how many events may wait in all chats together, and how many more before that.
var maxQueuedEvents = 2048

// reactionDelay is how long the reactions on a message are collected before they are fetched.
var reactionDelay = time.Second

// chatQueues handles the events of each chat in order, without one chat waiting for another: some
// events need requests to MAX, which can take long.
type chatQueues struct {
	ctx      context.Context // ends when the client disconnects
	room     chan struct{}   // one for each waiting event
	handling chan struct{}   // one for each event being handled

	lock    sync.Mutex
	waiting map[int64][]func(context.Context) // the chats that have a goroutine
}

func newChatQueues(ctx context.Context) *chatQueues {
	return &chatQueues{
		ctx:      ctx,
		room:     make(chan struct{}, maxQueuedEvents),
		handling: make(chan struct{}, maxConcurrentChats),
		waiting:  make(map[int64][]func(context.Context)),
	}
}

// add queues something to do for a chat (0 for what belongs to none). It only waits if there are far
// too many events already.
func (q *chatQueues) add(chatID int64, do func(ctx context.Context)) {
	select {
	case q.room <- struct{}{}:
	case <-q.ctx.Done():
		return
	}
	q.lock.Lock()
	defer q.lock.Unlock()
	queue, running := q.waiting[chatID]
	q.waiting[chatID] = append(queue, do)
	if !running {
		go q.run(chatID)
	}
}

func (q *chatQueues) run(chatID int64) {
	for {
		q.lock.Lock()
		queue := q.waiting[chatID]
		if len(queue) == 0 || q.ctx.Err() != nil {
			delete(q.waiting, chatID)
			q.lock.Unlock()
			return
		}
		do := queue[0]
		q.waiting[chatID] = queue[1:]
		q.lock.Unlock()
		<-q.room
		select {
		case q.handling <- struct{}{}:
			do(q.ctx)
			<-q.handling
		case <-q.ctx.Done():
		}
	}
}

// reactionQueue collects what is known about the reactions on a message, so that many reactions
// within a short time need only one request.
type reactionQueue struct {
	lock    sync.Mutex
	pending map[[2]int64]*reactionUpdate // by chat and message ID
}

// add returns true if the update is the first one for its message: the caller then has to take it
// after reactionDelay.
func (r *reactionQueue) add(upd *reactionUpdate) (first bool) {
	key := [2]int64{upd.chatID, upd.msgID}
	r.lock.Lock()
	defer r.lock.Unlock()
	if r.pending == nil {
		r.pending = make(map[[2]int64]*reactionUpdate)
	}
	if prev := r.pending[key]; prev != nil {
		prev.merge(upd)
		return false
	}
	r.pending[key] = upd
	return true
}

func (r *reactionQueue) take(chatID, msgID int64) *reactionUpdate {
	key := [2]int64{chatID, msgID}
	r.lock.Lock()
	defer r.lock.Unlock()
	upd := r.pending[key]
	delete(r.pending, key)
	return upd
}
