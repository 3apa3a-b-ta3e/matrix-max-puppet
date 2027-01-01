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
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/simplevent"
	"maunium.net/go/mautrix/bridgev2/status"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

const (
	StateCodeConnectFailed status.BridgeStateErrorCode = "max-connect-failed"
	StateCodeLoginRefused  status.BridgeStateErrorCode = "max-login-refused"
	StateCodeOldVersion    status.BridgeStateErrorCode = "max-version-refused"
	StateCodeLoggedOut     status.BridgeStateErrorCode = "max-logged-out"
	StateCodeNotLoggedIn   status.BridgeStateErrorCode = "max-not-logged-in"
)

func init() {
	status.BridgeStateHumanErrors.Update(status.BridgeStateErrorMap{
		StateCodeConnectFailed: "Failed to connect to MAX",
		StateCodeLoginRefused:  "MAX refuses the login at the moment, the bridge will try again",
		StateCodeOldVersion:    "MAX refuses the connection, maybe because of the app version that the bridge presents. Please update the bridge",
		StateCodeLoggedOut:     "Logged out from MAX, please log in again",
		StateCodeNotLoggedIn:   "Not logged in to MAX",
	})
}

// MaxClient is the per-login NetworkAPI implementation.
type MaxClient struct {
	main      *MaxConnector
	userLogin *bridgev2.UserLogin
	log       zerolog.Logger
	selfID    int64

	clientLock sync.RWMutex
	client     *maxclient.Client

	stopLock sync.Mutex
	stop     context.CancelFunc
	runDone  chan struct{} // closed when the last started runLoop has ended
	loggedIn atomic.Bool

	chatCache     map[int64]*maxclient.Chat
	chatCacheLock sync.RWMutex
	userCache     map[int64]*maxclient.User
	userCacheLock sync.RWMutex

	// subscribed contains the chats subscribed to on the current connection.
	subscribed     map[int64]bool
	subscribedLock sync.Mutex

	// catchUps belongs to the current connection.
	catchUps atomic.Pointer[catchUps]
	// missed contains the chats (int64) in which catching up has failed.
	missed sync.Map

	// unsynced contains the chats whose sync after a login wasn't finished.
	unsynced     sync.Map     // chat ID -> true
	lastFullSync atomic.Int64 // unix time

	// reactions contains the reactions that will be synced in a moment.
	reactions reactionQueue

	// recentEdits contains the messages edited from Matrix, to ignore the echoes of that.
	recentEdits sync.Map // networkid.MessageID -> time.Time
}

const editEchoWindow = time.Minute

func (mc *MaxClient) markEditedFromMatrix(msgID networkid.MessageID) {
	mc.recentEdits.Store(msgID, time.Now())
}

// isEditEcho returns true if the edit was recently made from Matrix.
func (mc *MaxClient) isEditEcho(msgID networkid.MessageID) bool {
	val, ok := mc.recentEdits.LoadAndDelete(msgID)
	return ok && time.Since(val.(time.Time)) < editEchoWindow
}

var (
	_ bridgev2.NetworkAPI                    = (*MaxClient)(nil)
	_ bridgev2.NetworkAPIWithUserID          = (*MaxClient)(nil)
	_ bridgev2.EditHandlingNetworkAPI        = (*MaxClient)(nil)
	_ bridgev2.RedactionHandlingNetworkAPI   = (*MaxClient)(nil)
	_ bridgev2.ReactionHandlingNetworkAPI    = (*MaxClient)(nil)
	_ bridgev2.ReadReceiptHandlingNetworkAPI = (*MaxClient)(nil)
	_ bridgev2.TypingHandlingNetworkAPI      = (*MaxClient)(nil)
	_ bridgev2.BackfillingNetworkAPI         = (*MaxClient)(nil)
	_ bridgev2.IdentifierResolvingNetworkAPI = (*MaxClient)(nil)
	_ bridgev2.GhostDMCreatingNetworkAPI     = (*MaxClient)(nil)
	_ bridgev2.ContactListingNetworkAPI      = (*MaxClient)(nil)
)

func newMaxClient(main *MaxConnector, login *bridgev2.UserLogin) *MaxClient {
	selfID, _ := strconv.ParseInt(string(login.ID), 10, 64)
	mc := &MaxClient{
		main:      main,
		userLogin: login,
		log:       login.Log.With().Str("component", "max client").Logger(),
		selfID:    selfID,
		chatCache: make(map[int64]*maxclient.Chat),
		userCache: make(map[int64]*maxclient.User),
	}
	mc.catchUps.Store(newCatchUps())
	return mc
}

func (mc *MaxClient) meta() *UserLoginMetadata {
	return mc.userLogin.Metadata.(*UserLoginMetadata)
}

func (mc *MaxClient) getClient() *maxclient.Client {
	mc.clientLock.RLock()
	defer mc.clientLock.RUnlock()
	return mc.client
}

var errNotConnected = errors.New("not connected to MAX")

// requireClient returns the active client or an error if the bridge isn't connected.
func (mc *MaxClient) requireClient() (*maxclient.Client, error) {
	cli := mc.getClient()
	if cli == nil || !mc.loggedIn.Load() {
		return nil, errNotConnected
	}
	return cli, nil
}

func (mc *MaxClient) GetUserID() networkid.UserID {
	return makeUserID(mc.selfID)
}

func (mc *MaxClient) IsThisUser(_ context.Context, userID networkid.UserID) bool {
	return userID == makeUserID(mc.selfID)
}

func (mc *MaxClient) IsLoggedIn() bool {
	return mc.meta().Token != ""
}

func (mc *MaxClient) Connect(ctx context.Context) {
	if mc.meta().Token == "" {
		mc.userLogin.BridgeState.Send(status.BridgeState{
			StateEvent: status.StateBadCredentials,
			Error:      StateCodeNotLoggedIn,
		})
		return
	}
	mc.stopLock.Lock()
	if mc.stop != nil {
		mc.stop()
	}
	runCtx, cancel := context.WithCancel(mc.log.WithContext(mc.main.Bridge.BackgroundCtx))
	mc.stop = cancel
	previous, done := mc.runDone, make(chan struct{})
	mc.runDone = done
	mc.stopLock.Unlock()

	events := make(chan *maxclient.Frame, maxQueuedEvents)
	go mc.eventLoop(runCtx, events, newChatQueues(runCtx))
	go func() {
		defer close(done)
		if previous != nil {
			<-previous // it resets loggedIn and the client when it ends
		}
		if runCtx.Err() == nil {
			mc.runLoop(runCtx, events)
		}
	}()
}

func (mc *MaxClient) Disconnect() {
	mc.stopLock.Lock()
	if mc.stop != nil {
		mc.stop()
		mc.stop = nil
	}
	done := mc.runDone
	mc.stopLock.Unlock()
	mc.clientLock.Lock()
	if mc.client != nil {
		mc.client.Close()
		mc.client = nil
	}
	mc.clientLock.Unlock()
	mc.loggedIn.Store(false)
	// The loop may be saving the login, which the caller is often about to change or delete
	if done != nil {
		select {
		case <-done:
		case <-time.After(disconnectTimeout):
			mc.log.Warn().Msg("The connection to MAX is still busy, not waiting for it any longer")
		}
	}
}

// disconnectTimeout is how long Disconnect waits for what the connection is doing.
const disconnectTimeout = 5 * time.Second

// endSession logs out from MAX and disconnects.
func (mc *MaxClient) endSession(ctx context.Context) {
	if cli := mc.getClient(); cli != nil && mc.loggedIn.Load() {
		if err := cli.Logout(ctx); err != nil {
			mc.log.Warn().Err(err).Msg("Failed to log out from MAX")
		}
	}
	mc.Disconnect()
}

func (mc *MaxClient) LogoutRemote(ctx context.Context) {
	mc.endSession(ctx)
	meta := mc.meta()
	meta.Token = ""
	meta.ChatsSync = 0
}

const (
	// When MAX refuses the login, the pause before the next attempt starts here and doubles.
	firstRefusalPause = time.Minute
	maxRefusalPause   = time.Hour
	// maxUnknownRefusals is how often in a row (over about an hour) a login may be refused with an
	// unknown error that could mean an invalid token before it's taken for one.
	maxUnknownRefusals = 7
)

// afterRefusal decides what to do when MAX has refused the login the given number of times in a
// row: stop reconnecting, or pause for longer than after a lost connection (0: no longer than that).
func afterRefusal(err *maxclient.Error, refusals int) (pause time.Duration, giveUp bool) {
	switch {
	case err.IsInvalidToken():
		return 0, true
	case err.MayBeOldVersion():
		return refusalPause(refusals), false
	case err.MayBeInvalidToken() && refusals >= maxUnknownRefusals:
		return 0, true
	case err.MayBeInvalidToken(), err.IsRateLimit():
		return refusalPause(refusals), false
	default:
		return 0, false
	}
}

func refusalPause(refusals int) time.Duration {
	pause := firstRefusalPause
	for i := 1; i < refusals && pause < maxRefusalPause; i++ {
		pause *= 2
	}
	return min(pause, maxRefusalPause)
}

// withJitter makes a pause 20 to 50 % longer, so that not everyone comes back at the same moment after an
// outage.
func withJitter(pause time.Duration) time.Duration {
	return pause + time.Duration((0.2+0.3*rand.Float64())*float64(pause))
}

// connectSlots spreads the connections of different logins: after a start or an outage they would all be
// made at once, from the same address.
type connectSlots struct {
	lock sync.Mutex
	next time.Time
	last networkid.UserLoginID
}

// take returns how long the login has to wait before it connects.
func (s *connectSlots) take(login networkid.UserLoginID, now time.Time) time.Duration {
	s.lock.Lock()
	defer s.lock.Unlock()
	wait := max(s.next.Sub(now), 0)
	if login == s.last {
		wait = 0
	}
	s.last = login
	s.next = now.Add(wait + time.Second + rand.N(2*time.Second))
	return wait
}

// runLoop keeps the connection alive, reconnecting with exponential backoff.
func (mc *MaxClient) runLoop(ctx context.Context, events chan *maxclient.Frame) {
	backoff := 2 * time.Second
	refusals := 0
	for {
		started := time.Now()
		err := mc.connectOnce(ctx, events)
		if mc.loggedIn.Swap(false) {
			refusals = 0
		}
		mc.clientLock.Lock()
		mc.client = nil
		mc.clientLock.Unlock()
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > 2*time.Minute {
			backoff = 2 * time.Second
		}
		var apiErr *maxclient.Error
		if errors.As(err, &apiErr) && (apiErr.Opcode == maxclient.OpLogin || apiErr.Opcode == maxclient.OpSessionInit) {
			refusals++
			pause, giveUp := afterRefusal(apiErr, refusals)
			if giveUp {
				mc.log.Err(err).Str("error_code", apiErr.Code).Int("refusals", refusals).Msg("MAX rejected the session token")
				mc.userLogin.BridgeState.Send(status.BridgeState{
					StateEvent: status.StateBadCredentials,
					Error:      StateCodeLoggedOut,
					Message:    apiErr.Error(),
				})
				return
			}
			if pause > 0 {
				pause = withJitter(pause).Round(time.Second)
				stateCode := StateCodeLoginRefused
				if apiErr.MayBeOldVersion() {
					stateCode = StateCodeOldVersion
				}
				mc.log.Warn().Err(err).Str("error_code", apiErr.Code).Int("refusals", refusals).
					Stringer("retry_in", pause).Msg("MAX refused the login, keeping the session")
				mc.userLogin.BridgeState.Send(status.BridgeState{
					StateEvent: status.StateTransientDisconnect,
					Error:      stateCode,
					Message:    fmt.Sprintf("%v (next attempt in %s)", apiErr, pause),
				})
				select {
				case <-time.After(pause):
				case <-ctx.Done():
					return
				}
				continue
			}
		}
		pause := withJitter(backoff)
		mc.log.Warn().Err(err).Stringer("retry_in", pause).Msg("Disconnected from MAX")
		mc.userLogin.BridgeState.Send(status.BridgeState{
			StateEvent: status.StateTransientDisconnect,
			Error:      StateCodeConnectFailed,
			Message:    fmt.Sprintf("%v", err),
		})
		select {
		case <-time.After(pause):
		case <-ctx.Done():
			return
		}
		backoff = min(backoff*2, 5*time.Minute)
	}
}

func (mc *MaxClient) connectOnce(ctx context.Context, events chan *maxclient.Frame) error {
	mc.userLogin.BridgeState.Send(status.BridgeState{StateEvent: status.StateConnecting})
	select {
	case <-time.After(mc.main.slots.take(mc.userLogin.ID, time.Now())):
	case <-ctx.Done():
		return ctx.Err()
	}
	meta := mc.meta()
	cli := maxclient.New(mc.main.Config.clientConfig(meta.DeviceID, meta.InstanceID, meta.Mobile), mc.log.With().Str("component", "max transport").Logger())
	var tooMany atomic.Bool
	cli.SetEventHandler(func(frame *maxclient.Frame) {
		if tooMany.Load() {
			return
		}
		select {
		case events <- frame:
		default:
			// What is dropped here can only be caught up on with a new connection
			tooMany.Store(true)
			mc.log.Error().Int("opcode", int(frame.Opcode)).Msg("Too many events are waiting, reconnecting to catch up on the next ones")
			go cli.Close()
		}
	})
	if err := cli.Connect(ctx); err != nil {
		return err
	}
	defer cli.Close()
	if err := cli.Handshake(ctx); err != nil {
		return fmt.Errorf("handshake failed: %w", err)
	}
	resp, err := cli.Login(ctx, meta.Token, maxclient.SyncState{}, 40)
	if err != nil {
		return err
	}
	if int64(resp.Profile.Contact.ID) != mc.selfID {
		return fmt.Errorf("logged in as unexpected user %d", resp.Profile.Contact.ID)
	}
	mc.subscribedLock.Lock()
	mc.subscribed = make(map[int64]bool)
	mc.subscribedLock.Unlock()
	mc.catchUps.Store(newCatchUps())
	mc.clientLock.Lock()
	mc.client = cli
	mc.clientLock.Unlock()
	mc.loggedIn.Store(true)

	self := resp.Profile.Contact
	mc.cacheUser(&self)
	for _, contact := range resp.Contacts {
		mc.cacheUser(contact)
	}
	mc.updateRemoteProfile(ctx, &self)
	needSave := false
	// MAX may rotate the session token on login; the old one may stop working.
	if resp.Token != "" && resp.Token != meta.Token {
		mc.log.Info().Msg("MAX issued a new session token, saving it")
		meta.Token = resp.Token
		needSave = true
	}
	if needSave {
		if err = mc.userLogin.Save(ctx); err != nil {
			mc.log.Warn().Err(err).Msg("Failed to save user login")
		}
	}
	mc.userLogin.BridgeState.Send(status.BridgeState{StateEvent: status.StateConnected})
	mc.log.Info().Int("chats", len(resp.Chats)).Msg("Connected to MAX")

	loginTime, connected := int64(resp.Time), time.Now()
	if loginTime == 0 {
		loginTime = connected.UnixMilli()
	}
	synced := make(chan struct{}) // closed if the chats could be synced
	since := meta.ChatsSync
	syncEnded := make(chan struct{})
	go func() {
		defer close(syncEnded)
		if mc.syncChats(ctx, cli, resp.Chats, since) {
			close(synced)
		}
		mc.subscribeChats(ctx, cli, len(resp.Chats))
	}()
	defer func() { // so that it doesn't get in the way of the next connection's
		cli.Close()
		<-syncEnded
	}()

	// What arrives from now on is bridged, so after the next login only what is newer than this has to
	// be caught up on. It's saved now and then, a little behind in case the connection is dead already.
	save := func(until int64) {
		if until <= meta.ChatsSync {
			return
		}
		meta.ChatsSync = until
		if err := mc.userLogin.Save(ctx); err != nil && ctx.Err() == nil {
			mc.log.Warn().Err(err).Msg("Failed to save up to when the chats are synced")
		}
	}
	ticker := time.NewTicker(syncMarkerInterval)
	defer ticker.Stop()
	isSynced := false
	for {
		select {
		case <-synced:
			synced, isSynced = nil, true
			save(loginTime)
		case <-ticker.C:
			if isSynced && !tooMany.Load() {
				save(loginTime + (time.Since(connected) - syncMarkerInterval).Milliseconds())
			}
		case <-cli.Done():
			if tooMany.Load() {
				return errTooManyEvents
			}
			return cli.Err()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// syncMarkerInterval is how often the time up to which the chats are synced is saved.
const syncMarkerInterval = 5 * time.Minute

var errTooManyEvents = errors.New("too many events were waiting")

func (mc *MaxClient) updateRemoteProfile(ctx context.Context, self *maxclient.User) {
	name := self.FullName()
	phone := self.PhoneString()
	changed := mc.userLogin.RemoteName != name ||
		mc.userLogin.RemoteProfile.Name != name ||
		mc.userLogin.RemoteProfile.Phone != phone
	if !changed {
		return
	}
	mc.userLogin.RemoteName = name
	mc.userLogin.RemoteProfile.Name = name
	mc.userLogin.RemoteProfile.Phone = phone
	if err := mc.userLogin.Save(ctx); err != nil {
		mc.log.Warn().Err(err).Msg("Failed to save remote profile")
	}
}

// fullSyncInterval is how often the most recent chats are all synced, and not only those in which
// something has happened.
const fullSyncInterval = 24 * time.Hour

// syncChats creates or updates portals for chats in which something has happened since the given time
// (unix ms, 0 if that isn't known). When the bridge starts, and then at most once a day, it does that for
// the most recent chats in any case. It returns false if that failed.
func (mc *MaxClient) syncChats(ctx context.Context, cli *maxclient.Client, initial []*maxclient.Chat, since int64) bool {
	started := time.Now()
	full := since == 0 || started.Sub(time.Unix(mc.lastFullSync.Load(), 0)) > fullSyncInterval
	limit := mc.main.Config.ChatSyncLimit
	oldest := int64(0) // when something last happened in the last chat of the list so far
	known := make(map[int64]bool, len(initial))
	synced := 0
	// Each page is queued before the next one is requested, to catch up on the chats before
	// anything new happens in them.
	add := func(page []*maxclient.Chat) (added int) {
		for _, chat := range page {
			if chat == nil || known[int64(chat.ID)] {
				continue
			}
			known[int64(chat.ID)] = true
			added++
			if t := int64(chat.LastEventTime); t > 0 && (oldest == 0 || t < oldest) {
				oldest = t
			}
			missed := since > 0 && chat.LastMessage != nil && int64(chat.LastMessage.Time) > since
			if limit > 0 && len(known) > limit && !missed || ctx.Err() != nil {
				continue
			}
			mc.cacheChat(chat)
			if full || missed || int64(chat.LastEventTime) > since || mc.isUnsynced(int64(chat.ID)) {
				synced++
				mc.queueSync(chat)
			}
		}
		return added
	}
	add(initial)
	// Page backwards through the chat list until the limit is reached, and the time the bridge was
	// last connected.
	ok := true
	for oldest > 0 && (full && len(known) < limit || since > 0 && oldest > since) {
		more, err := cli.ListChats(ctx, oldest)
		if err != nil {
			mc.log.Warn().Err(err).Msg("Failed to fetch more chats")
			ok = false
			break
		}
		if add(more) == 0 {
			break
		}
	}
	// What was lost with an earlier connection, in chats that nothing has happened in since then
	mc.unsynced.Range(func(key, _ any) bool {
		if chat := mc.cachedChat(key.(int64)); chat != nil && !known[key.(int64)] {
			synced++
			mc.queueSync(chat)
		}
		return true
	})
	if ctx.Err() != nil || mc.getClient() != cli {
		return false
	}
	mc.log.Debug().Bool("full", full).Int("chats", len(known)).Int("synced", synced).Msg("Queued the sync of the chats")
	if ok && full {
		mc.lastFullSync.Store(started.Unix())
	}
	return ok
}

// queueSync queues the resync of a chat, which is repeated after the next login if the connection is lost
// before or while that is handled.
func (mc *MaxClient) queueSync(chat *maxclient.Chat) {
	if chat.Type == maxclient.ChatTypeChannel && !mc.main.Config.BridgeChannels {
		return
	}
	chatID, cli := int64(chat.ID), mc.getClient()
	mc.unsynced.Store(chatID, true)
	evt := mc.chatResync(chat, true)
	evt.PostHandleFunc = func(context.Context, *bridgev2.Portal) {
		if _, failed := mc.missed.Load(chatID); !failed && cli != nil && mc.getClient() == cli {
			mc.unsynced.Delete(chatID)
		}
	}
	mc.userLogin.QueueRemoteEvent(evt)
}

func (mc *MaxClient) isUnsynced(chatID int64) bool {
	_, unsynced := mc.unsynced.Load(chatID)
	return unsynced
}

var (
	// How far apart the chats are subscribed to after a login: those in which something has happened
	// lately, and the others.
	subscribeInterval     = 250 * time.Millisecond
	idleSubscribeInterval = 2 * time.Second
)

// idleChatAge is how long nothing must have happened in a chat to subscribe to it slowly.
const idleChatAge = 7 * 24 * time.Hour

// subscribeChats subscribes to the most recent chats, at least as many as given.
func (mc *MaxClient) subscribeChats(ctx context.Context, cli *maxclient.Client, count int) {
	for i, chat := range mc.recentChats(max(count, mc.main.Config.ChatSyncLimit)) {
		if i > 0 {
			pause := subscribeInterval
			if time.Since(time.UnixMilli(int64(chat.LastEventTime))) > idleChatAge {
				pause = idleSubscribeInterval
			}
			select {
			case <-time.After(withJitter(pause)):
			case <-cli.Done():
				return
			case <-ctx.Done():
				return
			}
		}
		if mc.getClient() != cli {
			return
		}
		mc.ensureSubscribed(ctx, int64(chat.ID))
	}
}

// recentChats returns the known chats that are bridged, those first in which something happened last.
func (mc *MaxClient) recentChats(limit int) (chats []*maxclient.Chat) {
	mc.chatCacheLock.RLock()
	for _, chat := range mc.chatCache {
		if chat.Type != maxclient.ChatTypeChannel || mc.main.Config.BridgeChannels {
			chats = append(chats, chat)
		}
	}
	mc.chatCacheLock.RUnlock()
	slices.SortFunc(chats, func(a, b *maxclient.Chat) int { return cmp.Compare(b.LastEventTime, a.LastEventTime) })
	return chats[:min(limit, len(chats))]
}

// ensureSubscribed subscribes to live updates of a chat, once per connection.
// MAX only pushes reaction changes for chats the client is subscribed to (as
// clients do for the chat that's open).
func (mc *MaxClient) ensureSubscribed(ctx context.Context, chatID int64) {
	cli := mc.getClient()
	if cli == nil || chatID == 0 {
		return
	}
	mc.subscribedLock.Lock()
	if mc.subscribed == nil || mc.subscribed[chatID] {
		mc.subscribedLock.Unlock()
		return
	}
	mc.subscribed[chatID] = true
	mc.subscribedLock.Unlock()
	if err := cli.SubscribeChat(ctx, chatID, true); err != nil {
		mc.log.Warn().Err(err).Int64("chat_id", chatID).Msg("Failed to subscribe to MAX chat")
		mc.subscribedLock.Lock()
		delete(mc.subscribed, chatID)
		mc.subscribedLock.Unlock()
	}
}

func (mc *MaxClient) queueChatResync(chat *maxclient.Chat, createPortal bool) {
	mc.userLogin.QueueRemoteEvent(mc.chatResync(chat, createPortal))
}

func (mc *MaxClient) chatResync(chat *maxclient.Chat, createPortal bool) *simplevent.ChatResync {
	var newest newestMessageTime
	if chat.LastMessage != nil {
		newest = newestMessageTime(chat.LastMessage.Time)
	}
	return &simplevent.ChatResync{
		EventMeta: simplevent.EventMeta{
			Type:         bridgev2.RemoteEventChatResync,
			PortalKey:    mc.makePortalKey(int64(chat.ID), chat.Type),
			CreatePortal: createPortal,
			Timestamp:    time.UnixMilli(int64(chat.LastEventTime)),
			LogContext: func(c zerolog.Context) zerolog.Context {
				return c.Int64("chat_id", int64(chat.ID)).Str("chat_type", chat.Type)
			},
		},
		GetChatInfoFunc: func(ctx context.Context, portal *bridgev2.Portal) (*bridgev2.ChatInfo, error) {
			return mc.chatToInfo(ctx, chat), nil
		},
		LatestMessageTS:     time.UnixMilli(int64(chat.LastEventTime)),
		BundledBackfillData: newest,
	}
}

func (mc *MaxClient) makePortalKey(chatID int64, chatType string) networkid.PortalKey {
	key := networkid.PortalKey{ID: makePortalID(chatID)}
	if chatType == maxclient.ChatTypeDialog || mc.main.Bridge.Config.SplitPortals {
		key.Receiver = mc.userLogin.ID
	}
	return key
}

func (mc *MaxClient) makeSender(userID int64) bridgev2.EventSender {
	sender := bridgev2.EventSender{Sender: makeUserID(userID)}
	if userID == mc.selfID {
		sender.IsFromMe = true
		sender.SenderLogin = mc.userLogin.ID
	}
	return sender
}

// messageSender returns who wrote a message. Posts in channels may not say that: these come from the
// channel itself.
func (mc *MaxClient) messageSender(msg *maxclient.Message, chat *maxclient.Chat) bridgev2.EventSender {
	switch {
	case msg.Sender != 0:
		return mc.makeSender(int64(msg.Sender))
	case chat != nil && chat.Type == maxclient.ChatTypeDialog:
		return mc.makeSender(mc.dialogPeer(chat))
	default:
		// Earlier versions of the bridge showed such posts as the owner's, who then also edits them
		return bridgev2.EventSender{Sender: makeChatUserID(int64(msg.ChatID)), ForceEditOrigSender: true}
	}
}

func (mc *MaxClient) cacheChat(chat *maxclient.Chat) {
	if chat == nil || chat.ID == 0 {
		return
	}
	mc.chatCacheLock.Lock()
	mc.chatCache[int64(chat.ID)] = chat
	mc.chatCacheLock.Unlock()
}

func (mc *MaxClient) cachedChat(chatID int64) *maxclient.Chat {
	mc.chatCacheLock.RLock()
	defer mc.chatCacheLock.RUnlock()
	return mc.chatCache[chatID]
}

// getChat returns a chat from the cache, fetching it from MAX if necessary.
func (mc *MaxClient) getChat(ctx context.Context, chatID int64) (*maxclient.Chat, error) {
	if chat := mc.cachedChat(chatID); chat != nil {
		return chat, nil
	}
	cli, err := mc.requireClient()
	if err != nil {
		return nil, err
	}
	chat, err := cli.GetChat(ctx, chatID)
	if err != nil {
		return nil, err
	}
	mc.cacheChat(chat)
	return chat, nil
}

func (mc *MaxClient) cacheUser(user *maxclient.User) {
	if user == nil || user.ID == 0 {
		return
	}
	mc.userCacheLock.Lock()
	mc.userCache[int64(user.ID)] = user
	mc.userCacheLock.Unlock()
}

func (mc *MaxClient) cachedUser(userID int64) *maxclient.User {
	mc.userCacheLock.RLock()
	defer mc.userCacheLock.RUnlock()
	return mc.userCache[userID]
}

// getUser returns a user from the cache, fetching it from MAX if necessary.
func (mc *MaxClient) getUser(ctx context.Context, userID int64) (*maxclient.User, error) {
	if user := mc.cachedUser(userID); user != nil {
		return user, nil
	}
	cli, err := mc.requireClient()
	if err != nil {
		return nil, err
	}
	user, err := cli.GetContact(ctx, userID)
	if err != nil {
		return nil, err
	}
	mc.cacheUser(user)
	return user, nil
}
