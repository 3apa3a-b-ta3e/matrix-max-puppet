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
	return &event.RoomFeatures{
		ID:         "ru.max.capabilities.2026_11_27",
		Formatting: formattingCaps,
		File: event.FileFeatureMap{
			event.MsgImage: {
				MimeTypes: map[string]event.CapabilitySupportLevel{
					"image/jpeg": event.CapLevelFullySupported,
					"image/png":  event.CapLevelFullySupported,
					"image/webp": event.CapLevelFullySupported,
					"image/gif":  event.CapLevelPartialSupport,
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
			event.MsgFile: {
				MimeTypes:        map[string]event.CapabilitySupportLevel{"*/*": event.CapLevelFullySupported},
				Caption:          event.CapLevelFullySupported,
				MaxCaptionLength: maxTextLength,
				MaxSize:          maxSize,
			},
		},
		MaxTextLength:       maxTextLength,
		LocationMessage:     event.CapLevelPartialSupport,
		Reply:               event.CapLevelFullySupported,
		Edit:                event.CapLevelFullySupported,
		Delete:              event.CapLevelFullySupported,
		Reaction:            event.CapLevelFullySupported,
		ReactionCount:       1,
		ReadReceipts:        true,
		TypingNotifications: true,
	}
}
