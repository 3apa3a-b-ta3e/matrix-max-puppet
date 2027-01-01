// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"context"
	"strings"
	"testing"
	"time"

	"maunium.net/go/mautrix/bridgev2"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

type obj = map[string]any

var loginToken = obj{"tokenAttrs": obj{"LOGIN": obj{"token": "new"}}}

// start starts a login. For phone numbers it uses the web transport, which the fake MAX has.
func (tb *testBridge) start(flow string) (bridgev2.LoginProcess, *baseLogin, *bridgev2.LoginStep) {
	tb.t.Helper()
	process, err := tb.br.Network.CreateLogin(context.Background(), tb.login.User, flow)
	if err != nil {
		tb.t.Fatal(err)
	}
	var base *baseLogin
	switch login := process.(type) {
	case *PhoneLogin:
		base = login.baseLogin
		base.mobile = false
	case *QRLogin:
		base = login.baseLogin
	case *TokenLogin:
		base = login.baseLogin
	}
	tb.t.Cleanup(process.Cancel)
	step, err := process.Start(context.Background())
	if err != nil {
		tb.t.Fatal(err)
	}
	return process, base, step
}

func wantStep(t *testing.T, step *bridgev2.LoginStep, err error, id, text string) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	if step.StepID != id || !strings.Contains(step.Instructions.Text, text) {
		t.Fatalf("step %s: %q, want %s with %q", step.StepID, step.Instructions.Text, id, text)
	}
}

func TestPhoneLogin(t *testing.T) {
	tb := newTestBridge(t)
	tb.connect()
	ctx := context.Background()
	tb.max.answers[maxclient.OpAuthRequest] = []any{obj{"token": "t", "codeLength": 5}}
	tb.max.answers[maxclient.OpAuth] = []any{"verify.code", obj{"passwordChallenge": obj{"trackId": "p", "hint": "cat"}}}
	tb.max.answers[maxclient.OpAuthLoginCheckPassword] = []any{"password.invalid", obj{"error": "wrong"}, loginToken}
	process, base, step := tb.start(LoginFlowIDPhone)
	wantStep(t, step, nil, LoginStepIDPhone, "phone number")
	phone := process.(*PhoneLogin)

	step, err := phone.SubmitUserInput(ctx, map[string]string{"phone": "+79990000001"})
	wantStep(t, step, err, LoginStepIDCode, "5-digit code sent to +79990000001")
	first := base.getClient()
	step, err = phone.SubmitUserInput(ctx, map[string]string{"phone": "+79990000002"})
	wantStep(t, step, err, LoginStepIDCode, "+79990000002")
	select {
	case <-first.Done():
	default:
		t.Error("the first connection is still open")
	}

	step, err = phone.SubmitUserInput(ctx, map[string]string{"code": "11111"})
	wantStep(t, step, err, LoginStepIDCode, "didn't accept the code (нет). Please try again")
	if step.UserInputParams.Fields[0].Pattern != "^[0-9]{5}$" {
		t.Errorf("pattern of the code: %s", step.UserInputParams.Fields[0].Pattern)
	}
	step, err = phone.SubmitUserInput(ctx, map[string]string{"code": "22222"})
	wantStep(t, step, err, LoginStepIDPassword, "Hint: cat")
	for range 2 { // one error as such, one in the answer
		step, err = phone.SubmitUserInput(ctx, map[string]string{"password": "x"})
		wantStep(t, step, err, LoginStepIDPassword, "Please try again. Hint: cat")
	}
	if n := len(tb.max.requestsFor(maxclient.OpAuthRequest)); n != 2 {
		t.Errorf("%d SMS", n)
	}
	if n := len(tb.max.requestsFor(maxclient.OpLogout)); n != 0 {
		t.Error("logged out too early")
	}

	// The session that was there is replaced, and doesn't stay open in MAX
	step, err = phone.SubmitUserInput(ctx, map[string]string{"password": "y"})
	wantStep(t, step, err, LoginStepIDComplete, "Self (42)")
	if n := len(tb.max.requestsFor(maxclient.OpLogout)); n != 1 {
		t.Errorf("%d logouts of the old session", n)
	}
	if meta := tb.login.Metadata.(*UserLoginMetadata); meta.Token != "new" {
		t.Errorf("token %q", meta.Token)
	}
	tb.eventually("connected with the new session", func() bool { return tb.client().loggedIn.Load() })
	logins := tb.max.requestsFor(maxclient.OpLogin)
	if last := logins[len(logins)-1]; last["token"] != "new" {
		t.Errorf("the last login used %v", last["token"])
	}
}

// Errors that another try can't solve end the login, and say what to do.
func TestLoginErrors(t *testing.T) {
	for _, tc := range []struct{ code, want string }{
		{"verify.code.limit", "wait"},
		{"code.expired", "start again"},
		{"track.not.found", "start again"},
	} {
		tb := newTestBridge(t)
		tb.max.answers[maxclient.OpAuthRequest] = []any{obj{"token": "t"}}
		tb.max.answers[maxclient.OpAuth] = []any{tc.code}
		process, base, _ := tb.start(LoginFlowIDPhone)
		step, err := process.(*PhoneLogin).SubmitUserInput(context.Background(), map[string]string{"phone": "+79990000001"})
		wantStep(t, step, err, LoginStepIDCode, "6-digit")
		if _, err = process.(*PhoneLogin).SubmitUserInput(context.Background(), map[string]string{"code": "111111"}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.code, err, tc.want)
		}
		if base.getClient() != nil {
			t.Errorf("%s: still connected", tc.code)
		}
	}
}

func TestQRLogin(t *testing.T) {
	tb := newTestBridge(t)
	qr := func(link string, more obj) obj {
		answer := obj{"qrLink": link, "trackId": link, "pollingInterval": 10}
		for key, value := range more {
			answer[key] = value
		}
		return answer
	}
	tb.max.answers[maxclient.OpGetQR] = []any{qr("first", obj{"expiresAt": time.Now().Add(100 * time.Millisecond).UnixMilli()}), qr("second", nil)}
	tb.max.answers[maxclient.OpGetQRStatus] = []any{obj{"status": obj{}}}
	tb.max.answers[maxclient.OpLoginByQR] = []any{loginToken}
	process, base, step := tb.start(LoginFlowIDQR)
	login := process.(*QRLogin)
	if step.DisplayAndWaitParams.Data != "first" {
		t.Errorf("code: %s", step.DisplayAndWaitParams.Data)
	}
	step, err := login.Wait(context.Background())
	if err != nil || step.DisplayAndWaitParams == nil || step.DisplayAndWaitParams.Data != "second" {
		t.Fatalf("no new code: %+v, %v", step, err)
	}
	tb.max.mu.Lock()
	tb.max.answers[maxclient.OpGetQRStatus] = []any{obj{"status": obj{}}, obj{"status": obj{"loginAvailable": true}}}
	tb.max.mu.Unlock()
	step, err = login.Wait(context.Background())
	wantStep(t, step, err, LoginStepIDComplete, "Self")

	// Lost and cancelled while waiting
	tb.max.answers[maxclient.OpGetQRStatus] = []any{obj{"status": obj{}}}
	for _, end := range []func(){func() { base.getClient().Close() }, func() { process.Cancel() }} {
		process, base, _ = tb.start(LoginFlowIDQR)
		time.AfterFunc(50*time.Millisecond, end)
		if step, err = process.(*QRLogin).Wait(context.Background()); err == nil {
			t.Errorf("waiting ended with %+v", step)
		}
		if base.getClient() != nil {
			t.Error("the connection is kept")
		}
	}
	process, _, _ = tb.start(LoginFlowIDQR)
	process.(*QRLogin).deadline = time.Now()
	if _, err = process.(*QRLogin).Wait(context.Background()); err == nil || !strings.Contains(err.Error(), "in time") {
		t.Errorf("after the deadline: %v", err)
	}
}

// Logging in with the token and device of the session in use doesn't end it.
func TestTokenLoginKeepsSameSession(t *testing.T) {
	tb := newTestBridge(t)
	tb.connect()
	process, _, _ := tb.start(LoginFlowIDToken)
	step, err := process.(*TokenLogin).SubmitUserInput(context.Background(), map[string]string{"token": "good", "device_id": "d"})
	wantStep(t, step, err, LoginStepIDComplete, "Self")
	if n := len(tb.max.requestsFor(maxclient.OpLogout)); n != 0 {
		t.Errorf("%d logouts", n)
	}
}
