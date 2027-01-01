// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package maxclient

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Int is an int64 that can be decoded from either a JSON number or a JSON string.
// MAX sometimes sends identifiers as strings and sometimes as numbers.
type Int int64

func (i *Int) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		*i = 0
		return nil
	}
	if data[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		if s == "" {
			*i = 0
			return nil
		}
		v, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			// The value isn't quoted: it may be a phone number, and errors are logged
			return fmt.Errorf("invalid integer string (%d characters)", len(s))
		}
		*i = Int(v)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(data, &n); err != nil {
		return err
	}
	if v, err := n.Int64(); err == nil {
		*i = Int(v)
		return nil
	}
	f, err := n.Float64()
	if err != nil {
		return err
	}
	*i = Int(int64(f))
	return nil
}

func (i Int) String() string {
	return strconv.FormatInt(int64(i), 10)
}

// Frame is a single protocol frame sent over the WebSocket.
type Frame struct {
	Ver     int             `json:"ver"`
	Cmd     Command         `json:"cmd"`
	Seq     int64           `json:"seq"`
	Opcode  Opcode          `json:"opcode"`
	Payload json.RawMessage `json:"payload,omitempty"`

	// err is why the payload could not be decoded.
	err error
}

// Error is an error returned by the server (frame with cmd=3).
type Error struct {
	Opcode           Opcode `json:"-"`
	Code             string `json:"error"`
	Message          string `json:"message"`
	Title            string `json:"title"`
	LocalizedMessage string `json:"localizedMessage"`
}

func (e *Error) Error() string {
	msg := e.Message
	if msg == "" {
		msg = e.LocalizedMessage
	}
	if msg == "" {
		msg = e.Title
	}
	return fmt.Sprintf("max api error %s (opcode %d): %s", e.Code, e.Opcode, msg)
}

// UserMessage returns what MAX wants the user to read about the error, "" if it says nothing.
func (e *Error) UserMessage() string {
	return cmp.Or(e.LocalizedMessage, e.Title, e.Message)
}

// IsExpired returns true if the error looks as if a login attempt is over, and not as if a code or
// password was wrong.
func (e *Error) IsExpired() bool {
	return containsAny(strings.ToLower(e.Code), "expire", "track", "token", "session", "not.found", "block")
}

// IsInvalidToken returns true if MAX said that the session token used to log in is no longer valid
// (the session expired, or was ended from another device).
func (e *Error) IsInvalidToken() bool {
	// FAIL_LOGIN_TOKEN and FAIL_LOGOUT_ALL are the ones PyMax knows. MAX sends them as the error or
	// as the message.
	for _, code := range []string{"FAIL_LOGIN_TOKEN", "FAIL_LOGOUT_ALL", "login.token"} {
		if strings.EqualFold(e.Code, code) || strings.EqualFold(e.Message, code) {
			return true
		}
	}
	return false
}

func containsAny(text string, parts ...string) bool {
	return slices.ContainsFunc(parts, func(part string) bool { return strings.Contains(text, part) })
}

// IsRateLimit returns true if the error code looks like a refusal that ends by itself.
func (e *Error) IsRateLimit() bool {
	return containsAny(strings.ToLower(e.Code), "limit", "flood", "many", "frequent", "wait", "temporar", "timeout", "unavailable")
}

// MayBeInvalidToken returns true if the error code isn't known, but looks as if it could mean that
// the session token is no longer valid.
func (e *Error) MayBeInvalidToken() bool {
	return !e.IsRateLimit() && containsAny(strings.ToLower(e.Code), "token", "auth", "session", "login", "logout")
}

// MayBeOldVersion returns true if MAX may have refused the app version that the bridge presents. MAX's
// code for that isn't known, but apart from that the handshake contains nothing that could be wrong.
func (e *Error) MayBeOldVersion() bool {
	return !e.IsRateLimit() && (e.Opcode == OpSessionInit && !strings.Contains(strings.ToLower(e.Code), "server") ||
		containsAny(strings.ToLower(e.Code), "version", "outdated", "update"))
}

// UserAgent is the user agent object sent in the session init handshake.
type UserAgent struct {
	DeviceType      string `json:"deviceType"`
	PushDeviceType  string `json:"pushDeviceType,omitempty"`
	Arch            string `json:"arch,omitempty"`
	BuildNumber     int    `json:"buildNumber,omitempty"`
	Locale          string `json:"locale"`
	DeviceLocale    string `json:"deviceLocale"`
	OSVersion       string `json:"osVersion"`
	DeviceName      string `json:"deviceName"`
	HeaderUserAgent string `json:"headerUserAgent,omitempty"`
	AppVersion      string `json:"appVersion"`
	Screen          string `json:"screen"`
	Timezone        string `json:"timezone"`
	IsPwa           bool   `json:"isPwa,omitempty"`
}

type Name struct {
	Name      string `json:"name,omitempty"`
	FirstName string `json:"firstName,omitempty"`
	LastName  string `json:"lastName,omitempty"`
	Type      string `json:"type,omitempty"`
}

// User is a MAX user/contact.
type User struct {
	ID          Int      `json:"id"`
	Names       []Name   `json:"names"`
	BaseURL     string   `json:"baseUrl"`
	BaseRawURL  string   `json:"baseRawUrl"`
	PhotoID     Int      `json:"photoId"`
	Phone       Int      `json:"phone"`
	Description string   `json:"description"`
	Options     []string `json:"options"`
	UpdateTime  Int      `json:"updateTime"`
	Country     string   `json:"country"`
}

func (u *User) bestName() *Name {
	if len(u.Names) == 0 {
		return nil
	}
	// Prefer the user's own name over names set in the address book (type "CUSTOM").
	for i := range u.Names {
		if u.Names[i].Type == "ONEME" || u.Names[i].Type == "" {
			return &u.Names[i]
		}
	}
	return &u.Names[0]
}

func (u *User) FirstName() string {
	if n := u.bestName(); n != nil {
		return n.FirstName
	}
	return ""
}

func (u *User) LastName() string {
	if n := u.bestName(); n != nil {
		return n.LastName
	}
	return ""
}

// FullName returns the display name of the user.
func (u *User) FullName() string {
	n := u.bestName()
	if n == nil {
		return ""
	}
	if n.Name != "" {
		return n.Name
	}
	return strings.TrimSpace(n.FirstName + " " + n.LastName)
}

// PhoneString returns the phone in E.164 format, or an empty string if unknown.
func (u *User) PhoneString() string {
	if u.Phone == 0 {
		return ""
	}
	return "+" + u.Phone.String()
}

func (u *User) IsBot() bool {
	return slices.Contains(u.Options, "BOT")
}

// AvatarURL returns the best available avatar URL.
func (u *User) AvatarURL() string {
	if u.BaseRawURL != "" {
		return u.BaseRawURL
	}
	return u.BaseURL
}

const (
	ChatTypeDialog  = "DIALOG"
	ChatTypeChat    = "CHAT"
	ChatTypeChannel = "CHANNEL"
)

// Chat is a MAX chat (dialog, group chat or channel).
type Chat struct {
	ID                Int            `json:"id"`
	Type              string         `json:"type"`
	Status            string         `json:"status"`
	Owner             Int            `json:"owner"`
	Participants      map[string]Int `json:"participants"`
	Title             string         `json:"title"`
	BaseIconURL       string         `json:"baseIconUrl"`
	BaseRawIconURL    string         `json:"baseRawIconUrl"`
	LastMessage       *Message       `json:"lastMessage"`
	LastEventTime     Int            `json:"lastEventTime"`
	Created           Int            `json:"created"`
	NewMessages       int            `json:"newMessages"`
	Link              string         `json:"link"`
	Access            string         `json:"access"`
	ParticipantsCount int            `json:"participantsCount"`
	Description       string         `json:"description"`
	Admins            []Int          `json:"admins"`
	AdminParticipants map[string]any `json:"adminParticipants"`
	Cid               Int            `json:"cid"`
	// The last reaction made in the chat. MAX updates these (and pushes the chat)
	// when someone reacts, even when no reaction notification is sent.
	LastReactedMessageID Int    `json:"lastReactedMessageId"`
	LastReaction         string `json:"lastReaction"`
}

// ParticipantIDs returns the user IDs of the chat participants.
func (c *Chat) ParticipantIDs() []int64 {
	ids := make([]int64, 0, len(c.Participants))
	for key := range c.Participants {
		if id, err := strconv.ParseInt(key, 10, 64); err == nil {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// AdminIDs returns the user IDs of the owner and the admins, as far as they are known.
func (c *Chat) AdminIDs() []int64 {
	var ids []int64
	if c.Owner != 0 {
		ids = append(ids, int64(c.Owner))
	}
	for _, id := range c.Admins {
		ids = append(ids, int64(id))
	}
	for key := range c.AdminParticipants {
		if id, err := strconv.ParseInt(key, 10, 64); err == nil {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// IsAdmin returns true if the given user is the owner or an admin of the chat.
func (c *Chat) IsAdmin(userID int64) bool {
	if int64(c.Owner) == userID {
		return true
	}
	if slices.Contains(c.Admins, Int(userID)) {
		return true
	}
	_, ok := c.AdminParticipants[strconv.FormatInt(userID, 10)]
	return ok
}

func (c *Chat) IconURL() string {
	if c.BaseRawIconURL != "" {
		return c.BaseRawIconURL
	}
	return c.BaseIconURL
}

const (
	MessageStatusEdited  = "EDITED"
	MessageStatusRemoved = "REMOVED"
)

// Message is a MAX message.
type Message struct {
	ID           Int             `json:"id"`
	ChatID       Int             `json:"chatId,omitempty"`
	Sender       Int             `json:"sender"`
	Text         string          `json:"text"`
	Time         Int             `json:"time"`
	Type         string          `json:"type"`
	Cid          Int             `json:"cid"`
	Attaches     []Attach        `json:"attaches"`
	Status       string          `json:"status"`
	ReactionInfo *ReactionInfo   `json:"reactionInfo"`
	Elements     []Element       `json:"elements"`
	Link         *MessageLink    `json:"link"`
	Options      json.RawMessage `json:"options,omitempty"`
}

const (
	LinkTypeReply   = "REPLY"
	LinkTypeForward = "FORWARD"
)

type MessageLink struct {
	Type     string   `json:"type"`
	ChatID   Int      `json:"chatId"`
	Message  *Message `json:"message"`
	ChatName string   `json:"chatName"`
	ChatLink string   `json:"chatLink"`
}

type ReactionCounter struct {
	Count    int    `json:"count"`
	Reaction string `json:"reaction"`
}

type ReactionInfo struct {
	TotalCount   int               `json:"totalCount"`
	Counters     []ReactionCounter `json:"counters"`
	YourReaction string            `json:"yourReaction"`
}

// Formatting element types. Offsets (From/Length) are in UTF-16 code units.
const (
	ElementStrong        = "STRONG"
	ElementEmphasized    = "EMPHASIZED"
	ElementUnderline     = "UNDERLINE"
	ElementStrikethrough = "STRIKETHROUGH"
	ElementMonospaced    = "MONOSPACED"
	ElementCode          = "CODE"
	ElementLink          = "LINK"
	ElementQuote         = "QUOTE"
	ElementHeading       = "HEADING"
	ElementUserMention   = "USER_MENTION"
)

type ElementAttributes struct {
	URL string `json:"url,omitempty"`
}

type Element struct {
	Type       string             `json:"type"`
	From       int                `json:"from"`
	Length     int                `json:"length"`
	Attributes *ElementAttributes `json:"attributes,omitempty"`
	EntityID   Int                `json:"entityId,omitempty"`
}

const (
	AttachPhoto    = "PHOTO"
	AttachVideo    = "VIDEO"
	AttachFile     = "FILE"
	AttachSticker  = "STICKER"
	AttachAudio    = "AUDIO"
	AttachControl  = "CONTROL"
	AttachContact  = "CONTACT"
	AttachCall     = "CALL"
	AttachShare    = "SHARE"
	AttachKeyboard = "INLINE_KEYBOARD"
	AttachPoll     = "POLL"
	AttachLocation = "LOCATION"
)

// Attach is a message attachment. MAX uses a single "_type" discriminator, so
// all known fields of all attachment types are merged into one struct.
type Attach struct {
	Type string `json:"_type"`

	// Photo
	BaseURL    string `json:"baseUrl,omitempty"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
	PhotoID    Int    `json:"photoId,omitempty"`
	PhotoToken string `json:"photoToken,omitempty"`

	// File
	FileID Int    `json:"fileId,omitempty"`
	Name   string `json:"name,omitempty"`
	Size   int64  `json:"size,omitempty"`
	Token  string `json:"token,omitempty"`

	// Video
	VideoID   Int    `json:"videoId,omitempty"`
	Duration  Int    `json:"duration,omitempty"`
	Thumbnail string `json:"thumbnail,omitempty"`
	VideoType int    `json:"videoType,omitempty"`

	// Audio
	AudioID Int    `json:"audioId,omitempty"`
	URL     string `json:"url,omitempty"`
	Wave    string `json:"wave,omitempty"`

	// Sticker
	StickerID Int    `json:"stickerId,omitempty"`
	LottieURL string `json:"lottieUrl,omitempty"`

	// Contact
	ContactID Int    `json:"contactId,omitempty"`
	FirstName string `json:"firstName,omitempty"`
	LastName  string `json:"lastName,omitempty"`
	PhotoURL  string `json:"photoUrl,omitempty"`

	// Share (link preview)
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`

	// Control (service messages)
	Event    string `json:"event,omitempty"`
	UserIDs  []Int  `json:"userIds,omitempty"`
	UserID   Int    `json:"userId,omitempty"`
	ChatType string `json:"chatType,omitempty"`

	// Call
	CallType   string `json:"callType,omitempty"`
	HangupType string `json:"hangupType,omitempty"`

	// Location
	Latitude  float64 `json:"latitude,omitempty"`
	Longitude float64 `json:"longitude,omitempty"`

	// Poll is only set for polls that could be read.
	Poll *Poll `json:"-"`
}

// UnmarshalJSON reads the fields of a poll by themselves: others may have the same names, and a poll that
// looks different than expected shouldn't take the whole message with it.
func (a *Attach) UnmarshalJSON(data []byte) error {
	type plain Attach
	if err := json.Unmarshal(data, (*plain)(a)); err != nil {
		return err
	}
	if a.Type == AttachPoll {
		var poll Poll
		if err := json.Unmarshal(data, &poll); err == nil && len(poll.Answers) > 0 {
			a.Poll = &poll
		}
	}
	return nil
}

// The settings of a poll, which are added up.
const (
	PollAnonymous   = 1
	PollMultiselect = 2
	PollRevote      = 4 // answers can be changed
	PollClosed      = 8
	PollQuiz        = 16
)

type Poll struct {
	ID       Int          `json:"pollId"`
	Title    string       `json:"title"`
	Answers  []PollAnswer `json:"answers"`
	Settings Int          `json:"settings"`
	State    *PollState   `json:"state"`
}

type PollAnswer struct {
	ID   Int    `json:"answerId"`
	Text string `json:"text"`
}

// PollState is how a poll stands. Results is empty if the user may not see them (yet).
type PollState struct {
	Total   Int          `json:"total"`
	Results []PollResult `json:"result"`
}

type PollResult struct {
	AnswerID Int `json:"answerId"`
	Votes    Int `json:"voteCount"`
}

// NewPoll returns the attachment for a new poll.
func NewPoll(title string, answers []string, settings int) SendAttach {
	options := make([]map[string]any, len(answers))
	for i, text := range answers {
		options[i] = map[string]any{"text": text}
	}
	return SendAttach{"_type": AttachPoll, "title": title, "answers": options, "settings": settings}
}

// messageEnvelope is the common wrapper used for message notifications and responses.
type messageEnvelope struct {
	ChatID  Int      `json:"chatId"`
	Message *Message `json:"message"`
	Unread  int      `json:"unread"`
	Mark    Int      `json:"mark"`
}

// Unwrap returns the message with ChatID filled from the envelope.
func (me *messageEnvelope) Unwrap() *Message {
	if me.Message == nil {
		return nil
	}
	if me.Message.ChatID == 0 {
		me.Message.ChatID = me.ChatID
	}
	return me.Message
}

// ParseMessageEvent parses a NOTIF_MESSAGE / MSG_EDIT / MSG_SEND payload.
func ParseMessageEvent(payload json.RawMessage) (*Message, error) {
	var env messageEnvelope
	if err := json.Unmarshal(payload, &env); err != nil {
		return nil, err
	}
	if env.Message == nil {
		// Some responses return the message object directly.
		var msg Message
		if err := json.Unmarshal(payload, &msg); err != nil {
			return nil, err
		}
		if msg.ID == 0 {
			return nil, fmt.Errorf("payload doesn't contain a message")
		}
		return &msg, nil
	}
	return env.Unwrap(), nil
}

type MessageDeleteEvent struct {
	ChatID     Int   `json:"chatId"`
	MessageIDs []Int `json:"messageIds"`
}

type TypingEvent struct {
	ChatID Int    `json:"chatId"`
	UserID Int    `json:"userId"`
	Type   string `json:"type"`
}

type MarkEvent struct {
	ChatID      Int  `json:"chatId"`
	UserID      Int  `json:"userId"`
	Mark        Int  `json:"mark"`
	SetAsUnread bool `json:"setAsUnread"`
}

// ReactionEvent is NOTIF_MSG_REACTIONS_CHANGED (counters only) or
// NOTIF_MSG_YOU_REACTED (the user's own reaction, inside reactionInfo).
type ReactionEvent struct {
	ChatID       Int               `json:"chatId"`
	MessageID    Int               `json:"messageId"`
	Counters     []ReactionCounter `json:"counters"`
	TotalCount   int               `json:"totalCount"`
	ReactionInfo *ReactionInfo     `json:"reactionInfo"`
}

// Normalize moves the counters to the top level when MAX sent them inside
// reactionInfo (as NOTIF_MSG_YOU_REACTED does, and NOTIF_MSG_REACTIONS_CHANGED may).
func (evt *ReactionEvent) Normalize() {
	if evt.ReactionInfo == nil {
		return
	}
	if len(evt.Counters) == 0 && len(evt.ReactionInfo.Counters) > 0 {
		evt.Counters = evt.ReactionInfo.Counters
	}
	if evt.TotalCount == 0 && evt.ReactionInfo.TotalCount > 0 {
		evt.TotalCount = evt.ReactionInfo.TotalCount
	}
}

// UserReaction is one user's reaction, from MSG_GET_DETAILED_REACTIONS.
type UserReaction struct {
	UserID   Int    `json:"userId"`
	Reaction string `json:"reaction"`
}

type ChatEvent struct {
	Chat *Chat `json:"chat"`
}

type ContactEvent struct {
	Contact *User `json:"contact"`
}

type AttachReadyEvent struct {
	FileID  Int `json:"fileId"`
	VideoID Int `json:"videoId"`
	AudioID Int `json:"audioId"`
}

type Profile struct {
	Contact User `json:"contact"`
}

// LoginResponse is the response to the LOGIN opcode.
type LoginResponse struct {
	Profile  *Profile             `json:"profile"`
	Chats    []*Chat              `json:"chats"`
	Contacts []*User              `json:"contacts"`
	Messages map[string][]Message `json:"messages"`
	Token    string               `json:"token"`
	Time     Int                  `json:"time"`
	// Set by the mobile LOGIN when the profile and contacts come in a separate LOGIN2.
	Login2Flags *Login2Flags `json:"login2Flags,omitempty"`
}

// Login2Flags tells which parts of the login state a mobile client must fetch with LOGIN2.
type Login2Flags struct {
	ConfigEnabled  bool `json:"configEnabled"`
	ContactEnabled bool `json:"contactEnabled"`
	ProfileEnabled bool `json:"profileEnabled"`
}

// Login2Response is the response to LOGIN2.
type Login2Response struct {
	Profile      *Profile `json:"profile"`
	ContactInfos []*User  `json:"contactInfos"`
}
