// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"context"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/event"
)

const maxTextLength = 4000

func (mc *MaxConnector) GetCapabilities() *bridgev2.NetworkGeneralCapabilities {
	return &bridgev2.NetworkGeneralCapabilities{
		Provisioning: bridgev2.ProvisioningCapabilities{
			ResolveIdentifier: bridgev2.ResolveIdentifierCapabilities{CreateDM: true, LookupPhone: true, ContactList: true},
			GroupCreation: map[string]bridgev2.GroupTypeCapabilities{groupType: {
				TypeDescription: "a group chat",
				Name:            bridgev2.GroupFieldCapability{Allowed: true, Required: true},
				Avatar:          bridgev2.GroupFieldCapability{Allowed: true},
				Topic:           bridgev2.GroupFieldCapability{Allowed: true},
				Participants:    bridgev2.GroupFieldCapability{Allowed: true},
			}},
		},
	}
}

var formattingCaps = event.FormattingFeatureMap{
	event.FmtBold:          event.CapLevelFullySupported,
	event.FmtItalic:        event.CapLevelFullySupported,
	event.FmtUnderline:     event.CapLevelFullySupported,
	event.FmtStrikethrough: event.CapLevelFullySupported,
	event.FmtInlineCode:    event.CapLevelFullySupported,
	event.FmtCodeBlock:     event.CapLevelFullySupported,
	event.FmtBlockquote:    event.CapLevelFullySupported,
	event.FmtInlineLink:    event.CapLevelFullySupported,
	event.FmtUserLink:      event.CapLevelPartialSupport,
	event.FmtHeaders:       event.CapLevelPartialSupport,
	event.FmtUnorderedList: event.CapLevelPartialSupport,
	event.FmtOrderedList:   event.CapLevelPartialSupport,
}

func (mc *MaxClient) GetCapabilities(ctx context.Context, portal *bridgev2.Portal) *event.RoomFeatures {
	maxSize := mc.main.mediaSizeLimit()
	// The ID has to change with whatever is changed here
	capsID := "ru.max.capabilities.2027_01_01.2"
	var state event.StateFeatureMap
	var members event.MemberFeatureMap
	if isDialog(portal) {
		capsID += "+dm"
	} else {
		// MAX decides who may do it
		state = event.StateFeatureMap{
			event.StateRoomName.Type:   {Level: event.CapLevelFullySupported},
			event.StateTopic.Type:      {Level: event.CapLevelFullySupported},
			event.StateRoomAvatar.Type: {Level: event.CapLevelPartialSupport}, // it can't be removed
		}
		members = event.MemberFeatureMap{
			event.MemberActionInvite: event.CapLevelFullySupported,
			event.MemberActionKick:   event.CapLevelFullySupported,
			event.MemberActionBan:    event.CapLevelPartialSupport, // removed like with a kick
		}
	}
	return &event.RoomFeatures{
		ID:            capsID,
		State:         state,
		MemberActions: members,

		Formatting: formattingCaps,
		File: event.FileFeatureMap{
			event.MsgImage: {
				MimeTypes: map[string]event.CapabilitySupportLevel{
					"image/jpeg": event.CapLevelFullySupported,
					"image/png":  event.CapLevelFullySupported,
					"image/webp": event.CapLevelFullySupported,
					"*/*":        event.CapLevelPartialSupport, // sent as a file
				},
				Caption:          event.CapLevelFullySupported,
				MaxCaptionLength: maxTextLength,
				MaxSize:          maxSize,
			},
			event.MsgVideo: {
				MimeTypes: map[string]event.CapabilitySupportLevel{
					"video/mp4":       event.CapLevelFullySupported,
					"video/quicktime": event.CapLevelPartialSupport,
					"video/webm":      event.CapLevelPartialSupport,
					"*/*":             event.CapLevelPartialSupport, // sent as a file
				},
				Caption:          event.CapLevelFullySupported,
				MaxCaptionLength: maxTextLength,
				MaxSize:          maxSize,
			},
			event.MsgAudio: {
				MimeTypes:        map[string]event.CapabilitySupportLevel{"*/*": event.CapLevelPartialSupport},
				Caption:          event.CapLevelFullySupported,
				MaxCaptionLength: maxTextLength,
				MaxSize:          maxSize,
			},
			// Without these, bridgev2 refuses them
			event.CapMsgSticker: {
				MimeTypes: map[string]event.CapabilitySupportLevel{"*/*": event.CapLevelPartialSupport}, // sent as a picture or file
				MaxSize:   maxSize,
			},
			event.CapMsgGIF: {
				MimeTypes:        map[string]event.CapabilitySupportLevel{"*/*": event.CapLevelPartialSupport}, // sent as a video or file
				Caption:          event.CapLevelFullySupported,
				MaxCaptionLength: maxTextLength,
				MaxSize:          maxSize,
			},
			event.CapMsgVoice: {
				// Other types are sent as files
				MimeTypes: map[string]event.CapabilitySupportLevel{"audio/ogg": event.CapLevelFullySupported, "*/*": event.CapLevelPartialSupport},
				Caption:   event.CapLevelPartialSupport, // with one, it's sent as a file
				MaxSize:   maxSize,
			},
			event.MsgFile: {
				MimeTypes:        map[string]event.CapabilitySupportLevel{"*/*": event.CapLevelFullySupported},
				Caption:          event.CapLevelFullySupported,
				MaxCaptionLength: maxTextLength,
				MaxSize:          maxSize,
			},
		},
		MaxTextLength:       maxTextLength,
		LocationMessage:     event.CapLevelPartialSupport,
		Poll:                event.CapLevelPartialSupport, // without hidden results
		Reply:               event.CapLevelFullySupported,
		Edit:                event.CapLevelFullySupported,
		Delete:              event.CapLevelFullySupported,
		Reaction:            event.CapLevelFullySupported,
		ReactionCount:       1,
		ReadReceipts:        true,
		TypingNotifications: true,
	}
}
