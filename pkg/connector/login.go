// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/util/l10n"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/status"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

const (
	LoginFlowIDQR    = "qr"
	LoginFlowIDPhone = "phone"
	LoginFlowIDToken = "token"

	LoginStepIDShowQR   = "ru.max.login.show_qr"
	LoginStepIDPhone    = "ru.max.login.phone"
	LoginStepIDCode     = "ru.max.login.code"
	LoginStepIDPassword = "ru.max.login.password"
	LoginStepIDToken    = "ru.max.login.token"
	LoginStepIDComplete = "ru.max.login.complete"
)

func (mc *MaxConnector) GetLoginFlows() []bridgev2.LoginFlow {
	return []bridgev2.LoginFlow{
		{
			Name:        l10n.Unlocalized("QR code"),
			Description: l10n.Unlocalized("Scan a QR code with the MAX mobile app, like logging in to web.max.ru"),
			ID:          LoginFlowIDQR,
		},
		{
			Name:        l10n.Unlocalized("Phone number"),
			Description: l10n.Unlocalized("Log in with your phone number and an SMS code"),
			ID:          LoginFlowIDPhone,
		},
		{
			Name:        l10n.Unlocalized("Session token"),
			Description: l10n.Unlocalized("Log in with an existing MAX web session token (advanced)"),
			ID:          LoginFlowIDToken,
		},
	}
}

func (mc *MaxConnector) CreateLogin(ctx context.Context, user *bridgev2.User, flowID string) (bridgev2.LoginProcess, error) {
	bl := &baseLogin{user: user, main: mc}
	switch flowID {
	case LoginFlowIDQR:
		return &QRLogin{baseLogin: bl}, nil
	case LoginFlowIDPhone:
		bl.mobile = true
		return &PhoneLogin{baseLogin: bl}, nil
	case LoginFlowIDToken:
		return &TokenLogin{baseLogin: bl}, nil
	default:
		return nil, fmt.Errorf("%w: %s", bridgev2.ErrInvalidLoginFlowID, flowID)
	}
}

func newInstanceID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

const LoginStepIDRegister = "ru.max.login.register"

func registerNameStep() *bridgev2.LoginStep {
	return &bridgev2.LoginStep{
		Type:         bridgev2.LoginStepTypeUserInput,
		StepID:       LoginStepIDRegister,
		Instructions: l10n.Unlocalized("This phone number has no MAX account yet. Enter a name to create one."),
		UserInputParams: &bridgev2.LoginUserInputParams{
			Fields: []bridgev2.LoginInputDataField{{
				Type: bridgev2.LoginInputFieldTypeUsername,
				ID:   "first_name",
				Name: l10n.Unlocalized("First name"),
			}, {
				Type:     bridgev2.LoginInputFieldTypeUsername,
				ID:       "last_name",
				Name:     l10n.Unlocalized("Last name"),
				Optional: true,
			}},
		},
	}
}

func newDeviceID() string {
	// The web client uses a random UUID as the device ID.
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

type baseLogin struct {
	user       *bridgev2.User
	main       *MaxConnector
	deviceID   string
	instanceID string
	// mobile selects the TLS transport (phone login); QR and token login use the web path.
	mobile bool

	passwordTrackID string
	passwordHint    string
	registerToken   string

	// The connection, nil before and after the login. Cancel may end it at any time. The timeout ends
	// that of a login that is never finished or cancelled.
	clientLock sync.Mutex
	client     *maxclient.Client
	timeout    *time.Timer
}

var errLoginCancelled = errors.New("the login was cancelled")

// loginTimeout is how long a login may take.
const loginTimeout = 30 * time.Minute

func (bl *baseLogin) Cancel() {
	bl.clientLock.Lock()
	defer bl.clientLock.Unlock()
	if bl.client != nil {
		bl.timeout.Stop()
		bl.client.Close()
		bl.client = nil
	}
}

func (bl *baseLogin) getClient() *maxclient.Client {
	bl.clientLock.Lock()
	defer bl.clientLock.Unlock()
	return bl.client
}

func (bl *baseLogin) connect(ctx context.Context) error {
	bl.Cancel() // an earlier attempt, for example with a mistyped phone number
	if bl.deviceID == "" {
		bl.deviceID = newDeviceID()
	}
	if bl.mobile && bl.instanceID == "" {
		bl.instanceID = newInstanceID()
	}
	log := bl.user.Log.With().Str("component", "max login").Logger()
	cli := maxclient.New(bl.main.Config.clientConfig(bl.deviceID, bl.instanceID, bl.mobile), log)
	if err := cli.Connect(ctx); err != nil {
		return fmt.Errorf("failed to connect to MAX: %w", err)
	}
	if err := cli.Handshake(ctx); err != nil {
		cli.Close()
		return loginError("MAX handshake failed", err)
	}
	bl.clientLock.Lock()
	defer bl.clientLock.Unlock()
	bl.client = cli
	bl.timeout = time.AfterFunc(loginTimeout, cli.Close)
	return nil
}

// retryText returns what to tell the user when MAX didn't accept a code or password, "" if another try
// with the same login can't help.
func retryText(err error, what string) string {
	var apiErr *maxclient.Error
	if !errors.As(err, &apiErr) || apiErr.IsRateLimit() || apiErr.IsExpired() {
		return ""
	}
	text := "MAX didn't accept the " + what
	if reason := strings.TrimRight(apiErr.UserMessage(), ". "); reason != "" {
		text += " (" + reason + ")"
	}
	return text + ". Please try again."
}

// loginError adds what the user can do to an error that ends a login.
func loginError(what string, err error) error {
	var apiErr *maxclient.Error
	switch {
	case !errors.As(err, &apiErr):
	case apiErr.IsRateLimit():
		return fmt.Errorf("%s: MAX wants you to wait before the next attempt (%w)", what, err)
	case apiErr.MayBeOldVersion():
		return fmt.Errorf("%s: MAX may no longer accept the app version that the bridge presents, please update the bridge (%w)", what, err)
	case apiErr.IsExpired():
		return fmt.Errorf("%s: this login attempt is over, please start again (%w)", what, err)
	}
	return fmt.Errorf("%s: %w", what, err)
}

func passwordStep(instructions, hint string) *bridgev2.LoginStep {
	if hint != "" {
		instructions += " Hint: " + hint
	}
	return &bridgev2.LoginStep{
		Type:         bridgev2.LoginStepTypeUserInput,
		StepID:       LoginStepIDPassword,
		Instructions: l10n.Unlocalized(instructions),
		UserInputParams: &bridgev2.LoginUserInputParams{
			Fields: []bridgev2.LoginInputDataField{{
				Type: bridgev2.LoginInputFieldTypePassword,
				ID:   "password",
				Name: l10n.Unlocalized("Password"),
			}},
		},
	}
}

// handleAuthResult continues the login after an SMS code, QR scan or password was accepted.
func (bl *baseLogin) handleAuthResult(ctx context.Context, res *maxclient.AuthResult) (*bridgev2.LoginStep, error) {
	switch {
	case res.LoginToken != "":
		return bl.finalize(ctx, res.LoginToken)
	case res.PasswordTrackID != "":
		bl.passwordTrackID, bl.passwordHint = res.PasswordTrackID, res.PasswordHint
		return passwordStep("Your account is protected with a cloud password (two-factor authentication).", bl.passwordHint), nil
	case res.RegisterToken != "":
		bl.registerToken = res.RegisterToken
		return registerNameStep(), nil
	default:
		bl.Cancel()
		return nil, fmt.Errorf("unexpected authentication response")
	}
}

func (bl *baseLogin) submitPassword(ctx context.Context, password string) (*bridgev2.LoginStep, error) {
	cli := bl.getClient()
	if cli == nil || bl.passwordTrackID == "" {
		return nil, fmt.Errorf("unexpected password submission")
	}
	res, err := cli.CheckPassword(ctx, bl.passwordTrackID, password)
	if err != nil {
		if text := retryText(err, "password"); text != "" {
			return passwordStep(text, bl.passwordHint), nil
		}
		bl.Cancel()
		return nil, loginError("failed to check the password", err)
	}
	return bl.handleAuthResult(ctx, res)
}

// finalize fetches the profile with the new token, saves the login and starts the client.
func (bl *baseLogin) finalize(ctx context.Context, token string) (*bridgev2.LoginStep, error) {
	defer bl.Cancel()
	cli := bl.getClient()
	if cli == nil {
		return nil, errLoginCancelled
	}
	resp, err := cli.Login(ctx, token, maxclient.SyncState{}, 1)
	if err != nil {
		return nil, fmt.Errorf("failed to log in with the new session: %w", err)
	}
	self := resp.Profile.Contact
	if resp.Token != "" {
		// The login response may carry a rotated token that replaces the one used to log in.
		token = resp.Token
	}
	bl.Cancel()
	bl.endOldSession(ctx, makeUserLoginID(int64(self.ID)), token)

	name := self.FullName()
	ul, err := bl.user.NewLogin(ctx, &database.UserLogin{
		ID: makeUserLoginID(int64(self.ID)),
		Metadata: &UserLoginMetadata{
			Token:      token,
			DeviceID:   bl.deviceID,
			InstanceID: bl.instanceID,
			Mobile:     bl.mobile,
			Phone:      self.PhoneString(),
		},
		RemoteName: name,
		RemoteProfile: status.RemoteProfile{
			Name:  name,
			Phone: self.PhoneString(),
		},
	}, &bridgev2.NewLoginParams{
		DeleteOnConflict: true,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to save login: %w", err)
	}
	ul.Client.Connect(ul.Log.WithContext(bl.main.Bridge.BackgroundCtx))
	return &bridgev2.LoginStep{
		Type:         bridgev2.LoginStepTypeComplete,
		StepID:       LoginStepIDComplete,
		Instructions: l10n.Unlocalized(fmt.Sprintf("Successfully logged in as %s (%d)", name, self.ID)),
		CompleteParams: &bridgev2.LoginCompleteParams{
			UserLoginID: ul.ID,
			UserLogin:   ul,
		},
	}, nil
}

// endOldSession logs out the session that the new login replaces. MAX would otherwise keep it in the
// account's list of active sessions. With the same device ID it may be the same session.
func (bl *baseLogin) endOldSession(ctx context.Context, loginID networkid.UserLoginID, newToken string) {
	old, err := bl.main.Bridge.GetExistingUserLoginByID(ctx, loginID)
	if err != nil || old == nil {
		return
	}
	if client, ok := old.Client.(*MaxClient); ok && client.meta().Token != newToken && client.meta().DeviceID != bl.deviceID {
		client.endSession(ctx)
	}
}

// QRLogin logs in by scanning a QR code with the MAX mobile app, like web.max.ru.
type QRLogin struct {
	*baseLogin
	qr       *maxclient.QRCode
	deadline time.Time // no new codes are shown after this
}

// qrLoginTime is how long the user has to scan a code. Each code is only valid for about a minute.
const qrLoginTime = 10 * time.Minute

var (
	_ bridgev2.LoginProcessDisplayAndWait = (*QRLogin)(nil)
	_ bridgev2.LoginProcessUserInput      = (*QRLogin)(nil)
)

func (ql *QRLogin) qrStep() *bridgev2.LoginStep {
	return &bridgev2.LoginStep{
		Type:         bridgev2.LoginStepTypeDisplayAndWait,
		StepID:       LoginStepIDShowQR,
		Instructions: l10n.Unlocalized("Open MAX on your phone and scan this QR code with it, the same way you would log in to web.max.ru."),
		DisplayAndWaitParams: &bridgev2.LoginDisplayAndWaitParams{
			Type: bridgev2.LoginDisplayTypeQR,
			Data: ql.qr.Link,
		},
	}
}

func (ql *QRLogin) Start(ctx context.Context) (*bridgev2.LoginStep, error) {
	if err := ql.connect(ctx); err != nil {
		return nil, err
	}
	cli := ql.getClient()
	if cli == nil {
		return nil, errLoginCancelled
	}
	qr, err := cli.RequestQR(ctx)
	if err != nil {
		ql.Cancel()
		return nil, fmt.Errorf("failed to request QR code: %w", err)
	}
	ql.qr, ql.deadline = qr, time.Now().Add(qrLoginTime)
	return ql.qrStep(), nil
}

func (ql *QRLogin) Wait(ctx context.Context) (*bridgev2.LoginStep, error) {
	cli := ql.getClient()
	if cli == nil || ql.qr == nil {
		return nil, errLoginCancelled
	}
	for time.Now().Before(ql.deadline) {
		if time.Now().After(ql.qr.Expiry()) {
			qr, err := cli.RequestQR(ctx)
			if err != nil {
				ql.Cancel()
				return nil, fmt.Errorf("failed to refresh QR code: %w", err)
			}
			ql.qr = qr
			return ql.qrStep(), nil
		}
		ok, err := cli.CheckQR(ctx, ql.qr.TrackID)
		if err != nil {
			ql.Cancel()
			return nil, fmt.Errorf("failed to check QR status: %w", err)
		}
		if ok {
			res, err := cli.LoginByQR(ctx, ql.qr.TrackID)
			if err != nil {
				ql.Cancel()
				return nil, fmt.Errorf("QR login failed: %w", err)
			}
			return ql.handleAuthResult(ctx, res)
		}
		select {
		case <-time.After(ql.qr.Interval()):
		case <-ctx.Done():
			ql.Cancel()
			return nil, ctx.Err()
		case <-cli.Done():
			ql.Cancel()
			return nil, fmt.Errorf("connection to MAX lost during login")
		}
	}
	ql.Cancel()
	return nil, fmt.Errorf("the QR code wasn't scanned in time, please start again")
}

func (ql *QRLogin) SubmitUserInput(ctx context.Context, input map[string]string) (*bridgev2.LoginStep, error) {
	return ql.submitPassword(ctx, input["password"])
}

// PhoneLogin logs in with a phone number and an SMS code.
type PhoneLogin struct {
	*baseLogin
	authToken  string
	codeLength int
}

var _ bridgev2.LoginProcessUserInput = (*PhoneLogin)(nil)

func (pl *PhoneLogin) Start(ctx context.Context) (*bridgev2.LoginStep, error) {
	return &bridgev2.LoginStep{
		Type:         bridgev2.LoginStepTypeUserInput,
		StepID:       LoginStepIDPhone,
		Instructions: l10n.Unlocalized("Enter the phone number of your MAX account in international format."),
		UserInputParams: &bridgev2.LoginUserInputParams{
			Fields: []bridgev2.LoginInputDataField{{
				Type:    bridgev2.LoginInputFieldTypePhoneNumber,
				ID:      "phone",
				Name:    l10n.Unlocalized("Phone number"),
				Pattern: `^\+?[0-9 ()-]{7,20}$`,
			}},
		},
	}, nil
}

// normalizePhone returns a phone number in the international form.
func normalizePhone(phone string) string {
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, phone)
	// Russian numbers are often written as 8XXXXXXXXXX or 9XXXXXXXXX. With a plus, it's another country.
	switch plus := strings.HasPrefix(strings.TrimSpace(phone), "+"); {
	case !plus && len(digits) == 11 && digits[0] == '8':
		digits = "7" + digits[1:]
	case !plus && len(digits) == 10 && digits[0] == '9':
		digits = "7" + digits
	}
	return "+" + digits
}

func (pl *PhoneLogin) SubmitUserInput(ctx context.Context, input map[string]string) (*bridgev2.LoginStep, error) {
	if password, ok := input["password"]; ok {
		return pl.submitPassword(ctx, password)
	}
	cli := pl.getClient()
	if firstName, ok := input["first_name"]; ok {
		if cli == nil || pl.registerToken == "" {
			return nil, fmt.Errorf("unexpected registration submission")
		}
		if strings.TrimSpace(firstName) == "" {
			return nil, fmt.Errorf("a first name is required to register")
		}
		token, err := cli.ConfirmRegistration(ctx, strings.TrimSpace(firstName), strings.TrimSpace(input["last_name"]), pl.registerToken)
		if err != nil {
			pl.Cancel()
			return nil, fmt.Errorf("failed to register: %w", err)
		}
		return pl.finalize(ctx, token)
	}
	if code, ok := input["code"]; ok {
		if cli == nil || pl.authToken == "" {
			return nil, fmt.Errorf("unexpected code submission")
		}
		res, err := cli.CheckCode(ctx, pl.authToken, strings.TrimSpace(code))
		if text := retryText(err, "code"); text != "" {
			// MAX limits how many SMS it sends, so a typo shouldn't cost one
			return pl.codeStep(text), nil
		} else if err != nil {
			pl.Cancel()
			return nil, loginError("failed to check the code", err)
		}
		return pl.handleAuthResult(ctx, res)
	}
	phone := normalizePhone(input["phone"])
	if len(phone) < 8 {
		return nil, fmt.Errorf("invalid phone number")
	}
	if err := pl.connect(ctx); err != nil {
		return nil, err
	}
	if cli = pl.getClient(); cli == nil {
		return nil, errLoginCancelled
	}
	resp, err := cli.StartAuth(ctx, phone)
	if err != nil {
		pl.Cancel()
		var apiErr *maxclient.Error
		if errors.As(err, &apiErr) && strings.HasPrefix(apiErr.Code, "captcha") {
			return nil, fmt.Errorf("MAX requires a captcha before sending an SMS code to this server, " +
				"which the bridge can't show. Use `login qr` instead, or `login token` with a session " +
				"from web.max.ru")
		}
		return nil, loginError("failed to request an SMS code", err)
	}
	pl.authToken = resp.Token
	zerolog.Ctx(ctx).Info().
		Int("code_length", resp.CodeLength).
		Int("request_count_left", resp.RequestCountLeft).
		Int("request_max_duration", resp.RequestMaxDuration).
		Bool("mobile", pl.mobile).
		Msg("MAX accepted the SMS code request")
	pl.codeLength = resp.CodeLength
	if pl.codeLength <= 0 {
		pl.codeLength = 6
	}
	return pl.codeStep(fmt.Sprintf("Enter the %d-digit code sent to %s.", pl.codeLength, phone)), nil
}

func (pl *PhoneLogin) codeStep(instructions string) *bridgev2.LoginStep {
	return &bridgev2.LoginStep{
		Type:         bridgev2.LoginStepTypeUserInput,
		StepID:       LoginStepIDCode,
		Instructions: l10n.Unlocalized(instructions),
		UserInputParams: &bridgev2.LoginUserInputParams{
			Fields: []bridgev2.LoginInputDataField{{
				Type:    bridgev2.LoginInputFieldType2FACode,
				ID:      "code",
				Name:    l10n.Unlocalized("Code"),
				Pattern: fmt.Sprintf(`^[0-9]{%d}$`, pl.codeLength),
			}},
		},
	}
}

// TokenLogin logs in with an existing session token, e.g. copied from web.max.ru.
type TokenLogin struct {
	*baseLogin
}

var _ bridgev2.LoginProcessUserInput = (*TokenLogin)(nil)

func (tl *TokenLogin) Start(ctx context.Context) (*bridgev2.LoginStep, error) {
	return &bridgev2.LoginStep{
		Type:   bridgev2.LoginStepTypeUserInput,
		StepID: LoginStepIDToken,
		Instructions: l10n.Unlocalized("Enter a MAX session token, for example one taken from the local storage of a logged-in " +
			"web.max.ru browser session. Using the same device ID as that session is recommended."),
		UserInputParams: &bridgev2.LoginUserInputParams{
			Fields: []bridgev2.LoginInputDataField{{
				Type: bridgev2.LoginInputFieldTypeToken,
				ID:   "token",
				Name: l10n.Unlocalized("Token"),
			}, {
				Type:     bridgev2.LoginInputFieldTypeUsername,
				ID:       "device_id",
				Name:     l10n.Unlocalized("Device ID"),
				Optional: true,
			}},
		},
	}, nil
}

func (tl *TokenLogin) SubmitUserInput(ctx context.Context, input map[string]string) (*bridgev2.LoginStep, error) {
	token := strings.TrimSpace(input["token"])
	if token == "" {
		return nil, fmt.Errorf("token is required")
	}
	tl.deviceID = strings.TrimSpace(input["device_id"])
	if err := tl.connect(ctx); err != nil {
		return nil, err
	}
	return tl.finalize(ctx, token)
}
