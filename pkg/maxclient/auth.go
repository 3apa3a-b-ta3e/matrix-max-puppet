// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package maxclient

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Handshake sends the session init frame. It must be the first request on a new connection.
func (c *Client) Handshake(ctx context.Context) error {
	payload := map[string]any{
		"userAgent":       c.cfg.UserAgent,
		"deviceId":        c.cfg.DeviceID,
		"clientSessionId": c.sessionID,
	}
	if c.cfg.Mobile {
		payload["mt_instanceid"] = c.cfg.InstanceID
	}
	resp, err := c.Request(ctx, OpSessionInit, payload)
	if err != nil {
		return err
	}
	var hs struct {
		CallsSeed int64 `json:"callsSeed"`
	}
	if len(resp.Payload) > 0 {
		_ = json.Unmarshal(resp.Payload, &hs)
	}
	c.callsSeed = hs.CallsSeed
	return nil
}

// fingerprint builds the device attestation for the current connection seed.
func (c *Client) fingerprint() ([]byte, error) {
	fp := fingerprintFor(c.cfg.UserAgent.AppVersion)
	return fp.generate(c.cfg.DeviceID, c.callsSeed, c.cfg.UserAgent.Arch)
}

// StartAuthResponse is the response to an SMS code request.
type StartAuthResponse struct {
	Token              string `json:"token"`
	CodeLength         int    `json:"codeLength"`
	RequestMaxDuration int    `json:"requestMaxDuration"`
	RequestCountLeft   int    `json:"requestCountLeft"`
}

// StartAuth requests an SMS code to be sent to the given phone number. On the
// mobile transport it sends the device attestation, which avoids the web
// endpoint's captcha.
func (c *Client) StartAuth(ctx context.Context, phone string) (*StartAuthResponse, error) {
	payload := map[string]any{
		"phone": phone,
		"type":  "START_AUTH",
	}
	var frame *Frame
	var err error
	if c.cfg.Mobile {
		// Exactly what the Android app (and PyMax) send: phone, type and the attestation.
		var mode []byte
		if mode, err = c.fingerprint(); err != nil {
			return nil, err
		}
		payload["mode"] = mode
		frame, err = c.RequestRaw(ctx, OpAuthRequest, payload)
	} else {
		payload["language"] = c.cfg.UserAgent.Locale
		frame, err = c.Request(ctx, OpAuthRequest, payload)
	}
	if err != nil {
		return nil, err
	}
	var resp StartAuthResponse
	if len(frame.Payload) > 0 {
		if err = json.Unmarshal(frame.Payload, &resp); err != nil {
			return nil, err
		}
	}
	if resp.Token == "" {
		return nil, fmt.Errorf("server didn't return an auth token")
	}
	return &resp, nil
}

type tokenValue struct {
	Token string `json:"token"`
}

type tokenAttrs struct {
	Login    *tokenValue `json:"LOGIN"`
	Register *tokenValue `json:"REGISTER"`
}

type passwordChallenge struct {
	TrackID string `json:"trackId"`
	Hint    string `json:"hint"`
}

type authResultRaw struct {
	TokenAttrs        tokenAttrs         `json:"tokenAttrs"`
	PasswordChallenge *passwordChallenge `json:"passwordChallenge"`
	Error             string             `json:"error"`
}

// AuthResult is the result of checking an SMS code, a QR login or a 2FA password.
type AuthResult struct {
	// LoginToken is set if the login succeeded.
	LoginToken string
	// PasswordTrackID is set if a two-factor password is required.
	PasswordTrackID string
	PasswordHint    string
	// RegisterToken is set if the phone number doesn't have a MAX account yet.
	RegisterToken string
}

func (raw *authResultRaw) toResult(opcode Opcode) (*AuthResult, error) {
	if raw.Error != "" {
		return nil, &Error{Opcode: opcode, Code: raw.Error}
	}
	res := &AuthResult{}
	if raw.TokenAttrs.Login != nil {
		res.LoginToken = raw.TokenAttrs.Login.Token
	}
	if raw.TokenAttrs.Register != nil {
		res.RegisterToken = raw.TokenAttrs.Register.Token
	}
	if raw.PasswordChallenge != nil {
		res.PasswordTrackID = raw.PasswordChallenge.TrackID
		res.PasswordHint = raw.PasswordChallenge.Hint
	}
	if res.LoginToken == "" && res.PasswordTrackID == "" && res.RegisterToken == "" {
		return nil, fmt.Errorf("server returned neither a login token nor a password challenge")
	}
	return res, nil
}

// CheckCode submits the SMS code received after StartAuth.
func (c *Client) CheckCode(ctx context.Context, authToken, code string) (*AuthResult, error) {
	var raw authResultRaw
	err := c.RequestInto(ctx, OpAuth, map[string]any{
		"token":         authToken,
		"verifyCode":    code,
		"authTokenType": "CHECK_CODE",
	}, &raw)
	if err != nil {
		return nil, err
	}
	return raw.toResult(OpAuth)
}

// CheckPassword submits the two-factor password.
func (c *Client) CheckPassword(ctx context.Context, trackID, password string) (*AuthResult, error) {
	var raw authResultRaw
	err := c.RequestInto(ctx, OpAuthLoginCheckPassword, map[string]any{
		"trackId":  trackID,
		"password": password,
	}, &raw)
	if err != nil {
		return nil, err
	}
	return raw.toResult(OpAuthLoginCheckPassword)
}

// QRCode is a pending QR login.
type QRCode struct {
	Link            string `json:"qrLink"`
	TrackID         string `json:"trackId"`
	PollingInterval int64  `json:"pollingInterval"`
	ExpiresAt       int64  `json:"expiresAt"`
	TTL             int64  `json:"ttl"`
}

func (qr *QRCode) Interval() time.Duration {
	if qr.PollingInterval <= 0 {
		return 2 * time.Second
	}
	return time.Duration(qr.PollingInterval) * time.Millisecond
}

// defaultQRLifetime is how long a QR code is shown if MAX doesn't say how long it's valid.
const defaultQRLifetime = time.Minute

// Expiry returns until when the code can be scanned.
func (qr *QRCode) Expiry() time.Time {
	return time.UnixMilli(qr.ExpiresAt)
}

// fillExpiry sets ExpiresAt if MAX didn't.
func (qr *QRCode) fillExpiry(now time.Time) {
	if qr.ExpiresAt > 0 {
		return
	}
	lifetime := time.Duration(qr.TTL) * time.Millisecond // like the other times
	if lifetime < 10*time.Second {
		lifetime = defaultQRLifetime
	}
	qr.ExpiresAt = now.Add(lifetime).UnixMilli()
}

// RequestQR requests a QR code that can be scanned with the MAX mobile app.
func (c *Client) RequestQR(ctx context.Context) (*QRCode, error) {
	var qr QRCode
	if err := c.RequestInto(ctx, OpGetQR, map[string]any{}, &qr); err != nil {
		return nil, err
	}
	if qr.Link == "" || qr.TrackID == "" {
		return nil, fmt.Errorf("server didn't return a QR link")
	}
	qr.fillExpiry(time.Now())
	return &qr, nil
}

// CheckQR returns true once the QR code has been scanned and approved.
func (c *Client) CheckQR(ctx context.Context, trackID string) (bool, error) {
	var resp struct {
		Status struct {
			ExpiresAt      int64 `json:"expiresAt"`
			LoginAvailable bool  `json:"loginAvailable"`
		} `json:"status"`
	}
	if err := c.RequestInto(ctx, OpGetQRStatus, map[string]any{"trackId": trackID}, &resp); err != nil {
		return false, err
	}
	return resp.Status.LoginAvailable, nil
}

// LoginByQR finishes a QR login after CheckQR returned true.
func (c *Client) LoginByQR(ctx context.Context, trackID string) (*AuthResult, error) {
	var raw authResultRaw
	if err := c.RequestInto(ctx, OpLoginByQR, map[string]any{"trackId": trackID}, &raw); err != nil {
		return nil, err
	}
	return raw.toResult(OpLoginByQR)
}

// SyncState holds the sync markers sent when logging in.
type SyncState struct {
	ChatsSync    int64
	ContactsSync int64
}

// Login authenticates the connection with a login token and returns the initial state.
func (c *Client) Login(ctx context.Context, token string, sync SyncState, chatsCount int) (*LoginResponse, error) {
	if chatsCount <= 0 {
		chatsCount = 40
	}
	payload := map[string]any{
		"interactive":  true,
		"token":        token,
		"chatsCount":   chatsCount,
		"chatsSync":    sync.ChatsSync,
		"contactsSync": sync.ContactsSync,
		"presenceSync": -1,
		"draftsSync":   0,
	}
	var frame *Frame
	var err error
	if c.cfg.Mobile {
		payload["userAgent"] = c.cfg.UserAgent
		if c.callsSeed != 0 {
			if ccf, fpErr := c.fingerprint(); fpErr == nil {
				payload["chatCacheFingerprint"] = ccf
			}
		}
		frame, err = c.RequestRaw(ctx, OpLogin, payload)
	} else {
		frame, err = c.Request(ctx, OpLogin, payload)
	}
	if err != nil {
		return nil, err
	}
	var resp LoginResponse
	if len(frame.Payload) > 0 {
		if err = json.Unmarshal(frame.Payload, &resp); err != nil {
			return nil, err
		}
	}
	// The mobile LOGIN may leave the profile and contacts out and ask for a LOGIN2 instead,
	// as the Android app (and PyMax) do.
	if f := resp.Login2Flags; f != nil && (f.ProfileEnabled || f.ContactEnabled) {
		contactsSync := int64(-1)
		if f.ContactEnabled {
			contactsSync = sync.ContactsSync
		}
		var resp2 Login2Response
		err = c.RequestInto(ctx, OpLogin2, map[string]any{
			"needProfile":  f.ProfileEnabled,
			"contactsSync": contactsSync,
			"configHash":   defaultConfigHash,
		}, &resp2)
		if err != nil {
			return nil, fmt.Errorf("login2 failed: %w", err)
		}
		if resp2.Profile != nil {
			resp.Profile = resp2.Profile
		}
		resp.Contacts = append(resp.Contacts, resp2.ContactInfos...)
	}
	if resp.Profile == nil {
		var keys map[string]json.RawMessage
		_ = json.Unmarshal(frame.Payload, &keys)
		names := make([]string, 0, len(keys))
		for k := range keys {
			names = append(names, k)
		}
		slices.Sort(names)
		return nil, fmt.Errorf("login response doesn't contain a profile (keys: %s)", strings.Join(names, ", "))
	}
	return &resp, nil
}

// defaultConfigHash is the config hash of a client that has no server config cached yet.
const defaultConfigHash = "00000000-0000000000000000-00000000-0000000000000000-0000000000000000-0-0000000000000000-00000000"

// ConfirmRegistration finishes registering a new account after an SMS code was
// confirmed and the server returned a register token. It returns the login token.
func (c *Client) ConfirmRegistration(ctx context.Context, firstName, lastName, registerToken string) (string, error) {
	payload := map[string]any{
		"token":     registerToken,
		"tokenType": "REGISTER",
		"firstName": firstName,
	}
	if lastName != "" {
		payload["lastName"] = lastName
	}
	var resp struct {
		Token string `json:"token"`
	}
	if err := c.RequestInto(ctx, OpAuthConfirm, payload, &resp); err != nil {
		return "", err
	}
	if resp.Token == "" {
		return "", fmt.Errorf("registration didn't return a token")
	}
	return resp.Token, nil
}

// Logout invalidates the current session on the server.
func (c *Client) Logout(ctx context.Context) error {
	_, err := c.Request(ctx, OpLogout, map[string]any{})
	return err
}
