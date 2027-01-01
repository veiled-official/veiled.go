package veiled

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRESTv10Conformance(t *testing.T) {
	var (
		gotAuditReason string
		gotMultipart   bool
		gotAvatarURI   string
		gotSoundVol    float64
		gotMemberFlags int
		gotTimeout     string
		retryAttempts  atomic.Int32
	)

	mux := http.NewServeMux()

	mux.HandleFunc("/api/v10/users/@me", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bot test-token" {
			http.Error(w, `{"code":0,"message":"Unauthorized"}`, http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"id":"1001","username":"VeiledBot","bot":true}`))
			return
		}
		if r.Method == http.MethodPatch {
			var body ModifyCurrentUserParams
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Avatar != nil {
				gotAvatarURI = *body.Avatar
			}
			_, _ = w.Write([]byte(`{"id":"1001","username":"VeiledBotV2","bot":true}`))
		}
	})

	mux.HandleFunc("/api/v10/channels/999999999999999999999999999999", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"code":50035,"message":"Invalid Form Body: channel_id exceeds uint64"}`))
	})

	mux.HandleFunc("/api/v10/guilds/429", func(w http.ResponseWriter, r *http.Request) {
		n := retryAttempts.Add(1)
		if n <= 2 {
			w.Header().Set("Retry-After", "0.01")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"message":"You are being rate limited.","retry_after":0.01,"global":false}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"429","name":"RateLimited Guild"}`))
	})

	mux.HandleFunc("/api/v10/guilds/2001/bulk-ban", func(w http.ResponseWriter, r *http.Request) {
		gotAuditReason = r.Header.Get("X-Audit-Log-Reason")
		_, _ = w.Write([]byte(`{"banned_users":["3001","3002"],"failed_users":[]}`))
	})
	mux.HandleFunc("/api/v10/guilds/2001/prune", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"pruned":7}`))
	})
	mux.HandleFunc("/api/v10/guilds/2001/audit-logs", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"audit_log_entries":[{"id":"9001","action_type":22,"reason":"spam"}]}`))
	})

	mux.HandleFunc("/api/v10/guilds/2001/members/3001", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPut:
			_, _ = w.Write([]byte(`{"user":{"id":"3001","username":"alice"},"nick":"Alice"}`))
		case http.MethodPatch:
			var body ModifyGuildMemberParams
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Flags != nil {
				gotMemberFlags = *body.Flags
			}
			if body.CommunicationDisabledUntil != nil {
				gotTimeout = *body.CommunicationDisabledUntil
			}
			_, _ = w.Write([]byte(`{"user":{"id":"3001","username":"alice"},"flags":4}`))
		}
	})

	mux.HandleFunc("/api/v10/channels/5001/messages", func(w http.ResponseWriter, r *http.Request) {
		ct := r.Header.Get("Content-Type")
		if strings.HasPrefix(ct, "multipart/form-data") {
			_, params, err := mime.ParseMediaType(ct)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mr := multipart.NewReader(r.Body, params["boundary"])
			hasJSON, hasFile := false, false
			for {
				p, err := mr.NextPart()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				if p.FormName() == "payload_json" {
					hasJSON = true
				}
				if p.FormName() == "files[0]" && p.FileName() == "hello.txt" {
					hasFile = true
				}
			}
			gotMultipart = hasJSON && hasFile
			_, _ = w.Write([]byte(`{"id":"6002","channel_id":"5001","content":"with file","attachments":[{"id":"7001","filename":"hello.txt","size":5,"url":"https://cdn.veiled.lol/hello.txt"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"6001","channel_id":"5001","content":"hello veiled"}`))
	})
	mux.HandleFunc("/api/v10/channels/5001/messages/6001", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPatch:
			_, _ = w.Write([]byte(`{"id":"6001","channel_id":"5001","content":"edited"}`))
		case http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		}
	})
	mux.HandleFunc("/api/v10/channels/5001/polls/6001/answers/1", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"users":[{"id":"3001","username":"alice"}]}`))
	})
	mux.HandleFunc("/api/v10/channels/5001/polls/6001/expire", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"6001","channel_id":"5001","content":"poll ended"}`))
	})

	mux.HandleFunc("/api/v10/applications/1001/commands", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"8001","name":"ping","description":"Ping!"}`))
	})
	mux.HandleFunc("/api/v10/applications/1001/guilds/2001/commands/8001/permissions", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"8001","application_id":"1001","guild_id":"2001","permissions":[{"id":"4001","type":1,"permission":true}]}`))
	})

	mux.HandleFunc("/api/v10/guilds/2001/soundboard-sounds", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var body CreateSoundboardSoundParams
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Volume != nil {
				gotSoundVol = *body.Volume
			}
			_, _ = w.Write([]byte(`{"sound_id":"7701","name":"airhorn","volume":0.75,"available":true}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[{"sound_id":"7701","name":"airhorn","volume":0.75,"available":true}]}`))
	})
	mux.HandleFunc("/api/v10/channels/5001/send-soundboard-sound", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("/api/v10/guilds/2001/auto-moderation/rules", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_, _ = w.Write([]byte(`{"id":"8801","guild_id":"2001","name":"No Spam","event_type":1,"trigger_type":1,"enabled":true,"actions":[{"type":1}]}`))
			return
		}
		_, _ = w.Write([]byte(`[{"id":"8801","guild_id":"2001","name":"No Spam","event_type":1,"trigger_type":1,"enabled":true,"actions":[{"type":1}]}]`))
	})
	mux.HandleFunc("/api/v10/guilds/2001/auto-moderation/rules/8801", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("/api/v10/stage-instances", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"9101","guild_id":"2001","channel_id":"5009","topic":"Town Hall","privacy_level":2}`))
	})
	mux.HandleFunc("/api/v10/stage-instances/5009", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_, _ = w.Write([]byte(`{"id":"9101","guild_id":"2001","channel_id":"5009","topic":"Updated Topic","privacy_level":2}`))
	})

	mux.HandleFunc("/api/v10/channels/5001/webhooks", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"9201","type":1,"channel_id":"5001","name":"Hook","token":"wh-secret"}`))
	})
	mux.HandleFunc("/api/v10/webhooks/9201/wh-secret", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("wait") == "true" {
			_, _ = w.Write([]byte(`{"id":"6099","channel_id":"5001","content":"from webhook"}`))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("/api/v10/applications/1001/role-connections/metadata", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"type":2,"key":"level","name":"Level","description":"Player level"}]`))
	})

	mux.HandleFunc("/api/v10/applications/1001/entitlements", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"9501","sku_id":"9601","application_id":"1001","user_id":"3001","type":8,"deleted":false}`))
	})
	mux.HandleFunc("/api/v10/applications/1001/entitlements/9501", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	client := NewClient("test-token", WithAPIBase(srv.URL+"/api/v10"))
	ctx := context.Background()

	me, err := client.GetCurrentUser(ctx)
	if err != nil || me.ID != "1001" {
		t.Fatalf("GetCurrentUser failed: %v, %+v", err, me)
	}
	avatarURI := EncodeDataURI("image/png", []byte{0x89, 0x50, 0x4E, 0x47})
	updated, err := client.ModifyCurrentUser(ctx, ModifyCurrentUserParams{Username: "VeiledBotV2", Avatar: &avatarURI})
	if err != nil || updated.Username != "VeiledBotV2" || !strings.HasPrefix(gotAvatarURI, "data:image/png;base64,") {
		t.Fatalf("ModifyCurrentUser failed: err=%v uri=%q", err, gotAvatarURI)
	}

	_, err = client.GetChannel(ctx, "999999999999999999999999999999")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 400 || apiErr.Code != 50035 {
		t.Fatalf("expected 400 APIError(50035), got %v", err)
	}

	guild, err := client.GetGuild(ctx, "429")
	if err != nil || guild.ID != "429" || retryAttempts.Load() != 3 {
		t.Fatalf("429 retry failed: err=%v guild=%+v attempts=%d", err, guild, retryAttempts.Load())
	}

	banRes, err := client.BulkGuildBan(ctx, "2001", BulkGuildBanParams{UserIDs: []string{"3001", "3002"}}, WithAuditLogReason("spam wave #1"))
	if err != nil || len(banRes.BannedUsers) != 2 {
		t.Fatalf("BulkGuildBan failed: %v", err)
	}
	if gotAuditReason != "spam%20wave%20%231" {
		t.Fatalf("expected URL-encoded X-Audit-Log-Reason, got %q", gotAuditReason)
	}
	pruneRes, err := client.BeginGuildPrune(ctx, "2001", GuildPruneParams{Days: 7})
	if err != nil || pruneRes.Pruned == nil || *pruneRes.Pruned != 7 {
		t.Fatalf("BeginGuildPrune failed: %v", err)
	}
	auditLog, err := client.GetGuildAuditLog(ctx, "2001", WithQuery("limit", "10"))
	if err != nil || len(auditLog.AuditLogEntries) != 1 {
		t.Fatalf("GetGuildAuditLog failed: %v", err)
	}

	if _, err := client.AddGuildMember(ctx, "2001", "3001", AddGuildMemberParams{AccessToken: "oauth2-tok", Nick: "Alice"}); err != nil {
		t.Fatalf("AddGuildMember failed: %v", err)
	}
	flags := 4
	timeout := "2027-01-01T00:00:00Z"
	if _, err := client.ModifyGuildMember(ctx, "2001", "3001", ModifyGuildMemberParams{Flags: &flags, CommunicationDisabledUntil: &timeout}); err != nil {
		t.Fatalf("ModifyGuildMember failed: %v", err)
	}
	if gotMemberFlags != 4 || gotTimeout != timeout {
		t.Fatalf("member patch mismatch: flags=%d timeout=%q", gotMemberFlags, gotTimeout)
	}

	msg, err := client.CreateMessage(ctx, "5001", MessageCreateParams{Content: "hello veiled"})
	if err != nil || msg.ID != "6001" {
		t.Fatalf("CreateMessage failed: %v", err)
	}
	editedContent := "edited"
	if _, err := client.EditMessage(ctx, "5001", "6001", MessageEditParams{Content: &editedContent}); err != nil {
		t.Fatalf("EditMessage failed: %v", err)
	}
	if err := client.DeleteMessage(ctx, "5001", "6001"); err != nil {
		t.Fatalf("DeleteMessage failed: %v", err)
	}
	mpMsg, err := client.CreateMessageWithFiles(ctx, "5001", MessageCreateParams{Content: "with file"}, []FileUpload{
		{Name: "hello.txt", ContentType: "text/plain", Data: []byte("hello")},
	})
	if err != nil || !gotMultipart || len(mpMsg.Attachments) != 1 {
		t.Fatalf("CreateMessageWithFiles failed: err=%v multipart=%v", err, gotMultipart)
	}
	voters, err := client.GetPollAnswerVoters(ctx, "5001", "6001", 1)
	if err != nil || len(voters.Users) != 1 {
		t.Fatalf("GetPollAnswerVoters failed: %v", err)
	}
	if _, err := client.ExpirePoll(ctx, "5001", "6001"); err != nil {
		t.Fatalf("ExpirePoll failed: %v", err)
	}

	cmd, err := client.CreateGlobalCommand(ctx, "1001", ApplicationCommand{Name: "ping", Description: "Ping!"})
	if err != nil || cmd.ID != "8001" {
		t.Fatalf("CreateGlobalCommand failed: %v", err)
	}
	perms, err := client.EditCommandPermissions(ctx, "1001", "2001", "8001", []ApplicationCommandPermission{{ID: "4001", Type: 1, Permission: true}})
	if err != nil || len(perms.Permissions) != 1 {
		t.Fatalf("EditCommandPermissions failed: %v", err)
	}

	vol := 0.75
	snd, err := client.CreateGuildSoundboardSound(ctx, "2001", CreateSoundboardSoundParams{
		Name:   "airhorn",
		Sound:  EncodeDataURI("audio/ogg", []byte("OggS")),
		Volume: &vol,
	})
	if err != nil || snd.Volume != 0.75 || gotSoundVol != 0.75 {
		t.Fatalf("CreateGuildSoundboardSound failed: err=%v vol=%v", err, gotSoundVol)
	}
	if err := client.SendSoundboardSound(ctx, "5001", SendSoundboardSoundParams{SoundID: "7701", SourceGuildID: "2001"}); err != nil {
		t.Fatalf("SendSoundboardSound failed: %v", err)
	}

	rule, err := client.CreateAutoModRule(ctx, "2001", AutoModRule{
		Name:        "No Spam",
		EventType:   1,
		TriggerType: 1,
		Enabled:     true,
		Actions:     []AutoModAction{{Type: 1}},
	})
	if err != nil || rule.ID != "8801" {
		t.Fatalf("CreateAutoModRule failed: %v", err)
	}
	if err := client.DeleteAutoModRule(ctx, "2001", "8801"); err != nil {
		t.Fatalf("DeleteAutoModRule failed: %v", err)
	}

	st, err := client.CreateStageInstance(ctx, CreateStageInstanceParams{ChannelID: "5009", Topic: "Town Hall", PrivacyLevel: 2})
	if err != nil || st.ID != "9101" {
		t.Fatalf("CreateStageInstance failed: %v", err)
	}
	newTopic := "Updated Topic"
	if _, err := client.ModifyStageInstance(ctx, "5009", ModifyStageInstanceParams{Topic: &newTopic}); err != nil {
		t.Fatalf("ModifyStageInstance failed: %v", err)
	}
	if err := client.DeleteStageInstance(ctx, "5009"); err != nil {
		t.Fatalf("DeleteStageInstance failed: %v", err)
	}

	wh, err := client.CreateWebhook(ctx, "5001", CreateWebhookParams{Name: "Hook"})
	if err != nil || wh.Token != "wh-secret" {
		t.Fatalf("CreateWebhook failed: %v", err)
	}
	whMsg, err := client.ExecuteWebhook(ctx, wh.ID, wh.Token, ExecuteWebhookParams{Content: "from webhook"}, true)
	if err != nil || whMsg == nil || whMsg.ID != "6099" {
		t.Fatalf("ExecuteWebhook failed: %v", err)
	}

	meta, err := client.UpdateApplicationRoleConnectionMetadata(ctx, "1001", []RoleConnectionMetadata{
		{Type: 2, Key: "level", Name: "Level", Description: "Player level"},
	})
	if err != nil || len(meta) != 1 {
		t.Fatalf("UpdateApplicationRoleConnectionMetadata failed: %v", err)
	}

	ent, err := client.CreateTestEntitlement(ctx, "1001", CreateTestEntitlementParams{SKUID: "9601", OwnerID: "3001", OwnerType: 2})
	if err != nil || ent.ID != "9501" {
		t.Fatalf("CreateTestEntitlement failed: %v", err)
	}
	if err := client.DeleteTestEntitlement(ctx, "1001", ent.ID); err != nil {
		t.Fatalf("DeleteTestEntitlement failed: %v", err)
	}
}

func TestEd25519VerifyInteractionSignature(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	pubHex := hex.EncodeToString(pub)
	ts := "1735689600"
	body := []byte(`{"id":"123","type":1}`)
	sig := ed25519.Sign(priv, append([]byte(ts), body...))
	sigHex := hex.EncodeToString(sig)

	if !VerifyInteractionSignature(pubHex, ts, body, sigHex) {
		t.Fatal("expected valid signature to pass")
	}
	if VerifyInteractionSignature(pubHex, ts, []byte(`{"id":"123","type":2}`), sigHex) {
		t.Fatal("expected tampered body to fail")
	}
	if VerifyInteractionSignature("invalid-hex", ts, body, sigHex) {
		t.Fatal("expected invalid hex public key to fail")
	}

	req := httptest.NewRequest(http.MethodPost, "/interactions", bytes.NewReader(body))
	req.Header.Set("X-Signature-Ed25519", sigHex)
	req.Header.Set("X-Signature-Timestamp", ts)
	gotBody, ok := VerifyInteractionRequest(req, pubHex)
	if !ok || string(gotBody) != string(body) {
		t.Fatalf("VerifyInteractionRequest failed: ok=%v body=%q", ok, string(gotBody))
	}
}

func writeServerWSFrame(w io.Writer, opcode byte, payload []byte) error {
	header := make([]byte, 0, 10)
	header = append(header, 0x80|opcode)
	length := len(payload)
	switch {
	case length <= 125:
		header = append(header, byte(length))
	case length <= 65535:
		header = append(header, 126, byte(length>>8), byte(length))
	default:
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(length))
		header = append(header, 127)
		header = append(header, ext[:]...)
	}
	if _, err := w.Write(header); err != nil {
		return err
	}
	if length > 0 {
		_, err := w.Write(payload)
		return err
	}
	return nil
}

func readClientWSFrame(r *bufio.Reader) (byte, []byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	op := hdr[0] & 0x0F
	masked := (hdr[1] & 0x80) != 0
	length := uint64(hdr[1] & 0x7F)
	if length == 126 {
		var ext [2]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	} else if length == 127 {
		var ext [8]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(r, mask[:]); err != nil {
			return 0, nil, err
		}
	}
	payload := make([]byte, length)
	if length > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			return 0, nil, err
		}
		if masked {
			for i := range payload {
				payload[i] ^= mask[i%4]
			}
		}
	}
	return op, payload, nil
}

func TestGatewayZlibStreamConformance(t *testing.T) {
	var (
		mu             sync.Mutex
		sawIdentify    bool
		sawHeartbeat   bool
		sawGuildReq    bool
		sawVoiceUpdate bool
		sawResume      bool
		sawQuery       string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sawQuery = r.URL.RawQuery
		mu.Unlock()

		secKey := r.Header.Get("Sec-WebSocket-Key")
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "hijack unsupported", http.StatusInternalServerError)
			return
		}
		conn, rw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()

		accept := computeWSAccept(secKey)
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\n" +
			"Upgrade: websocket\r\n" +
			"Connection: Upgrade\r\n" +
			"Sec-WebSocket-Accept: " + accept + "\r\n\r\n")
		_ = rw.Flush()

		var zbuf bytes.Buffer
		zw := zlib.NewWriter(&zbuf)
		sendZlib := func(v any) error {
			raw, err := json.Marshal(v)
			if err != nil {
				return err
			}
			zbuf.Reset()
			if _, err := zw.Write(raw); err != nil {
				return err
			}
			if err := zw.Flush(); err != nil {
				return err
			}
			return writeServerWSFrame(conn, wsOpBinary, zbuf.Bytes())
		}

		_ = sendZlib(map[string]any{
			"op": OpHello,
			"d":  map[string]any{"heartbeat_interval": 40},
		})

		for {
			op, payload, err := readClientWSFrame(rw.Reader)
			if err != nil || op == wsOpClose {
				return
			}
			var msg GatewayPayload
			if err := json.Unmarshal(payload, &msg); err != nil {
				continue
			}
			switch msg.Op {
			case OpIdentify:
				mu.Lock()
				sawIdentify = true
				mu.Unlock()
				_ = sendZlib(map[string]any{
					"op": OpDispatch,
					"s":  1,
					"t":  "READY",
					"d": map[string]any{
						"v":          10,
						"session_id": "sess-zlib-001",
						"user":       map[string]any{"id": "1001", "username": "VeiledBot"},
					},
				})
			case OpHeartbeat:
				mu.Lock()
				sawHeartbeat = true
				mu.Unlock()
				_ = sendZlib(map[string]any{"op": OpHeartbeatACK})
			case OpRequestGuildMembers:
				mu.Lock()
				sawGuildReq = true
				mu.Unlock()
				_ = sendZlib(map[string]any{
					"op": OpDispatch,
					"s":  2,
					"t":  "GUILD_MEMBERS_CHUNK",
					"d":  map[string]any{"guild_id": "2001", "members": []any{}},
				})
			case OpVoiceStateUpdate:
				mu.Lock()
				sawVoiceUpdate = true
				mu.Unlock()
			case OpResume:
				mu.Lock()
				sawResume = true
				mu.Unlock()
				_ = sendZlib(map[string]any{
					"op": OpDispatch,
					"s":  3,
					"t":  "RESUMED",
					"d":  map[string]any{},
				})
			}
		}
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/?v=10&encoding=json&compress=zlib-stream"

	readyCh := make(chan ReadyEvent, 1)
	chunkCh := make(chan struct{}, 1)
	resumedCh := make(chan struct{}, 1)

	gw := NewGatewayClient(GatewayConfig{
		Token:      "test-token",
		GatewayURL: wsURL,
		Intents:    IntentGuilds | IntentGuildMembers,
		OnDispatch: func(eventName string, data json.RawMessage) {
			switch eventName {
			case "READY":
				var r ReadyEvent
				if err := json.Unmarshal(data, &r); err == nil {
					select {
					case readyCh <- r:
					default:
					}
				}
			case "GUILD_MEMBERS_CHUNK":
				select {
				case chunkCh <- struct{}{}:
				default:
				}
			case "RESUMED":
				select {
				case resumedCh <- struct{}{}:
				default:
				}
			}
		},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := gw.Connect(ctx); err != nil {
		t.Fatalf("Connect failed: %v", err)
	}

	select {
	case ready := <-readyCh:
		if ready.SessionID != "sess-zlib-001" {
			t.Fatalf("unexpected session_id: %q", ready.SessionID)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for READY over zlib-stream")
	}

	deadline := time.Now().Add(2 * time.Second)
	for gw.HeartbeatAcks() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if gw.HeartbeatAcks() == 0 {
		t.Fatal("expected at least one HEARTBEAT_ACK")
	}

	if err := gw.RequestGuildMembers(RequestGuildMembersParams{GuildID: "2001", Limit: 10}); err != nil {
		t.Fatalf("RequestGuildMembers failed: %v", err)
	}
	select {
	case <-chunkCh:
	case <-ctx.Done():
		t.Fatal("timed out waiting for GUILD_MEMBERS_CHUNK")
	}

	chID := "5009"
	if err := gw.UpdateVoiceState(VoiceStateUpdateParams{GuildID: "2001", ChannelID: &chID, SelfDeaf: true}); err != nil {
		t.Fatalf("UpdateVoiceState failed: %v", err)
	}

	if err := gw.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if err := gw.Connect(ctx); err != nil {
		t.Fatalf("Reconnect for RESUME failed: %v", err)
	}
	defer func() { _ = gw.Close() }()

	select {
	case <-resumedCh:
	case <-ctx.Done():
		t.Fatal("timed out waiting for RESUMED")
	}

	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(sawQuery, "compress=zlib-stream") {
		t.Fatalf("expected compress=zlib-stream query, got %q", sawQuery)
	}
	if !sawIdentify || !sawHeartbeat || !sawGuildReq || !sawVoiceUpdate || !sawResume {
		t.Fatalf("missing gateway ops: identify=%v hb=%v guildReq=%v voice=%v resume=%v",
			sawIdentify, sawHeartbeat, sawGuildReq, sawVoiceUpdate, sawResume)
	}
}

func TestGatewayReconnectAndResumeOnResumeURL(t *testing.T) {
	var (
		mu             sync.Mutex
		sawResumeOnURL bool
		resumeSid      string
		resumeSeq      int64
	)

	resumeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secKey := r.Header.Get("Sec-WebSocket-Key")
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "hijack unsupported", http.StatusInternalServerError)
			return
		}
		conn, rw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()

		accept := computeWSAccept(secKey)
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\n" +
			"Upgrade: websocket\r\n" +
			"Connection: Upgrade\r\n" +
			"Sec-WebSocket-Accept: " + accept + "\r\n\r\n")
		_ = rw.Flush()

		helloBytes, _ := json.Marshal(map[string]any{
			"op": OpHello,
			"d":  map[string]any{"heartbeat_interval": 1000},
		})
		_ = writeServerWSFrame(conn, wsOpText, helloBytes)

		for {
			op, payload, err := readClientWSFrame(rw.Reader)
			if err != nil || op == wsOpClose {
				return
			}
			var msg GatewayPayload
			if err := json.Unmarshal(payload, &msg); err != nil {
				continue
			}
			if msg.Op == OpResume {
				var d struct {
					SessionID string `json:"session_id"`
					Seq       int64  `json:"seq"`
				}
				_ = json.Unmarshal(msg.D, &d)
				mu.Lock()
				sawResumeOnURL = true
				resumeSid = d.SessionID
				resumeSeq = d.Seq
				mu.Unlock()
				resumedBytes, _ := json.Marshal(map[string]any{
					"op": OpDispatch,
					"s":  2,
					"t":  "RESUMED",
					"d":  map[string]any{},
				})
				_ = writeServerWSFrame(conn, wsOpText, resumedBytes)
			}
		}
	}))
	defer resumeSrv.Close()

	resumeWSURL := "ws" + strings.TrimPrefix(resumeSrv.URL, "http")

	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secKey := r.Header.Get("Sec-WebSocket-Key")
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "hijack unsupported", http.StatusInternalServerError)
			return
		}
		conn, rw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()

		accept := computeWSAccept(secKey)
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\n" +
			"Upgrade: websocket\r\n" +
			"Connection: Upgrade\r\n" +
			"Sec-WebSocket-Accept: " + accept + "\r\n\r\n")
		_ = rw.Flush()

		helloBytes, _ := json.Marshal(map[string]any{
			"op": OpHello,
			"d":  map[string]any{"heartbeat_interval": 1000},
		})
		_ = writeServerWSFrame(conn, wsOpText, helloBytes)

		for {
			op, payload, err := readClientWSFrame(rw.Reader)
			if err != nil || op == wsOpClose {
				return
			}
			var msg GatewayPayload
			if err := json.Unmarshal(payload, &msg); err != nil {
				continue
			}
			if msg.Op == OpIdentify {
				readyBytes, _ := json.Marshal(map[string]any{
					"op": OpDispatch,
					"s":  1,
					"t":  "READY",
					"d": map[string]any{
						"v":                  10,
						"session_id":         "sess-rec-001",
						"resume_gateway_url": resumeWSURL,
						"user":               map[string]any{"id": "1001", "username": "VeiledBot"},
					},
				})
				_ = writeServerWSFrame(conn, wsOpText, readyBytes)

				reconnectBytes, _ := json.Marshal(map[string]any{"op": OpReconnect})
				_ = writeServerWSFrame(conn, wsOpText, reconnectBytes)
				return
			}
		}
	}))
	defer primarySrv.Close()

	primaryWSURL := "ws" + strings.TrimPrefix(primarySrv.URL, "http")
	resumedCh := make(chan struct{}, 1)

	gw := NewGatewayClient(GatewayConfig{
		Token:                   "test-token",
		GatewayURL:              primaryWSURL,
		Intents:                 IntentGuilds,
		ReconnectInitialBackoff: 10 * time.Millisecond,
		ReconnectMaxBackoff:     50 * time.Millisecond,
		OnDispatch: func(eventName string, data json.RawMessage) {
			if eventName == "RESUMED" {
				select {
				case resumedCh <- struct{}{}:
				default:
				}
			}
		},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	runErrCh := make(chan error, 1)
	go func() {
		runErrCh <- gw.Run(ctx)
	}()

	select {
	case <-resumedCh:
	case <-ctx.Done():
		t.Fatal("timed out waiting for RESUMED on resume_gateway_url after OpReconnect")
	}

	_ = gw.Close()
	if err := <-runErrCh; err != nil {
		t.Fatalf("Run returned unexpected error after Close: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if !sawResumeOnURL || resumeSid != "sess-rec-001" || resumeSeq != 1 {
		t.Fatalf("expected OpResume on resume_gateway_url with sess-rec-001 seq=1, got saw=%v sid=%q seq=%d",
			sawResumeOnURL, resumeSid, resumeSeq)
	}
}

func TestGatewayInvalidSessionClearsAndReidentifies(t *testing.T) {
	var (
		identifyCount atomic.Int32
		resumeCount   atomic.Int32
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secKey := r.Header.Get("Sec-WebSocket-Key")
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "hijack unsupported", http.StatusInternalServerError)
			return
		}
		conn, rw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()

		accept := computeWSAccept(secKey)
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\n" +
			"Upgrade: websocket\r\n" +
			"Connection: Upgrade\r\n" +
			"Sec-WebSocket-Accept: " + accept + "\r\n\r\n")
		_ = rw.Flush()

		helloBytes, _ := json.Marshal(map[string]any{
			"op": OpHello,
			"d":  map[string]any{"heartbeat_interval": 1000},
		})
		_ = writeServerWSFrame(conn, wsOpText, helloBytes)

		for {
			op, payload, err := readClientWSFrame(rw.Reader)
			if err != nil || op == wsOpClose {
				return
			}
			var msg GatewayPayload
			if err := json.Unmarshal(payload, &msg); err != nil {
				continue
			}
			switch msg.Op {
			case OpResume:
				resumeCount.Add(1)
			case OpIdentify:
				n := identifyCount.Add(1)
				if n == 1 {
					readyBytes, _ := json.Marshal(map[string]any{
						"op": OpDispatch,
						"s":  1,
						"t":  "READY",
						"d": map[string]any{
							"v":                  10,
							"session_id":         "sess-inv-001",
							"resume_gateway_url": "ws://127.0.0.1:1/should-not-be-used",
							"user":               map[string]any{"id": "1001", "username": "VeiledBot"},
						},
					})
					_ = writeServerWSFrame(conn, wsOpText, readyBytes)

					invBytes, _ := json.Marshal(map[string]any{
						"op": OpInvalidSession,
						"d":  false,
					})
					_ = writeServerWSFrame(conn, wsOpText, invBytes)
					return
				}
				readyBytes, _ := json.Marshal(map[string]any{
					"op": OpDispatch,
					"s":  1,
					"t":  "READY",
					"d": map[string]any{
						"v":          10,
						"session_id": "sess-inv-002",
						"user":       map[string]any{"id": "1001", "username": "VeiledBot"},
					},
				})
				_ = writeServerWSFrame(conn, wsOpText, readyBytes)
			}
		}
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	secondReadyCh := make(chan string, 1)

	gw := NewGatewayClient(GatewayConfig{
		Token:                   "test-token",
		GatewayURL:              wsURL,
		Intents:                 IntentGuilds,
		ReconnectInitialBackoff: 10 * time.Millisecond,
		ReconnectMaxBackoff:     50 * time.Millisecond,
		OnDispatch: func(eventName string, data json.RawMessage) {
			if eventName == "READY" {
				var r ReadyEvent
				if err := json.Unmarshal(data, &r); err == nil && r.SessionID == "sess-inv-002" {
					select {
					case secondReadyCh <- r.SessionID:
					default:
					}
				}
			}
		},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	runErrCh := make(chan error, 1)
	go func() {
		runErrCh <- gw.Run(ctx)
	}()

	select {
	case sid := <-secondReadyCh:
		if sid != "sess-inv-002" {
			t.Fatalf("unexpected second READY session_id: %q", sid)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for fresh READY after OpInvalidSession(false)")
	}

	_ = gw.Close()
	if err := <-runErrCh; err != nil {
		t.Fatalf("Run returned unexpected error after Close: %v", err)
	}

	if identifyCount.Load() != 2 || resumeCount.Load() != 0 {
		t.Fatalf("expected 2 OpIdentify and 0 OpResume, got identify=%d resume=%d",
			identifyCount.Load(), resumeCount.Load())
	}
	if gw.SessionID() != "sess-inv-002" {
		t.Fatalf("expected final session_id sess-inv-002, got %q", gw.SessionID())
	}
}

func TestValidateSnowflake(t *testing.T) {
	valid := []string{
		"1",
		"1001",
		"175928847299117063",
		"18446744073709551615", // max uint64
	}
	for _, id := range valid {
		if err := ValidateSnowflake(id); err != nil {
			t.Errorf("ValidateSnowflake(%q) unexpected error: %v", id, err)
		}
	}

	invalid := []string{
		"",
		"-1",
		"abc",
		"123abc",
		"18446744073709551616", // uint64 overflow
		"999999999999999999999",
	}
	for _, id := range invalid {
		if err := ValidateSnowflake(id); err == nil {
			t.Errorf("ValidateSnowflake(%q) expected error, got nil", id)
		}
	}
}

func TestRESTErrorNormalization(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v10/err/401", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":0,"message":"401: Unauthorized"}`))
	})
	mux.HandleFunc("/api/v10/err/403", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":50013,"message":"Missing Permissions"}`))
	})
	mux.HandleFunc("/api/v10/err/404", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":10003,"message":"Unknown Channel"}`))
	})
	mux.HandleFunc("/api/v10/err/500", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`internal server error`))
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	client := NewClient("test-token", WithAPIBase(srv.URL+"/api/v10"))
	ctx := context.Background()

	cases := []struct {
		path       string
		wantStatus int
		wantCode   int
		wantSubstr string
	}{
		{"/err/401", http.StatusUnauthorized, 0, "401: Unauthorized"},
		{"/err/403", http.StatusForbidden, 50013, "Missing Permissions"},
		{"/err/404", http.StatusNotFound, 10003, "Unknown Channel"},
		{"/err/500", http.StatusInternalServerError, 0, "internal server error"},
	}

	for _, tc := range cases {
		_, status, err := client.DoRaw(ctx, http.MethodGet, tc.path, nil)
		if status != tc.wantStatus {
			t.Errorf("GET %s status=%d want %d", tc.path, status, tc.wantStatus)
		}
		var apiErr *APIError
		if !errors.As(err, &apiErr) {
			t.Fatalf("GET %s expected *APIError, got %T (%v)", tc.path, err, err)
		}
		if apiErr.StatusCode != tc.wantStatus || apiErr.Code != tc.wantCode {
			t.Errorf("GET %s apiErr={status:%d code:%d} want {status:%d code:%d}",
				tc.path, apiErr.StatusCode, apiErr.Code, tc.wantStatus, tc.wantCode)
		}
		if !strings.Contains(apiErr.Error(), tc.wantSubstr) {
			t.Errorf("GET %s Error()=%q missing %q", tc.path, apiErr.Error(), tc.wantSubstr)
		}
	}
}
