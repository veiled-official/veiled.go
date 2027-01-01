package veiled

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	OpDispatch            = 0
	OpHeartbeat           = 1
	OpIdentify            = 2
	OpPresenceUpdate      = 3
	OpVoiceStateUpdate    = 4
	OpResume              = 6
	OpReconnect           = 7
	OpRequestGuildMembers = 8
	OpInvalidSession      = 9
	OpHello               = 10
	OpHeartbeatACK        = 11
)

const (
	IntentGuilds                = 1 << 0
	IntentGuildMembers          = 1 << 1
	IntentGuildModeration       = 1 << 2
	IntentGuildVoiceStates      = 1 << 7
	IntentGuildMessages         = 1 << 9
	IntentGuildMessageReactions = 1 << 10
	IntentDirectMessages        = 1 << 12
	IntentMessageContent        = 1 << 15
	IntentAutoModerationConfig  = 1 << 20
	IntentAutoModerationExec    = 1 << 21
	IntentGuildMessagePolls     = 1 << 24
)

var zlibFlushSuffix = []byte{0x00, 0x00, 0xff, 0xff}

type GatewayPayload struct {
	Op int             `json:"op"`
	D  json.RawMessage `json:"d,omitempty"`
	S  *int64          `json:"s,omitempty"`
	T  string          `json:"t,omitempty"`
}

type HelloData struct {
	HeartbeatInterval int `json:"heartbeat_interval"`
}

type ReadyEvent struct {
	V                int     `json:"v"`
	User             *User   `json:"user"`
	SessionID        string  `json:"session_id"`
	ResumeGatewayURL string  `json:"resume_gateway_url,omitempty"`
	Guilds           []Guild `json:"guilds,omitempty"`
}

type RequestGuildMembersParams struct {
	GuildID   string   `json:"guild_id"`
	Query     string   `json:"query,omitempty"`
	Limit     int      `json:"limit"`
	Presences bool     `json:"presences,omitempty"`
	UserIDs   []string `json:"user_ids,omitempty"`
	Nonce     string   `json:"nonce,omitempty"`
}

type VoiceStateUpdateParams struct {
	GuildID   string  `json:"guild_id"`
	ChannelID *string `json:"channel_id"`
	SelfMute  bool    `json:"self_mute"`
	SelfDeaf  bool    `json:"self_deaf"`
}

type GatewayConfig struct {
	Token                   string
	GatewayURL              string
	Intents                 int
	Shard                   *[2]int
	Properties              map[string]string
	ReconnectInitialBackoff time.Duration
	ReconnectMaxBackoff     time.Duration
	MaxReconnectAttempts    int
	OnDispatch              func(eventName string, data json.RawMessage)
	OnPayload               func(payload GatewayPayload)
	OnError                 func(err error)
}

type GatewayClient struct {
	cfg GatewayConfig

	mu               sync.RWMutex
	conn             *wsConn
	sessionID        string
	resumeGatewayURL string
	heartbeatAcked   atomic.Bool
	lastAckUnixNano  atomic.Int64
	heartbeatAcks    atomic.Int64
	seq              atomic.Int64
	hasSeq           atomic.Bool
	closed           atomic.Bool

	cancel context.CancelFunc
	done   chan struct{}
}

func NewGatewayClient(cfg GatewayConfig) *GatewayClient {
	if cfg.GatewayURL == "" {
		cfg.GatewayURL = DefaultGatewayURL
	}
	cfg.Token = strings.TrimPrefix(strings.TrimSpace(cfg.Token), "Bot ")
	if cfg.Properties == nil {
		cfg.Properties = map[string]string{
			"os":      runtime.GOOS,
			"browser": "veiled.go",
			"device":  "veiled.go",
		}
	}
	return &GatewayClient{cfg: cfg}
}

func (g *GatewayClient) SessionID() string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.sessionID
}

func (g *GatewayClient) ResumeGatewayURL() string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.resumeGatewayURL
}

func (g *GatewayClient) ClearSession() {
	g.mu.Lock()
	g.sessionID = ""
	g.resumeGatewayURL = ""
	g.mu.Unlock()
	g.seq.Store(0)
	g.hasSeq.Store(false)
}

func (g *GatewayClient) SetSessionState(sessionID string, seq int64) {
	g.mu.Lock()
	g.sessionID = sessionID
	g.mu.Unlock()
	if seq > 0 {
		g.seq.Store(seq)
		g.hasSeq.Store(true)
	}
}

func (g *GatewayClient) Sequence() int64 {
	return g.seq.Load()
}

func (g *GatewayClient) HeartbeatAcks() int64 {
	return g.heartbeatAcks.Load()
}

func (g *GatewayClient) dialURL() string {
	g.mu.RLock()
	sid := g.sessionID
	rurl := g.resumeGatewayURL
	g.mu.RUnlock()
	if sid != "" && g.hasSeq.Load() && rurl != "" {
		return ensureGatewayQuery(rurl)
	}
	return ensureGatewayQuery(g.cfg.GatewayURL)
}

func (g *GatewayClient) Connect(ctx context.Context) error {
	g.closed.Store(false)
	targetURL := g.dialURL()

	headers := http.Header{}
	headers.Set("User-Agent", UserAgent)

	conn, err := dialWS(ctx, targetURL, headers)
	if err != nil {
		return err
	}

	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	g.mu.Lock()
	g.conn = conn
	g.cancel = cancel
	g.done = done
	g.mu.Unlock()

	g.heartbeatAcked.Store(true)

	go g.readLoop(runCtx, conn, done)
	return nil
}

func (g *GatewayClient) disconnectCurrent() {
	g.mu.Lock()
	cancel := g.cancel
	conn := g.conn
	done := g.done
	g.conn = nil
	g.cancel = nil
	g.done = nil
	g.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if conn != nil {
		_ = conn.WriteClose(1000, "normal closure")
		_ = conn.Close()
	}
	if done != nil {
		<-done
	}
}

func (g *GatewayClient) reconnectBackoffs() (time.Duration, time.Duration) {
	initial := g.cfg.ReconnectInitialBackoff
	if initial <= 0 {
		initial = 500 * time.Millisecond
	}
	maxBackoff := g.cfg.ReconnectMaxBackoff
	if maxBackoff <= 0 {
		maxBackoff = 30 * time.Second
	}
	if maxBackoff < initial {
		maxBackoff = initial
	}
	return initial, maxBackoff
}

// Reconnect closes any active connection and re-dials using bounded exponential backoff.
func (g *GatewayClient) Reconnect(ctx context.Context) error {
	g.disconnectCurrent()
	g.closed.Store(false)

	backoff, maxBackoff := g.reconnectBackoffs()
	var lastErr error
	for attempt := 1; ; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if g.closed.Load() {
			return nil
		}
		if err := g.Connect(ctx); err == nil {
			return nil
		} else {
			lastErr = err
			if g.cfg.OnError != nil {
				g.cfg.OnError(err)
			}
		}
		if g.cfg.MaxReconnectAttempts > 0 && attempt >= g.cfg.MaxReconnectAttempts {
			return fmt.Errorf("gateway reconnect failed after %d attempts: %w", attempt, lastErr)
		}
		if err := defaultSleep(ctx, backoff); err != nil {
			return err
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

// Run connects to the gateway and automatically reconnects with bounded exponential
// backoff until ctx is canceled, Close is called, or MaxReconnectAttempts is exhausted.
func (g *GatewayClient) Run(ctx context.Context) error {
	g.closed.Store(false)
	initialBackoff, maxBackoff := g.reconnectBackoffs()
	backoff := initialBackoff
	attempts := 0

	for {
		if ctx.Err() != nil {
			g.disconnectCurrent()
			return ctx.Err()
		}
		if g.closed.Load() {
			return nil
		}

		if err := g.Connect(ctx); err != nil {
			attempts++
			if g.cfg.OnError != nil {
				g.cfg.OnError(err)
			}
			if g.cfg.MaxReconnectAttempts > 0 && attempts >= g.cfg.MaxReconnectAttempts {
				return fmt.Errorf("gateway connect failed after %d attempts: %w", attempts, err)
			}
			if sleepErr := defaultSleep(ctx, backoff); sleepErr != nil {
				return sleepErr
			}
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
			continue
		}

		attempts = 0
		backoff = initialBackoff

		g.mu.RLock()
		done := g.done
		g.mu.RUnlock()
		if done == nil {
			if g.closed.Load() {
				return nil
			}
			continue
		}

		select {
		case <-ctx.Done():
			g.disconnectCurrent()
			return ctx.Err()
		case <-done:
			if g.closed.Load() {
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if sleepErr := defaultSleep(ctx, initialBackoff); sleepErr != nil {
				return sleepErr
			}
		}
	}
}

func (g *GatewayClient) Close() error {
	g.closed.Store(true)
	g.mu.Lock()
	cancel := g.cancel
	conn := g.conn
	done := g.done
	g.conn = nil
	g.cancel = nil
	g.done = nil
	g.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	var err error
	if conn != nil {
		_ = conn.WriteClose(1000, "normal closure")
		err = conn.Close()
	}
	if done != nil {
		<-done
	}
	return err
}

func (g *GatewayClient) SendPayload(op int, data any) error {
	g.mu.RLock()
	conn := g.conn
	g.mu.RUnlock()
	if conn == nil {
		return errors.New("gateway not connected")
	}

	var rawD json.RawMessage
	if data != nil {
		b, err := json.Marshal(data)
		if err != nil {
			return err
		}
		rawD = b
	}
	payload := GatewayPayload{Op: op, D: rawD}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return conn.WriteText(encoded)
}

func (g *GatewayClient) SendHeartbeat() error {
	var d any
	if g.hasSeq.Load() {
		d = g.seq.Load()
	}
	return g.SendPayload(OpHeartbeat, d)
}

func (g *GatewayClient) SendIdentify() error {
	d := map[string]any{
		"token":      g.cfg.Token,
		"intents":    g.cfg.Intents,
		"properties": g.cfg.Properties,
	}
	if g.cfg.Shard != nil {
		d["shard"] = *g.cfg.Shard
	}
	return g.SendPayload(OpIdentify, d)
}

func (g *GatewayClient) SendResume() error {
	g.mu.RLock()
	sid := g.sessionID
	g.mu.RUnlock()
	if sid == "" {
		return errors.New("cannot resume without session_id")
	}
	return g.SendPayload(OpResume, map[string]any{
		"token":      g.cfg.Token,
		"session_id": sid,
		"seq":        g.seq.Load(),
	})
}

func (g *GatewayClient) RequestGuildMembers(params RequestGuildMembersParams) error {
	return g.SendPayload(OpRequestGuildMembers, params)
}

func (g *GatewayClient) UpdateVoiceState(params VoiceStateUpdateParams) error {
	return g.SendPayload(OpVoiceStateUpdate, params)
}

func (g *GatewayClient) readLoop(ctx context.Context, conn *wsConn, done chan struct{}) {
	defer close(done)

	var hbStopCh chan struct{}
	defer func() {
		if hbStopCh != nil {
			close(hbStopCh)
		}
	}()

	var (
		pipeW      *io.PipeWriter
		zlibMsgs   chan json.RawMessage
		zlibErrCh  chan error
		zlibActive bool
		zlibOnce   sync.Once
	)
	closeZlib := func() {
		if pipeW != nil {
			_ = pipeW.Close()
		}
	}
	defer closeZlib()

	startZlib := func() {
		zlibOnce.Do(func() {
			pr, pw := io.Pipe()
			pipeW = pw
			zlibMsgs = make(chan json.RawMessage, 16)
			zlibErrCh = make(chan error, 1)
			zlibActive = true

			go func() {
				defer close(zlibMsgs)
				zr, err := zlib.NewReader(pr)
				if err != nil {
					zlibErrCh <- err
					return
				}
				defer zr.Close()
				dec := json.NewDecoder(zr)
				for {
					var raw json.RawMessage
					if err := dec.Decode(&raw); err != nil {
						if !errors.Is(err, io.EOF) {
							zlibErrCh <- err
						}
						return
					}
					select {
					case zlibMsgs <- raw:
					case <-ctx.Done():
						return
					}
				}
			}()
		})
	}

	var zlibFrameBuf bytes.Buffer

	for {
		opcode, data, err := conn.ReadMessage()
		if err != nil {
			if ctx.Err() == nil && g.cfg.OnError != nil {
				g.cfg.OnError(err)
			}
			return
		}

		var rawPayload []byte
		switch opcode {
		case wsOpText:
			rawPayload = data
		case wsOpBinary:
			startZlib()
			zlibFrameBuf.Write(data)
			if !bytes.HasSuffix(zlibFrameBuf.Bytes(), zlibFlushSuffix) {
				continue
			}
			chunk := make([]byte, zlibFrameBuf.Len())
			copy(chunk, zlibFrameBuf.Bytes())
			zlibFrameBuf.Reset()

			if _, err := pipeW.Write(chunk); err != nil {
				if ctx.Err() == nil && g.cfg.OnError != nil {
					g.cfg.OnError(err)
				}
				return
			}
			select {
			case msg, ok := <-zlibMsgs:
				if !ok {
					return
				}
				rawPayload = msg
			case zerr := <-zlibErrCh:
				if ctx.Err() == nil && g.cfg.OnError != nil {
					g.cfg.OnError(zerr)
				}
				return
			case <-ctx.Done():
				return
			}
		default:
			continue
		}

		var payload GatewayPayload
		if err := json.Unmarshal(rawPayload, &payload); err != nil {
			if g.cfg.OnError != nil {
				g.cfg.OnError(fmt.Errorf("decode gateway payload: %w", err))
			}
			continue
		}

		if payload.S != nil {
			g.seq.Store(*payload.S)
			g.hasSeq.Store(true)
		}

		if g.cfg.OnPayload != nil {
			g.cfg.OnPayload(payload)
		}

		switch payload.Op {
		case OpHello:
			var hello HelloData
			if err := json.Unmarshal(payload.D, &hello); err == nil && hello.HeartbeatInterval > 0 {
				if hbStopCh != nil {
					close(hbStopCh)
				}
				hbStopCh = make(chan struct{})
				go g.heartbeatLoop(ctx, hbStopCh, time.Duration(hello.HeartbeatInterval)*time.Millisecond)
			}
			g.mu.RLock()
			sid := g.sessionID
			g.mu.RUnlock()
			var sendErr error
			if sid != "" && g.hasSeq.Load() {
				sendErr = g.SendResume()
			} else {
				sendErr = g.SendIdentify()
			}
			if sendErr != nil && g.cfg.OnError != nil {
				g.cfg.OnError(sendErr)
			}

		case OpHeartbeat:
			if err := g.SendHeartbeat(); err != nil && g.cfg.OnError != nil {
				g.cfg.OnError(err)
			}

		case OpHeartbeatACK:
			g.heartbeatAcked.Store(true)
			g.lastAckUnixNano.Store(time.Now().UnixNano())
			g.heartbeatAcks.Add(1)

		case OpReconnect:
			_ = conn.WriteClose(1000, "reconnecting")
			_ = conn.Close()
			return

		case OpInvalidSession:
			var resumable bool
			_ = json.Unmarshal(payload.D, &resumable)
			if !resumable {
				g.ClearSession()
			}
			_ = conn.WriteClose(1000, "invalid session")
			_ = conn.Close()
			return

		case OpDispatch:
			if payload.T == "READY" {
				var ready ReadyEvent
				if err := json.Unmarshal(payload.D, &ready); err == nil {
					g.mu.Lock()
					g.sessionID = ready.SessionID
					if ready.ResumeGatewayURL != "" {
						g.resumeGatewayURL = ready.ResumeGatewayURL
					}
					g.mu.Unlock()
				}
			}
			if g.cfg.OnDispatch != nil {
				g.cfg.OnDispatch(payload.T, payload.D)
			}
		}
		_ = zlibActive
	}
}

func (g *GatewayClient) heartbeatLoop(ctx context.Context, stopCh <-chan struct{}, interval time.Duration) {
	if interval <= 0 {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-stopCh:
			return
		case <-ticker.C:
			g.heartbeatAcked.Store(false)
			if err := g.SendHeartbeat(); err != nil {
				if ctx.Err() == nil && g.cfg.OnError != nil {
					g.cfg.OnError(err)
				}
				return
			}
		}
	}
}

func ensureGatewayQuery(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	if q.Get("v") == "" {
		q.Set("v", "10")
	}
	if q.Get("encoding") == "" {
		q.Set("encoding", "json")
	}
	if q.Get("compress") == "" {
		q.Set("compress", "zlib-stream")
	}
	u.RawQuery = q.Encode()
	return u.String()
}
