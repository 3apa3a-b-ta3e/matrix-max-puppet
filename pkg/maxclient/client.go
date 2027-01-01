// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package maxclient

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"
)

const (
	// DefaultWebSocketURL is the endpoint used by PyMax (Oct 2026). Older clients
	// used wss://ws-api.oneme.ru/websocket, which can be set in the config if needed.
	DefaultWebSocketURL = "wss://api.oneme.ru/websocket"
	DefaultOrigin       = "https://web.max.ru"
	DefaultAppVersion   = "26.11.11"
	DefaultUserAgent    = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/147.0.0.0 Safari/537.36"

	// DefaultTCPHost is the mobile API endpoint (TLS). The mobile protocol allows
	// phone/SMS login without the captcha the web endpoint requires.
	DefaultTCPHost = "api2.oneme.ru"
	DefaultTCPPort = 443

	maxFrameSize = 16 * 1024 * 1024
)

var (
	ErrNotConnected = errors.New("not connected to MAX")
	ErrClosed       = errors.New("connection closed")
)

// Config contains the connection settings.
type Config struct {
	WebSocketURL string
	Origin       string
	DeviceID     string
	UserAgent    UserAgent
	Proxy        string

	// Mobile selects the TLS stream transport and mobile endpoint instead of the
	// WebSocket. Phone/SMS login needs this; QR and token login use the web path.
	Mobile  bool
	TCPHost string
	TCPPort int
	// InstanceID is the mobile mt_instanceid (a random hex string, kept per login).
	InstanceID string

	RequestTimeout time.Duration
	PingInterval   time.Duration
}

func (cfg *Config) fillDefaults() {
	if cfg.WebSocketURL == "" {
		cfg.WebSocketURL = DefaultWebSocketURL
	}
	if cfg.Origin == "" {
		cfg.Origin = DefaultOrigin
	}
	if cfg.RequestTimeout == 0 {
		cfg.RequestTimeout = 30 * time.Second
	}
	if cfg.PingInterval == 0 {
		cfg.PingInterval = 30 * time.Second
	}
	ua := &cfg.UserAgent
	if ua.DeviceType == "" {
		ua.DeviceType = "WEB"
	}
	if ua.Locale == "" {
		ua.Locale = "ru"
	}
	if ua.DeviceLocale == "" {
		ua.DeviceLocale = ua.Locale
	}
	if ua.OSVersion == "" {
		ua.OSVersion = "Linux"
	}
	if ua.DeviceName == "" {
		ua.DeviceName = "Chrome"
	}
	if ua.HeaderUserAgent == "" {
		ua.HeaderUserAgent = DefaultUserAgent
	}
	if ua.AppVersion == "" {
		ua.AppVersion = DefaultAppVersion
	}
	if ua.Screen == "" {
		ua.Screen = "1080x1920 1.0x"
	}
	if ua.Timezone == "" {
		ua.Timezone = "Europe/Moscow"
	}
	if cfg.TCPHost == "" {
		cfg.TCPHost = DefaultTCPHost
	}
	if cfg.TCPPort == 0 {
		cfg.TCPPort = DefaultTCPPort
	}
	if cfg.Mobile {
		if ua.DeviceType == "" || ua.DeviceType == "WEB" {
			ua.DeviceType = "ANDROID"
		}
		if ua.PushDeviceType == "" {
			ua.PushDeviceType = "GCM"
		}
		if ua.Arch == "" {
			ua.Arch = "arm64-v8a"
		}
		if ua.OSVersion == "Linux" {
			ua.OSVersion = "Android 13"
		}
		if ua.DeviceName == "Chrome" {
			ua.DeviceName = "Google Pixel 7"
		}
		// The Android app sends the build number of its version, which the server
		// needs to check the device attestation sent with an SMS code request.
		if ua.BuildNumber == 0 {
			ua.BuildNumber = fingerprintFor(ua.AppVersion).BuildNumber
		}
		// The Android app sends no browser user agent.
		ua.HeaderUserAgent = ""
	} else if ua.PushDeviceType == "" {
		ua.PushDeviceType = "WEBPUSH"
	}
}

// EventHandler is called for every server-initiated frame. It is called
// synchronously from the read loop, so it must not block for long.
type EventHandler func(frame *Frame)

// Client is a connection to the MAX WebSocket API.
type Client struct {
	cfg  Config
	log  zerolog.Logger
	http *http.Client
	// media is for uploads and downloads, which partly go to hosts with Russian certificates.
	media *http.Client

	// proxy is the parsed cfg.Proxy. If that can't be parsed, proxyErr is set and
	// nothing connects: going around the proxy could give away the server's address.
	proxy    *url.URL
	proxyErr error

	transport transport
	transLock sync.RWMutex
	writeLock sync.Mutex

	seq         atomic.Int64
	pending     map[int64]chan *Frame
	pendingLock sync.Mutex

	attachWaiters     map[string]chan struct{}
	attachWaitersLock sync.Mutex

	handler      EventHandler
	onDisconnect func(err error)

	ctx      context.Context
	cancel   context.CancelFunc
	done     chan struct{}
	closed   atomic.Bool
	closeErr error

	// sessionID identifies this connection, like the web client's clientSessionId.
	sessionID int64
	// callsSeed comes from the handshake and seeds the mobile device attestation.
	callsSeed int64
}

// New creates a new client. Call Connect to open the connection.
func New(cfg Config, log zerolog.Logger) *Client {
	cfg.fillDefaults()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	proxyURL, proxyErr := ParseProxy(cfg.Proxy)
	if proxyErr != nil || proxyURL != nil {
		transport.Proxy = func(*http.Request) (*url.URL, error) { return proxyURL, proxyErr }
	}
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	transport.TLSClientConfig.VerifyConnection = tlsReport(log)
	return &Client{
		cfg:           cfg,
		log:           log,
		http:          &http.Client{Transport: transport, Timeout: 15 * time.Minute},
		media:         &http.Client{Transport: newMediaTransport(transport, proxyURL), Timeout: 15 * time.Minute},
		proxy:         proxyURL,
		proxyErr:      proxyErr,
		pending:       make(map[int64]chan *Frame),
		attachWaiters: make(map[string]chan struct{}),
		done:          make(chan struct{}),
		sessionID:     time.Now().UnixMilli(),
	}
}

// DeviceID returns the device ID used in the handshake.
func (c *Client) DeviceID() string {
	return c.cfg.DeviceID
}

// SetEventHandler sets the function that receives server events.
func (c *Client) SetEventHandler(handler EventHandler) {
	c.handler = handler
}

// SetDisconnectHandler sets a function that is called once when the connection drops.
func (c *Client) SetDisconnectHandler(fn func(err error)) {
	c.onDisconnect = fn
}

// Done returns a channel that is closed when the connection is closed.
func (c *Client) Done() <-chan struct{} {
	return c.done
}

// Err returns the reason the connection was closed. Only valid after Done is closed.
func (c *Client) Err() error {
	select {
	case <-c.done:
		return c.closeErr
	default:
		return nil
	}
}

// Connect opens the connection and starts the read and ping loops.
func (c *Client) Connect(ctx context.Context) error {
	if c.proxyErr != nil {
		return c.proxyErr
	}
	var tr transport
	var err error
	if c.cfg.Mobile {
		tr, err = dialTCP(ctx, &c.cfg, c.proxy, tlsReport(c.log))
	} else {
		tr, err = dialWebSocket(ctx, &c.cfg, c.http.Transport)
	}
	if err != nil {
		return err
	}
	c.transLock.Lock()
	c.transport = tr
	c.transLock.Unlock()
	c.ctx, c.cancel = context.WithCancel(context.Background())
	go c.readLoop()
	go c.pingLoop()
	return nil
}

// Close closes the connection.
func (c *Client) Close() {
	c.closeWithError(ErrClosed)
}

func (c *Client) closeWithError(err error) {
	if !c.closed.CompareAndSwap(false, true) {
		return
	}
	if c.cancel != nil {
		c.cancel()
	}
	c.transLock.Lock()
	if c.transport != nil {
		_ = c.transport.close()
	}
	c.transLock.Unlock()
	c.pendingLock.Lock()
	for seq, ch := range c.pending {
		close(ch)
		delete(c.pending, seq)
	}
	c.pendingLock.Unlock()
	c.closeErr = err
	close(c.done)
	if c.onDisconnect != nil && !errors.Is(err, ErrClosed) {
		go c.onDisconnect(err)
	}
}

func (c *Client) readLoop() {
	for {
		c.transLock.RLock()
		tr := c.transport
		c.transLock.RUnlock()
		data, isText, err := tr.recv(c.ctx)
		if err != nil {
			if !c.closed.Load() {
				c.log.Warn().Err(err).Msg("Transport read failed")
			}
			c.closeWithError(err)
			return
		}
		var frame Frame
		if isText {
			// The original JSON encoding, kept for compatibility.
			err = json.Unmarshal(data, &frame)
		} else {
			var decoded *Frame
			if decoded, err = decodeFrame(data); decoded != nil {
				frame = *decoded
			}
		}
		if err != nil {
			c.log.Warn().Err(err).Int("cmd", int(frame.Cmd)).Int("opcode", int(frame.Opcode)).
				Int("size", len(data)).Msg("Failed to decode frame")
			frame.err = err
			c.answerPending(&frame)
			continue
		}
		if c.log.GetLevel() <= zerolog.TraceLevel {
			c.log.Trace().
				Int("cmd", int(frame.Cmd)).
				Int64("seq", frame.Seq).
				Int("opcode", int(frame.Opcode)).
				RawJSON("payload", payloadForLog(frame.Opcode, frame.Payload)).
				Msg("Received frame")
		}
		if c.answerPending(&frame) {
			continue
		}
		if frame.Opcode == OpNotifAttach {
			c.resolveAttachWaiter(frame.Payload)
		}
		if c.handler != nil {
			c.handler(&frame)
		}
	}
}

// answerPending gives a response to the request that waits for it. It returns false if there's none.
func (c *Client) answerPending(frame *Frame) bool {
	if frame.Cmd != CmdResponse && frame.Cmd != CmdError {
		return false
	}
	c.pendingLock.Lock()
	ch, ok := c.pending[frame.Seq]
	delete(c.pending, frame.Seq)
	c.pendingLock.Unlock()
	if ok {
		ch <- frame
	}
	return ok
}

func (c *Client) pingLoop() {
	ticker := time.NewTicker(c.cfg.PingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(c.ctx, 15*time.Second)
			_, err := c.Request(ctx, OpPing, map[string]any{"interactive": false})
			cancel()
			if err != nil && !c.closed.Load() {
				c.log.Warn().Err(err).Msg("Ping failed, closing connection")
				c.closeWithError(fmt.Errorf("ping failed: %w", err))
				return
			}
		}
	}
}

// Request sends a request frame and waits for the response.
// Server errors are returned as *Error.
func (c *Client) Request(ctx context.Context, opcode Opcode, payload any) (*Frame, error) {
	if c.closed.Load() {
		return nil, ErrClosed
	}
	c.transLock.RLock()
	tr := c.transport
	c.transLock.RUnlock()
	if tr == nil {
		return nil, ErrNotConnected
	}
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal payload: %w", err)
	}
	msgpackPayload, err := jsonToMsgpack(rawPayload)
	if err != nil {
		return nil, fmt.Errorf("failed to encode payload: %w", err)
	}
	return c.roundtrip(ctx, tr, opcode, msgpackPayload, rawPayload)
}

// RequestRaw sends a request whose payload may contain raw byte values (encoded
// as msgpack bin), which JSON can't carry. Used for the mobile fingerprint fields.
func (c *Client) RequestRaw(ctx context.Context, opcode Opcode, payload map[string]any) (*Frame, error) {
	if c.closed.Load() {
		return nil, ErrClosed
	}
	c.transLock.RLock()
	tr := c.transport
	c.transLock.RUnlock()
	if tr == nil {
		return nil, ErrNotConnected
	}
	msgpackPayload, err := msgpackEncodeMap(payload)
	if err != nil {
		return nil, fmt.Errorf("failed to encode payload: %w", err)
	}
	return c.roundtrip(ctx, tr, opcode, msgpackPayload, nil)
}

// roundtrip sends an already-encoded msgpack payload and waits for the response.
func (c *Client) roundtrip(ctx context.Context, tr transport, opcode Opcode, msgpackPayload, rawJSONForLog []byte) (*Frame, error) {
	// seq is an int16 on the wire; the web client reconnects before it overflows,
	// here it wraps around (responses come back quickly, so collisions are unlikely).
	seq := c.seq.Add(1)%seqModulo + 1
	data, err := encodeFrameRaw(CmdRequest, seq, opcode, msgpackPayload)
	if err != nil {
		return nil, err
	}
	ch := make(chan *Frame, 1)
	c.pendingLock.Lock()
	c.pending[seq] = ch
	c.pendingLock.Unlock()
	defer func() {
		c.pendingLock.Lock()
		delete(c.pending, seq)
		c.pendingLock.Unlock()
	}()

	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.cfg.RequestTimeout)
		defer cancel()
	}
	if opcode != OpPing && c.log.GetLevel() <= zerolog.TraceLevel {
		c.log.Trace().Int("opcode", int(opcode)).Int64("seq", seq).RawJSON("payload", payloadForLog(opcode, rawJSONForLog)).Msg("Sending request")
	}
	c.writeLock.Lock()
	err = tr.send(ctx, data, false)
	c.writeLock.Unlock()
	if err != nil {
		return nil, fmt.Errorf("failed to send frame: %w", err)
	}
	select {
	case resp, ok := <-ch:
		if !ok || resp == nil {
			return nil, ErrClosed
		}
		if resp.err != nil {
			return nil, fmt.Errorf("failed to decode the response to opcode %d: %w", opcode, resp.err)
		}
		if resp.Cmd == CmdError {
			apiErr := &Error{Opcode: opcode}
			if err = json.Unmarshal(resp.Payload, apiErr); err != nil || apiErr.Code == "" {
				apiErr.Code = "unknown"
				apiErr.Message = string(payloadForLog(opcode, resp.Payload))
			}
			return nil, apiErr
		}
		return resp, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.done:
		return nil, ErrClosed
	}
}

// RequestInto sends a request and decodes the response payload into out.
func (c *Client) RequestInto(ctx context.Context, opcode Opcode, payload any, out any) error {
	resp, err := c.Request(ctx, opcode, payload)
	if err != nil {
		return err
	}
	if out == nil || len(resp.Payload) == 0 {
		return nil
	}
	if err = json.Unmarshal(resp.Payload, out); err != nil {
		return fmt.Errorf("failed to decode response to opcode %d: %w", opcode, err)
	}
	return nil
}

func attachKey(kind string, id Int) string {
	return kind + ":" + id.String()
}

func (c *Client) registerAttachWaiter(kind string, id Int) chan struct{} {
	ch := make(chan struct{})
	c.attachWaitersLock.Lock()
	c.attachWaiters[attachKey(kind, id)] = ch
	c.attachWaitersLock.Unlock()
	return ch
}

func (c *Client) removeAttachWaiter(kind string, id Int) {
	c.attachWaitersLock.Lock()
	delete(c.attachWaiters, attachKey(kind, id))
	c.attachWaitersLock.Unlock()
}

func (c *Client) resolveAttachWaiter(payload json.RawMessage) {
	var evt AttachReadyEvent
	if err := json.Unmarshal(payload, &evt); err != nil {
		return
	}
	var key string
	switch {
	case evt.FileID != 0:
		key = attachKey("file", evt.FileID)
	case evt.VideoID != 0:
		key = attachKey("video", evt.VideoID)
	case evt.AudioID != 0:
		key = attachKey("audio", evt.AudioID)
	default:
		return
	}
	c.attachWaitersLock.Lock()
	ch, ok := c.attachWaiters[key]
	if ok {
		delete(c.attachWaiters, key)
	}
	c.attachWaitersLock.Unlock()
	if ok {
		close(ch)
	}
}
