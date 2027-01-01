// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	_ "embed"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"text/template"
	"time"

	up "go.mau.fi/util/configupgrade"
	"maunium.net/go/mautrix/bridgev2"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

//go:embed example-config.yaml
var ExampleConfig string

type ConnectionConfig struct {
	WebSocketURL        string `yaml:"websocket_url"`
	Origin              string `yaml:"origin"`
	AppVersion          string `yaml:"app_version"`
	UserAgent           string `yaml:"user_agent"`
	Locale              string `yaml:"locale"`
	Timezone            string `yaml:"timezone"`
	Proxy               string `yaml:"proxy"`
	PingIntervalSeconds int    `yaml:"ping_interval_seconds"`
	FingerprintsFile    string `yaml:"fingerprints_file"`
}

type Config struct {
	Connection          ConnectionConfig `yaml:"connection"`
	DisplaynameTemplate string           `yaml:"displayname_template"`
	ChatSyncLimit       int              `yaml:"chat_sync_limit"`
	MaxMemberSync       int              `yaml:"max_member_sync"`
	BridgeChannels      bool             `yaml:"bridge_channels"`
	MaxMediaSize        int64            `yaml:"max_media_size"`

	displaynameTemplate *template.Template `yaml:"-"`
}

var _ bridgev2.ConfigValidatingNetwork = (*MaxConnector)(nil)

func (mc *MaxConnector) ValidateConfig() error {
	var err error
	mc.Config.displaynameTemplate, err = template.New("displayname").Parse(mc.Config.DisplaynameTemplate)
	if err != nil {
		return fmt.Errorf("failed to parse displayname template: %w", err)
	}
	if err = mc.Config.Connection.validate(); err != nil {
		return fmt.Errorf("network.connection.%w", err)
	}
	if path := mc.Config.Connection.FingerprintsFile; path != "" {
		data, err := os.ReadFile(path)
		if err == nil {
			err = maxclient.SetFingerprints(data)
		}
		if err != nil {
			return fmt.Errorf("network.connection.fingerprints_file: %w", err)
		}
	}
	if mc.Config.ChatSyncLimit < 0 {
		mc.Config.ChatSyncLimit = 0
	}
	return nil
}

func (c *ConnectionConfig) validate() error {
	if _, err := maxclient.ParseProxy(c.Proxy); err != nil {
		return fmt.Errorf("proxy: %w", err)
	}
	for _, address := range []struct{ name, value, schemes string }{
		{"websocket_url", c.WebSocketURL, "wss ws"},
		{"origin", c.Origin, "https http"},
	} {
		if address.value == "" {
			continue // the built-in one
		}
		u, err := url.Parse(address.value)
		if err != nil || u.Host == "" || !slices.Contains(strings.Fields(address.schemes), u.Scheme) {
			return fmt.Errorf("%s: %q isn't an address that starts with %s://", address.name, address.value, strings.Fields(address.schemes)[0])
		}
	}
	// A system without time zone data doesn't know any
	if _, err := time.LoadLocation("Europe/Moscow"); err == nil && c.Timezone != "" {
		if _, err = time.LoadLocation(c.Timezone); err != nil {
			return fmt.Errorf("timezone: %q isn't a time zone like Europe/Moscow", c.Timezone)
		}
	}
	if s := c.PingIntervalSeconds; s != 0 && (s < minPingInterval || s > maxPingInterval) {
		return fmt.Errorf("ping_interval_seconds: %d isn't between %d and %d", s, minPingInterval, maxPingInterval)
	}
	return nil
}

// MAX closes connections on which nothing happens.
const minPingInterval, maxPingInterval = 5, 300

type displaynameParams struct {
	FullName  string
	FirstName string
	LastName  string
	Phone     string
	ID        string
}

func (c *Config) FormatDisplayname(user *maxclient.User) string {
	params := displaynameParams{
		FullName:  user.FullName(),
		FirstName: user.FirstName(),
		LastName:  user.LastName(),
		Phone:     user.PhoneString(),
		ID:        user.ID.String(),
	}
	if c.displaynameTemplate == nil {
		if params.FullName != "" {
			return params.FullName
		}
		return params.ID
	}
	var buf strings.Builder
	if err := c.displaynameTemplate.Execute(&buf, &params); err != nil {
		return params.FullName
	}
	return strings.TrimSpace(buf.String())
}

func (c *Config) clientConfig(deviceID, instanceID string, mobile bool) maxclient.Config {
	cfg := maxclient.Config{
		WebSocketURL: c.Connection.WebSocketURL,
		Origin:       c.Connection.Origin,
		DeviceID:     deviceID,
		InstanceID:   instanceID,
		Mobile:       mobile,
		Proxy:        c.Connection.Proxy,
		PingInterval: time.Duration(c.Connection.PingIntervalSeconds) * time.Second,
		UserAgent: maxclient.UserAgent{
			Locale:          c.Connection.Locale,
			DeviceLocale:    c.Connection.Locale,
			HeaderUserAgent: c.Connection.UserAgent,
			AppVersion:      c.Connection.AppVersion,
			Timezone:        c.Connection.Timezone,
		},
	}
	if mobile {
		// The mobile transport must present an app version it has a fingerprint for.
		cfg.UserAgent.AppVersion = maxclient.RecommendedAppVersion()
	}
	return cfg
}

// formerDefaults are the values that an earlier version wrote into new configs. They were never chosen
// by anyone, so the built-in ones take their place.
var formerDefaults = map[string]string{
	"app_version": "26.11.11",
	"user_agent":  "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/147.0.0.0 Safari/537.36",
}

func upgradeConfig(helper up.Helper) {
	helper.Copy(up.Str, "connection", "websocket_url")
	helper.Copy(up.Str, "connection", "origin")
	for _, key := range []string{"app_version", "user_agent"} {
		if value, _ := helper.Get(up.Str, "connection", key); value != formerDefaults[key] {
			helper.Copy(up.Str|up.Null, "connection", key)
		}
	}
	helper.Copy(up.Str, "connection", "locale")
	helper.Copy(up.Str, "connection", "timezone")
	helper.Copy(up.Str|up.Null, "connection", "proxy")
	helper.Copy(up.Int, "connection", "ping_interval_seconds")
	helper.Copy(up.Str|up.Null, "connection", "fingerprints_file")
	helper.Copy(up.Str, "displayname_template")
	helper.Copy(up.Int, "chat_sync_limit")
	helper.Copy(up.Int, "max_member_sync")
	helper.Copy(up.Bool, "bridge_channels")
	helper.Copy(up.Int, "max_media_size")
}

func (mc *MaxConnector) GetConfig() (example string, data any, upgrader up.Upgrader) {
	return ExampleConfig, &mc.Config, &up.StructUpgrader{
		SimpleUpgrader: up.SimpleUpgrader(upgradeConfig),
		Blocks: [][]string{
			{"connection"},
			{"displayname_template"},
			{"chat_sync_limit"},
		},
		Base: ExampleConfig,
	}
}
