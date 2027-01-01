// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	up "go.mau.fi/util/configupgrade"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

// title returns the name of a chat's room from the database: the room itself is being changed meanwhile.
func (tb *testBridge) title(chatID int64) string {
	tb.t.Helper()
	portal, err := tb.br.DB.Portal.GetByKey(context.Background(), tb.client().makePortalKey(chatID, maxclient.ChatTypeChat))
	if err != nil || portal == nil {
		tb.t.Fatalf("no room for chat %d: %v", chatID, err)
	}
	return portal.Name
}

// list changes the chats in the login response. Rooms with the same members are made one after another:
// bridgev2 has data races between them.
func (tb *testBridge) list(chatIDs ...int64) {
	tb.max.mu.Lock()
	defer tb.max.mu.Unlock()
	tb.max.listed = chatIDs
}

func (tb *testBridge) synced() bool {
	synced := true
	tb.client().unsynced.Range(func(any, any) bool { synced = false; return false })
	return synced && tb.client().meta().ChatsSync > 0 && tb.client().lastFullSync.Load() > 0
}

// After a reconnect, only the chats in which something has happened are synced.
func TestSyncChangedChats(t *testing.T) {
	tb := newTestBridge(t, 7)
	tb.client().main.Config.ChatSyncLimit = 10
	tb.max.info[7], tb.max.info[8] = group("seven"), group("eight")
	tb.max.add(7, 1)
	tb.connect()
	tb.eventually("synced", tb.synced)
	tb.client().Disconnect()
	tb.list(7, 8)
	tb.max.add(8, 1)
	tb.connect()
	tb.sentTo(2, 1)
	tb.eventually("synced", tb.synced)
	tb.client().Disconnect()

	// The title of 7 is a sign of the sync: MAX would announce such a change with a message
	tb.max.info[7]["title"], tb.max.info[8]["title"] = "new seven", "new eight"
	tb.max.add(8, 1)
	tb.connect()
	tb.eventually("chat 8 synced", func() bool { return tb.title(8) == "new eight" })
	time.Sleep(50 * time.Millisecond)
	if got := tb.title(7); got != "seven" {
		t.Errorf("chat 7 was synced: %s", got)
	}

	// What wasn't finished with the last connection is done with the next one
	tb.eventually("synced", tb.synced)
	tb.client().Disconnect()
	tb.client().unsynced.Store(int64(7), true)
	tb.connect()
	tb.eventually("chat 7 synced", func() bool { return tb.title(7) == "new seven" })
	tb.eventually("nothing left to do", tb.synced)

	// Everything is synced again after a day
	tb.client().Disconnect()
	tb.max.info[7]["title"] = "newest seven"
	tb.client().lastFullSync.Store(time.Now().Add(-25 * time.Hour).Unix())
	tb.connect()
	tb.eventually("chat 7 synced", func() bool { return tb.title(7) == "newest seven" })
}

// A chat whose messages couldn't be fetched is synced again after the next login.
func TestSyncAgainAfterFailure(t *testing.T) {
	tb := newTestBridge(t, 7)
	tb.max.add(7, 1)
	tb.connect()
	n, _ := tb.expect("new room", 7, 0, 1, 1)
	tb.eventually("synced", tb.synced)
	tb.client().Disconnect()
	tb.max.add(7, 2)
	tb.max.mu.Lock()
	tb.max.failFirst = 3
	tb.max.mu.Unlock()
	tb.connect()
	tb.eventually("failed", func() bool { _, missed := tb.client().missed.Load(int64(7)); return missed })
	time.Sleep(20 * time.Millisecond)
	if tb.synced() {
		t.Error("the chat counts as synced")
	}
	// Meanwhile the time up to which everything is known has gone on
	tb.client().Disconnect()
	tb.client().meta().ChatsSync = time.Now().UnixMilli()
	tb.connect()
	tb.expect("missed", 7, n, 2, 3)
}

// Subscriptions begin with the chats in which something happened last. Idle ones have time.
func TestSubscriptions(t *testing.T) {
	old, oldIdle := subscribeInterval, idleSubscribeInterval
	subscribeInterval, idleSubscribeInterval = time.Millisecond, time.Hour
	t.Cleanup(func() { subscribeInterval, idleSubscribeInterval = old, oldIdle })
	tb := newTestBridge(t, 7)
	tb.client().main.Config.ChatSyncLimit = 4
	tb.max.info[9] = map[string]any{"lastEventTime": time.Now().Add(-30 * 24 * time.Hour).UnixMilli()}
	for i, chatID := range []int64{7, 8, 10} {
		tb.list(chatID)
		tb.max.add(chatID, 1)
		tb.connect()
		tb.sentTo(i+1, 1)
		tb.eventually("synced", tb.synced)
		tb.client().Disconnect()
	}
	tb.list(7, 8, 9, 10)
	tb.max.mu.Lock()
	tb.max.got[maxclient.OpChatSubscribe] = nil
	tb.max.mu.Unlock()
	tb.connect()
	tb.eventually("three subscriptions", func() bool { return len(tb.max.requestsFor(maxclient.OpChatSubscribe)) == 3 })
	time.Sleep(20 * time.Millisecond)
	var got []any
	for _, req := range tb.max.requestsFor(maxclient.OpChatSubscribe) {
		got = append(got, req["chatId"])
	}
	if !slices.Equal(got, []any{10.0, 8.0, 7.0}) {
		t.Errorf("subscriptions: %v", got)
	}
}

func TestJitter(t *testing.T) {
	for range 1000 {
		if got := withJitter(10 * time.Second); got < 12*time.Second || got > 15*time.Second {
			t.Fatalf("10s became %s", got)
		}
	}
}

func TestConnectSlots(t *testing.T) {
	var slots connectSlots
	now := time.Now()
	if wait := slots.take("1", now); wait != 0 {
		t.Errorf("the first login waits %s", wait)
	}
	last := time.Duration(0)
	for _, login := range []string{"2", "3", "4"} {
		wait := slots.take(makeUserLoginID(int64(login[0]-'0')), now)
		if gap := wait - last; gap < time.Second || gap > 3*time.Second {
			t.Errorf("login %s waits %s after %s", login, wait, last)
		}
		last = wait
	}
	if wait := slots.take("4", now); wait != 0 {
		t.Errorf("the same login waits %s", wait)
	}
	if wait := slots.take("5", now.Add(time.Minute)); wait != 0 {
		t.Errorf("a minute later a login waits %s", wait)
	}
}

// Values that earlier versions wrote into the config don't keep the bridge from using newer ones.
func TestUpgradeConfig(t *testing.T) {
	_, _, upgrader := (&MaxConnector{}).GetConfig()
	upgrade := func(config string) string {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte(config), 0600); err != nil {
			t.Fatal(err)
		}
		result, _, err := up.Do(path, false, upgrader.(up.BaseUpgrader))
		if err != nil {
			t.Fatal(err)
		}
		return string(result)
	}
	got := upgrade("connection:\n    app_version: " + formerDefaults["app_version"] + "\n    user_agent: " + formerDefaults["user_agent"] + "\n    locale: en\n")
	for _, want := range []string{"app_version:\n", "user_agent:\n", "fingerprints_file:\n", "locale: en\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	got = upgrade("connection:\n    app_version: 27.1.0\n    user_agent: mine\n    fingerprints_file: /data/f.json\n")
	for _, want := range []string{"app_version: 27.1.0\n", "user_agent: mine\n", "fingerprints_file: /data/f.json\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
}

func TestFingerprintsFile(t *testing.T) {
	embedded, err := os.ReadFile("../maxclient/fingerprints.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = maxclient.SetFingerprints(embedded) })
	version := maxclient.RecommendedAppVersion()
	path := filepath.Join(t.TempDir(), "f.json")
	validate := func(data string) error {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		return (&MaxConnector{Config: Config{Connection: ConnectionConfig{FingerprintsFile: path}}}).ValidateConfig()
	}
	for _, invalid := range []string{"", "{}", "[]", `[{"app_version":"99.1.0"}]`, `[{"app_version":"99.1.0","build_number":1,"dex_meta_sha256":"00"}]`} {
		if err = validate(invalid); err == nil || !strings.Contains(err.Error(), "fingerprints_file") {
			t.Errorf("%q: %v", invalid, err)
		}
	}
	if got := maxclient.RecommendedAppVersion(); got != version {
		t.Errorf("the version is %s after invalid files", got)
	}
	hash := strings.Repeat("ab", 32)
	newer := `[{"app_version":"1.0.0","build_number":1,"certificate_meta_sha256":"H","dex_meta_sha256":"H","so_meta_sha256":{"arm64-v8a":"H"}},
		{"app_version":"99.1.0","build_number":99999,"certificate_meta_sha256":"H","dex_meta_sha256":"H","so_meta_sha256":{"arm64-v8a":"H"}}]`
	if err = validate(strings.ReplaceAll(newer, "H", hash)); err != nil {
		t.Fatal(err)
	}
	if got := (&Config{}).clientConfig("d", "i", true).UserAgent.AppVersion; got != "99.1.0" {
		t.Errorf("phone logins present %s", got)
	}
	// PyMax's layout
	pymax := `{"99.2.0":{"certificate_count":1,"build_number":99998,"certificate_meta_sha256":"H","dex_meta_sha256":"H","so_meta_sha256":{"arm64-v8a":"H"}},
		"99.3.0":{"build_number":99999,"certificate_meta_sha256":"H","dex_meta_sha256":"H","so_meta_sha256":{"arm64-v8a":"H"}}}`
	if err = validate(strings.ReplaceAll(pymax, "H", hash)); err != nil {
		t.Fatal(err)
	}
	if got := maxclient.RecommendedAppVersion(); got != "99.3.0" {
		t.Errorf("the newest version is %s", got)
	}
}

// When MAX refuses the handshake, the user learns that the bridge may be too old.
func TestVersionRefused(t *testing.T) {
	tb := newTestBridge(t)
	tb.max.answers[maxclient.OpSessionInit] = []any{"client.strange"}
	tb.client().Connect(tb.login.Log.WithContext(context.Background()))
	tb.eventually("the state says so", func() bool {
		tb.matrix.mu.Lock()
		defer tb.matrix.mu.Unlock()
		states := tb.matrix.states
		return len(states) > 0 && states[len(states)-1].Error == StateCodeOldVersion
	})
	process, err := tb.br.Network.CreateLogin(context.Background(), tb.login.User, LoginFlowIDQR)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = process.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "update the bridge") {
		t.Errorf("login: %v", err)
	}
}
