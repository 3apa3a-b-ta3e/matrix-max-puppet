// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

// Package maxclient implements a minimal client for the internal WebSocket
// protocol used by the MAX web client (web.max.ru). The protocol is not
// documented officially; opcodes and payloads were derived from open source
// reimplementations (PyMax, vkmax) and may change without notice.
package maxclient

// Opcode is the operation code of a protocol frame.
type Opcode int

const (
	OpPing        Opcode = 1
	OpSessionInit Opcode = 6
	OpLogin2      Opcode = 8
	OpProfile     Opcode = 16
	OpAuthRequest Opcode = 17
	OpAuth        Opcode = 18
	OpLogin       Opcode = 19
	OpLogout      Opcode = 20
	OpSync        Opcode = 21
	OpConfig      Opcode = 22
	OpAuthConfirm Opcode = 23

	OpContactInfo        Opcode = 32
	OpContactInfoByPhone Opcode = 46

	OpChatInfo    Opcode = 48
	OpChatHistory Opcode = 49
	OpChatMark    Opcode = 50
	OpChatsList   Opcode = 53
	OpChatUpdate  Opcode = 55
	OpChatLeave   Opcode = 58
	OpChatMembers Opcode = 59

	OpMsgSend       Opcode = 64
	OpMsgTyping     Opcode = 65
	OpMsgDelete     Opcode = 66
	OpMsgEdit       Opcode = 67
	OpMsgGet        Opcode = 71
	OpChatSubscribe Opcode = 75

	OpChatMembersUpdate Opcode = 77

	OpPhotoUpload  Opcode = 80
	OpVideoUpload  Opcode = 82
	OpVideoPlay    Opcode = 83
	OpFileUpload   Opcode = 87
	OpFileDownload Opcode = 88

	OpAuthLoginCheckPassword Opcode = 115

	OpNotifMessage          Opcode = 128
	OpNotifTyping           Opcode = 129
	OpNotifMark             Opcode = 130
	OpNotifContact          Opcode = 131
	OpNotifPresence         Opcode = 132
	OpNotifConfig           Opcode = 134
	OpNotifChat             Opcode = 135
	OpNotifAttach           Opcode = 136
	OpNotifMsgDeleteRange   Opcode = 140
	OpNotifMsgDelete        Opcode = 142
	OpNotifReactionsChanged Opcode = 155
	OpNotifYouReacted       Opcode = 156
	OpNotifProfile          Opcode = 159

	OpMsgReaction             Opcode = 178
	OpMsgCancelReaction       Opcode = 179
	OpMsgGetReactions         Opcode = 180
	OpMsgGetDetailedReactions Opcode = 181

	OpGetQR       Opcode = 288
	OpGetQRStatus Opcode = 289
	OpLoginByQR   Opcode = 291

	OpSendVote Opcode = 304
)

// Command is the frame kind.
type Command int

const (
	CmdRequest  Command = 0
	CmdResponse Command = 1
	CmdEvent    Command = 2
	CmdError    Command = 3
)

// ProtocolVersion is the frame version used by the WebSocket (web) transport.
const ProtocolVersion = 11
