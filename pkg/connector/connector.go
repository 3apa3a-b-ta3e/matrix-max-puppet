// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

// Package connector implements a mautrix bridgev2 network connector for MAX.
//
// Ghost users, portals, double puppeting, end-to-bridge encryption, the
// database and bot commands are provided by bridgev2; this package only
// translates between MAX and bridgev2's abstractions.
package connector

import (
	"context"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/commands"
)

type MaxConnector struct {
	Bridge *bridgev2.Bridge
	Config Config

	maxFileSize int64
	slots       connectSlots

	fromMAX, fromMatrix transfers
}

var (
	_ bridgev2.NetworkConnector      = (*MaxConnector)(nil)
	_ bridgev2.MaxFileSizeingNetwork = (*MaxConnector)(nil)
)

func (mc *MaxConnector) Init(bridge *bridgev2.Bridge) {
	mc.Bridge = bridge
	if processor, ok := bridge.Commands.(*commands.Processor); ok {
		processor.AddHandlers(pollResultsCommand)
	}
}

func (mc *MaxConnector) Start(ctx context.Context) error {
	return addChatsToMessageIDs(ctx, mc.Bridge.DB)
}

func (mc *MaxConnector) SetMaxFileSize(maxSize int64) {
	mc.maxFileSize = maxSize
}

// mediaSizeLimit returns the maximum media size to transfer in either direction.
func (mc *MaxConnector) mediaSizeLimit() int64 {
	limit := mc.maxFileSize
	if mc.Config.MaxMediaSize > 0 && (limit == 0 || mc.Config.MaxMediaSize < limit) {
		limit = mc.Config.MaxMediaSize
	}
	if limit == 0 {
		limit = 100 * 1024 * 1024
	}
	return limit
}

func (mc *MaxConnector) GetName() bridgev2.BridgeName {
	return bridgev2.BridgeName{
		DisplayName:          "MAX",
		NetworkURL:           "https://max.ru",
		NetworkIcon:          "",
		NetworkID:            "max",
		BeeperBridgeType:     "max",
		DefaultPort:          29340,
		DefaultCommandPrefix: "!max",
	}
}

func (mc *MaxConnector) GetBridgeInfoVersion() (info, capabilities int) {
	return 1, 1
}

func (mc *MaxConnector) LoadUserLogin(ctx context.Context, login *bridgev2.UserLogin) error {
	login.Client = newMaxClient(mc, login)
	return nil
}
