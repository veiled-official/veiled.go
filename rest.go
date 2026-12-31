package veiled

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type Client struct {
	Token      string
	APIBase    string
	HTTPClient *http.Client
	UserAgent  string
	MaxRetries int

	SleepFn func(ctx context.Context, d time.Duration) error
}

type ClientOption func(*Client)

func WithAPIBase(baseURL string) ClientOption {
	return func(c *Client) {
		if baseURL != "" {
			c.APIBase = strings.TrimRight(baseURL, "/")
		}
	}
}

func WithHTTPClient(hc *http.Client) ClientOption {
	return func(c *Client) {
		if hc != nil {
			c.HTTPClient = hc
		}
	}
}

func WithMaxRetries(n int) ClientOption {
	return func(c *Client) {
		if n >= 0 {
			c.MaxRetries = n
		}
	}
}

func NewClient(token string, opts ...ClientOption) *Client {
	c := &Client{
		Token:      normalizeBotToken(token),
		APIBase:    DefaultAPIBase,
		HTTPClient: &http.Client{Timeout: 30 * time.Second},
		UserAgent:  UserAgent,
		MaxRetries: 5,
		SleepFn:    defaultSleep,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

func defaultSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Client) RouteURL(path string) string {
	base := c.APIBase
	if base == "" {
		base = DefaultAPIBase
	}
	return strings.TrimRight(base, "/") + "/" + strings.TrimLeft(path, "/")
}

func (c *Client) DoRaw(ctx context.Context, method, path string, body any, opts ...RequestOption) ([]byte, int, error) {
	var bodyBytes []byte
	contentType := ""
	if body != nil {
		var err error
		bodyBytes, err = json.Marshal(body)
		if err != nil {
			return nil, 0, fmt.Errorf("marshal request body: %w", err)
		}
		contentType = "application/json"
	}
	return c.doBytes(ctx, method, path, contentType, bodyBytes, opts...)
}

func (c *Client) DoJSON(ctx context.Context, method, path string, body any, out any, opts ...RequestOption) error {
	data, _, err := c.DoRaw(ctx, method, path, body, opts...)
	if err != nil {
		return err
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("unmarshal response from %s %s: %w", method, path, err)
		}
	}
	return nil
}

func (c *Client) doBytes(ctx context.Context, method, path, contentType string, bodyBytes []byte, opts ...RequestOption) ([]byte, int, error) {
	var cfg requestConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	fullURL := c.RouteURL(path)
	if len(cfg.query) > 0 {
		if strings.Contains(fullURL, "?") {
			fullURL += "&" + cfg.query.Encode()
		} else {
			fullURL += "?" + cfg.query.Encode()
		}
	}

	hc := c.HTTPClient
	if hc == nil {
		hc = http.DefaultClient
	}
	sleepFn := c.SleepFn
	if sleepFn == nil {
		sleepFn = defaultSleep
	}

	maxRetries := c.MaxRetries
	if maxRetries < 0 {
		maxRetries = 0
	}

	for attempt := 0; ; attempt++ {
		var reader io.Reader
		if len(bodyBytes) > 0 {
			reader = bytes.NewReader(bodyBytes)
		}

		req, err := http.NewRequestWithContext(ctx, method, fullURL, reader)
		if err != nil {
			return nil, 0, err
		}
		if c.Token != "" {
			req.Header.Set("Authorization", c.Token)
		}
		if c.UserAgent != "" {
			req.Header.Set("User-Agent", c.UserAgent)
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		for k, vals := range cfg.headers {
			for _, v := range vals {
				req.Header.Set(k, v)
			}
		}

		res, err := hc.Do(req)
		if err != nil {
			return nil, 0, err
		}
		data, readErr := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if readErr != nil {
			return nil, res.StatusCode, readErr
		}

		if res.StatusCode == http.StatusTooManyRequests && attempt < maxRetries {
			delay := parseRetryAfter(res.Header, data)
			if err := sleepFn(ctx, delay); err != nil {
				return data, res.StatusCode, err
			}
			continue
		}

		if res.StatusCode >= 400 {
			apiErr := &APIError{
				StatusCode: res.StatusCode,
				RawBody:    data,
			}
			_ = json.Unmarshal(data, apiErr)
			return data, res.StatusCode, apiErr
		}
		return data, res.StatusCode, nil
	}
}

func parseRetryAfter(headers http.Header, body []byte) time.Duration {
	if ra := strings.TrimSpace(headers.Get("Retry-After")); ra != "" {
		if secs, err := strconv.ParseFloat(ra, 64); err == nil && secs > 0 && !math.IsNaN(secs) {
			return time.Duration(secs * float64(time.Second))
		}
	}
	if ra := strings.TrimSpace(headers.Get("X-RateLimit-Reset-After")); ra != "" {
		if secs, err := strconv.ParseFloat(ra, 64); err == nil && secs > 0 && !math.IsNaN(secs) {
			return time.Duration(secs * float64(time.Second))
		}
	}
	var payload struct {
		RetryAfter float64 `json:"retry_after"`
	}
	if err := json.Unmarshal(body, &payload); err == nil && payload.RetryAfter > 0 {
		return time.Duration(payload.RetryAfter * float64(time.Second))
	}
	return 1 * time.Second
}

type User struct {
	ID            string  `json:"id"`
	Username      string  `json:"username"`
	Discriminator string  `json:"discriminator,omitempty"`
	GlobalName    *string `json:"global_name,omitempty"`
	Avatar        *string `json:"avatar,omitempty"`
	Bot           bool    `json:"bot,omitempty"`
	Banner        *string `json:"banner,omitempty"`
	AccentColor   *int    `json:"accent_color,omitempty"`
	Flags         int     `json:"flags,omitempty"`
	PublicFlags   int     `json:"public_flags,omitempty"`
}

type ModifyCurrentUserParams struct {
	Username string  `json:"username,omitempty"`
	Avatar   *string `json:"avatar,omitempty"`
	Banner   *string `json:"banner,omitempty"`
}

type Guild struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Icon        *string `json:"icon,omitempty"`
	OwnerID     string  `json:"owner_id,omitempty"`
	Description *string `json:"description,omitempty"`
}

type Channel struct {
	ID       string `json:"id"`
	Type     int    `json:"type"`
	GuildID  string `json:"guild_id,omitempty"`
	Name     string `json:"name,omitempty"`
	Topic    string `json:"topic,omitempty"`
	Position int    `json:"position,omitempty"`
	ParentID string `json:"parent_id,omitempty"`
}

type Role struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Color       int    `json:"color"`
	Hoist       bool   `json:"hoist"`
	Position    int    `json:"position"`
	Permissions string `json:"permissions"`
	Mentionable bool   `json:"mentionable"`
}

type Member struct {
	User                       *User    `json:"user,omitempty"`
	Nick                       *string  `json:"nick,omitempty"`
	Roles                      []string `json:"roles,omitempty"`
	JoinedAt                   string   `json:"joined_at,omitempty"`
	Deaf                       bool     `json:"deaf,omitempty"`
	Mute                       bool     `json:"mute,omitempty"`
	Flags                      int      `json:"flags,omitempty"`
	CommunicationDisabledUntil *string  `json:"communication_disabled_until,omitempty"`
}

type AddGuildMemberParams struct {
	AccessToken string   `json:"access_token"`
	Nick        string   `json:"nick,omitempty"`
	Roles       []string `json:"roles,omitempty"`
	Mute        bool     `json:"mute,omitempty"`
	Deaf        bool     `json:"deaf,omitempty"`
}

type ModifyGuildMemberParams struct {
	Nick                       *string  `json:"nick,omitempty"`
	Roles                      []string `json:"roles,omitempty"`
	Mute                       *bool    `json:"mute,omitempty"`
	Deaf                       *bool    `json:"deaf,omitempty"`
	ChannelID                  *string  `json:"channel_id,omitempty"`
	CommunicationDisabledUntil *string  `json:"communication_disabled_until,omitempty"`
	Flags                      *int     `json:"flags,omitempty"`
}

type BulkGuildBanParams struct {
	UserIDs              []string `json:"user_ids"`
	DeleteMessageSeconds int      `json:"delete_message_seconds,omitempty"`
}

type BulkGuildBanResponse struct {
	BannedUsers []string `json:"banned_users"`
	FailedUsers []string `json:"failed_users"`
}

type GuildPruneParams struct {
	Days              int      `json:"days,omitempty"`
	ComputePruneCount *bool    `json:"compute_prune_count,omitempty"`
	IncludeRoles      []string `json:"include_roles,omitempty"`
}

type GuildPruneResult struct {
	Pruned *int `json:"pruned"`
}

type Embed struct {
	Title       string       `json:"title,omitempty"`
	Description string       `json:"description,omitempty"`
	URL         string       `json:"url,omitempty"`
	Color       int          `json:"color,omitempty"`
	Fields      []EmbedField `json:"fields,omitempty"`
}

type EmbedField struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Inline bool   `json:"inline,omitempty"`
}

type Attachment struct {
	ID          string `json:"id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type,omitempty"`
	Size        int    `json:"size"`
	URL         string `json:"url"`
}

type FileUpload struct {
	Name        string
	ContentType string
	Data        []byte
}

type PollMedia struct {
	Text  string         `json:"text,omitempty"`
	Emoji map[string]any `json:"emoji,omitempty"`
}

type PollAnswer struct {
	AnswerID  int       `json:"answer_id,omitempty"`
	PollMedia PollMedia `json:"poll_media"`
}

type PollCreateRequest struct {
	Question         PollMedia    `json:"question"`
	Answers          []PollAnswer `json:"answers"`
	Duration         int          `json:"duration,omitempty"`
	AllowMultiselect bool         `json:"allow_multiselect,omitempty"`
	LayoutType       int          `json:"layout_type,omitempty"`
}

type Poll struct {
	Question         PollMedia    `json:"question"`
	Answers          []PollAnswer `json:"answers"`
	Expiry           *string      `json:"expiry,omitempty"`
	AllowMultiselect bool         `json:"allow_multiselect"`
	LayoutType       int          `json:"layout_type"`
}

type PollVotersResponse struct {
	Users []User `json:"users"`
}

type MessageCreateParams struct {
	Content    string             `json:"content,omitempty"`
	TTS        bool               `json:"tts,omitempty"`
	Embeds     []Embed            `json:"embeds,omitempty"`
	Components []map[string]any   `json:"components,omitempty"`
	Flags      int                `json:"flags,omitempty"`
	Poll       *PollCreateRequest `json:"poll,omitempty"`
}

type MessageEditParams struct {
	Content    *string          `json:"content,omitempty"`
	Embeds     []Embed          `json:"embeds,omitempty"`
	Components []map[string]any `json:"components,omitempty"`
	Flags      *int             `json:"flags,omitempty"`
}

type Message struct {
	ID          string       `json:"id"`
	ChannelID   string       `json:"channel_id"`
	Author      *User        `json:"author,omitempty"`
	Content     string       `json:"content"`
	Timestamp   string       `json:"timestamp,omitempty"`
	Embeds      []Embed      `json:"embeds,omitempty"`
	Attachments []Attachment `json:"attachments,omitempty"`
	Poll        *Poll        `json:"poll,omitempty"`
	Flags       int          `json:"flags,omitempty"`
}

type ApplicationCommandOption struct {
	Type        int                        `json:"type"`
	Name        string                     `json:"name"`
	Description string                     `json:"description"`
	Required    bool                       `json:"required,omitempty"`
	Options     []ApplicationCommandOption `json:"options,omitempty"`
}

type ApplicationCommand struct {
	ID                       string                     `json:"id,omitempty"`
	Type                     int                        `json:"type,omitempty"`
	ApplicationID            string                     `json:"application_id,omitempty"`
	GuildID                  string                     `json:"guild_id,omitempty"`
	Name                     string                     `json:"name"`
	Description              string                     `json:"description,omitempty"`
	Options                  []ApplicationCommandOption `json:"options,omitempty"`
	DefaultMemberPermissions *string                    `json:"default_member_permissions,omitempty"`
}

type ApplicationCommandPermission struct {
	ID         string `json:"id"`
	Type       int    `json:"type"`
	Permission bool   `json:"permission"`
}

type GuildApplicationCommandPermissions struct {
	ID            string                         `json:"id"`
	ApplicationID string                         `json:"application_id"`
	GuildID       string                         `json:"guild_id"`
	Permissions   []ApplicationCommandPermission `json:"permissions"`
}

type SoundboardSound struct {
	SoundID   string  `json:"sound_id"`
	Name      string  `json:"name"`
	Volume    float64 `json:"volume"`
	EmojiID   *string `json:"emoji_id,omitempty"`
	EmojiName *string `json:"emoji_name,omitempty"`
	GuildID   string  `json:"guild_id,omitempty"`
	Available bool    `json:"available,omitempty"`
}

type CreateSoundboardSoundParams struct {
	Name      string   `json:"name"`
	Sound     string   `json:"sound"`
	Volume    *float64 `json:"volume,omitempty"`
	EmojiID   *string  `json:"emoji_id,omitempty"`
	EmojiName *string  `json:"emoji_name,omitempty"`
}

type ModifySoundboardSoundParams struct {
	Name      *string  `json:"name,omitempty"`
	Volume    *float64 `json:"volume,omitempty"`
	EmojiID   *string  `json:"emoji_id,omitempty"`
	EmojiName *string  `json:"emoji_name,omitempty"`
}

type SendSoundboardSoundParams struct {
	SoundID       string `json:"sound_id"`
	SourceGuildID string `json:"source_guild_id,omitempty"`
}

type AutoModAction struct {
	Type     int            `json:"type"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

type AutoModRule struct {
	ID              string          `json:"id,omitempty"`
	GuildID         string          `json:"guild_id,omitempty"`
	Name            string          `json:"name"`
	CreatorID       string          `json:"creator_id,omitempty"`
	EventType       int             `json:"event_type"`
	TriggerType     int             `json:"trigger_type"`
	TriggerMetadata map[string]any  `json:"trigger_metadata,omitempty"`
	Actions         []AutoModAction `json:"actions"`
	Enabled         bool            `json:"enabled"`
	ExemptRoles     []string        `json:"exempt_roles,omitempty"`
	ExemptChannels  []string        `json:"exempt_channels,omitempty"`
}

type AuditLogEntry struct {
	ID         string           `json:"id"`
	TargetID   *string          `json:"target_id,omitempty"`
	UserID     *string          `json:"user_id,omitempty"`
	ActionType int              `json:"action_type"`
	Reason     string           `json:"reason,omitempty"`
	Changes    []map[string]any `json:"changes,omitempty"`
}

type AuditLog struct {
	AuditLogEntries []AuditLogEntry `json:"audit_log_entries"`
	Users           []User          `json:"users,omitempty"`
}

type StageInstance struct {
	ID           string `json:"id"`
	GuildID      string `json:"guild_id"`
	ChannelID    string `json:"channel_id"`
	Topic        string `json:"topic"`
	PrivacyLevel int    `json:"privacy_level"`
}

type CreateStageInstanceParams struct {
	ChannelID    string `json:"channel_id"`
	Topic        string `json:"topic"`
	PrivacyLevel int    `json:"privacy_level,omitempty"`
}

type ModifyStageInstanceParams struct {
	Topic        *string `json:"topic,omitempty"`
	PrivacyLevel *int    `json:"privacy_level,omitempty"`
}

type Webhook struct {
	ID        string  `json:"id"`
	Type      int     `json:"type"`
	GuildID   string  `json:"guild_id,omitempty"`
	ChannelID string  `json:"channel_id"`
	Name      *string `json:"name,omitempty"`
	Avatar    *string `json:"avatar,omitempty"`
	Token     string  `json:"token,omitempty"`
}

type CreateWebhookParams struct {
	Name   string  `json:"name"`
	Avatar *string `json:"avatar,omitempty"`
}

type ModifyWebhookParams struct {
	Name      *string `json:"name,omitempty"`
	Avatar    *string `json:"avatar,omitempty"`
	ChannelID *string `json:"channel_id,omitempty"`
}

type ExecuteWebhookParams struct {
	Content   string  `json:"content,omitempty"`
	Username  string  `json:"username,omitempty"`
	AvatarURL string  `json:"avatar_url,omitempty"`
	TTS       bool    `json:"tts,omitempty"`
	Embeds    []Embed `json:"embeds,omitempty"`
}

type RoleConnectionMetadata struct {
	Type        int    `json:"type"`
	Key         string `json:"key"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

type Entitlement struct {
	ID            string `json:"id"`
	SKUID         string `json:"sku_id"`
	ApplicationID string `json:"application_id"`
	UserID        string `json:"user_id,omitempty"`
	GuildID       string `json:"guild_id,omitempty"`
	Type          int    `json:"type"`
	Deleted       bool   `json:"deleted"`
	Consumed      bool   `json:"consumed,omitempty"`
}

type CreateTestEntitlementParams struct {
	SKUID     string `json:"sku_id"`
	OwnerID   string `json:"owner_id"`
	OwnerType int    `json:"owner_type"`
}

type GatewayInfo struct {
	URL    string `json:"url"`
	Shards int    `json:"shards,omitempty"`
}

func (c *Client) GetCurrentUser(ctx context.Context) (*User, error) {
	var u User
	if err := c.DoJSON(ctx, http.MethodGet, "/users/@me", nil, &u); err != nil {
		return nil, err
	}
	return &u, nil
}

func (c *Client) ModifyCurrentUser(ctx context.Context, params ModifyCurrentUserParams) (*User, error) {
	var u User
	if err := c.DoJSON(ctx, http.MethodPatch, "/users/@me", params, &u); err != nil {
		return nil, err
	}
	return &u, nil
}

func (c *Client) GetUser(ctx context.Context, userID string) (*User, error) {
	var u User
	if err := c.DoJSON(ctx, http.MethodGet, "/users/"+url.PathEscape(userID), nil, &u); err != nil {
		return nil, err
	}
	return &u, nil
}

func (c *Client) GetCurrentUserGuilds(ctx context.Context, opts ...RequestOption) ([]Guild, error) {
	var out []Guild
	if err := c.DoJSON(ctx, http.MethodGet, "/users/@me/guilds", nil, &out, opts...); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) LeaveGuild(ctx context.Context, guildID string) error {
	return c.DoJSON(ctx, http.MethodDelete, "/users/@me/guilds/"+url.PathEscape(guildID), nil, nil)
}

func (c *Client) CreateDM(ctx context.Context, recipientID string) (*Channel, error) {
	var ch Channel
	err := c.DoJSON(ctx, http.MethodPost, "/users/@me/channels", map[string]string{"recipient_id": recipientID}, &ch)
	if err != nil {
		return nil, err
	}
	return &ch, nil
}

func (c *Client) GetGuild(ctx context.Context, guildID string, opts ...RequestOption) (*Guild, error) {
	var g Guild
	if err := c.DoJSON(ctx, http.MethodGet, "/guilds/"+url.PathEscape(guildID), nil, &g, opts...); err != nil {
		return nil, err
	}
	return &g, nil
}

func (c *Client) ModifyGuild(ctx context.Context, guildID string, payload map[string]any, opts ...RequestOption) (*Guild, error) {
	var g Guild
	if err := c.DoJSON(ctx, http.MethodPatch, "/guilds/"+url.PathEscape(guildID), payload, &g, opts...); err != nil {
		return nil, err
	}
	return &g, nil
}

func (c *Client) DeleteGuild(ctx context.Context, guildID string) error {
	return c.DoJSON(ctx, http.MethodDelete, "/guilds/"+url.PathEscape(guildID), nil, nil)
}

func (c *Client) GetGuildChannels(ctx context.Context, guildID string) ([]Channel, error) {
	var out []Channel
	if err := c.DoJSON(ctx, http.MethodGet, "/guilds/"+url.PathEscape(guildID)+"/channels", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) CreateGuildChannel(ctx context.Context, guildID string, payload map[string]any, opts ...RequestOption) (*Channel, error) {
	var ch Channel
	if err := c.DoJSON(ctx, http.MethodPost, "/guilds/"+url.PathEscape(guildID)+"/channels", payload, &ch, opts...); err != nil {
		return nil, err
	}
	return &ch, nil
}

func (c *Client) GetGuildRoles(ctx context.Context, guildID string) ([]Role, error) {
	var out []Role
	if err := c.DoJSON(ctx, http.MethodGet, "/guilds/"+url.PathEscape(guildID)+"/roles", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) CreateGuildRole(ctx context.Context, guildID string, payload map[string]any, opts ...RequestOption) (*Role, error) {
	var r Role
	if err := c.DoJSON(ctx, http.MethodPost, "/guilds/"+url.PathEscape(guildID)+"/roles", payload, &r, opts...); err != nil {
		return nil, err
	}
	return &r, nil
}

func (c *Client) ModifyGuildRole(ctx context.Context, guildID, roleID string, payload map[string]any, opts ...RequestOption) (*Role, error) {
	var r Role
	path := fmt.Sprintf("/guilds/%s/roles/%s", url.PathEscape(guildID), url.PathEscape(roleID))
	if err := c.DoJSON(ctx, http.MethodPatch, path, payload, &r, opts...); err != nil {
		return nil, err
	}
	return &r, nil
}

func (c *Client) DeleteGuildRole(ctx context.Context, guildID, roleID string, opts ...RequestOption) error {
	path := fmt.Sprintf("/guilds/%s/roles/%s", url.PathEscape(guildID), url.PathEscape(roleID))
	return c.DoJSON(ctx, http.MethodDelete, path, nil, nil, opts...)
}

func (c *Client) GetGuildBans(ctx context.Context, guildID string, opts ...RequestOption) ([]map[string]any, error) {
	var out []map[string]any
	if err := c.DoJSON(ctx, http.MethodGet, "/guilds/"+url.PathEscape(guildID)+"/bans", nil, &out, opts...); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) CreateGuildBan(ctx context.Context, guildID, userID string, deleteMessageSeconds int, opts ...RequestOption) error {
	path := fmt.Sprintf("/guilds/%s/bans/%s", url.PathEscape(guildID), url.PathEscape(userID))
	body := map[string]any{"delete_message_seconds": deleteMessageSeconds}
	return c.DoJSON(ctx, http.MethodPut, path, body, nil, opts...)
}

func (c *Client) RemoveGuildBan(ctx context.Context, guildID, userID string, opts ...RequestOption) error {
	path := fmt.Sprintf("/guilds/%s/bans/%s", url.PathEscape(guildID), url.PathEscape(userID))
	return c.DoJSON(ctx, http.MethodDelete, path, nil, nil, opts...)
}

func (c *Client) BulkGuildBan(ctx context.Context, guildID string, params BulkGuildBanParams, opts ...RequestOption) (*BulkGuildBanResponse, error) {
	var out BulkGuildBanResponse
	path := fmt.Sprintf("/guilds/%s/bulk-ban", url.PathEscape(guildID))
	if err := c.DoJSON(ctx, http.MethodPost, path, params, &out, opts...); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GetGuildPruneCount(ctx context.Context, guildID string, days int, includeRoles []string) (*GuildPruneResult, error) {
	opts := []RequestOption{}
	if days > 0 {
		opts = append(opts, WithQuery("days", strconv.Itoa(days)))
	}
	if len(includeRoles) > 0 {
		opts = append(opts, WithQuery("include_roles", strings.Join(includeRoles, ",")))
	}
	var out GuildPruneResult
	if err := c.DoJSON(ctx, http.MethodGet, "/guilds/"+url.PathEscape(guildID)+"/prune", nil, &out, opts...); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) BeginGuildPrune(ctx context.Context, guildID string, params GuildPruneParams, opts ...RequestOption) (*GuildPruneResult, error) {
	var out GuildPruneResult
	if err := c.DoJSON(ctx, http.MethodPost, "/guilds/"+url.PathEscape(guildID)+"/prune", params, &out, opts...); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GetChannel(ctx context.Context, channelID string) (*Channel, error) {
	var ch Channel
	if err := c.DoJSON(ctx, http.MethodGet, "/channels/"+url.PathEscape(channelID), nil, &ch); err != nil {
		return nil, err
	}
	return &ch, nil
}

func (c *Client) ModifyChannel(ctx context.Context, channelID string, payload map[string]any, opts ...RequestOption) (*Channel, error) {
	var ch Channel
	if err := c.DoJSON(ctx, http.MethodPatch, "/channels/"+url.PathEscape(channelID), payload, &ch, opts...); err != nil {
		return nil, err
	}
	return &ch, nil
}

func (c *Client) DeleteChannel(ctx context.Context, channelID string, opts ...RequestOption) (*Channel, error) {
	var ch Channel
	if err := c.DoJSON(ctx, http.MethodDelete, "/channels/"+url.PathEscape(channelID), nil, &ch, opts...); err != nil {
		return nil, err
	}
	return &ch, nil
}

func (c *Client) TriggerTyping(ctx context.Context, channelID string) error {
	return c.DoJSON(ctx, http.MethodPost, "/channels/"+url.PathEscape(channelID)+"/typing", nil, nil)
}

func (c *Client) EditChannelPermissions(ctx context.Context, channelID, overwriteID string, payload map[string]any, opts ...RequestOption) error {
	path := fmt.Sprintf("/channels/%s/permissions/%s", url.PathEscape(channelID), url.PathEscape(overwriteID))
	return c.DoJSON(ctx, http.MethodPut, path, payload, nil, opts...)
}

func (c *Client) DeleteChannelPermission(ctx context.Context, channelID, overwriteID string, opts ...RequestOption) error {
	path := fmt.Sprintf("/channels/%s/permissions/%s", url.PathEscape(channelID), url.PathEscape(overwriteID))
	return c.DoJSON(ctx, http.MethodDelete, path, nil, nil, opts...)
}

func (c *Client) GetChannelMessages(ctx context.Context, channelID string, opts ...RequestOption) ([]Message, error) {
	var out []Message
	if err := c.DoJSON(ctx, http.MethodGet, "/channels/"+url.PathEscape(channelID)+"/messages", nil, &out, opts...); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) GetChannelMessage(ctx context.Context, channelID, messageID string) (*Message, error) {
	var out Message
	path := fmt.Sprintf("/channels/%s/messages/%s", url.PathEscape(channelID), url.PathEscape(messageID))
	if err := c.DoJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CreateMessage(ctx context.Context, channelID string, params MessageCreateParams, opts ...RequestOption) (*Message, error) {
	var out Message
	path := fmt.Sprintf("/channels/%s/messages", url.PathEscape(channelID))
	if err := c.DoJSON(ctx, http.MethodPost, path, params, &out, opts...); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CreateMessageWithFiles(ctx context.Context, channelID string, params MessageCreateParams, files []FileUpload, opts ...RequestOption) (*Message, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)

	payloadBytes, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("marshal payload_json: %w", err)
	}
	jsonHeader := make(textproto.MIMEHeader)
	jsonHeader.Set("Content-Disposition", `form-data; name="payload_json"`)
	jsonHeader.Set("Content-Type", "application/json")
	part, err := mw.CreatePart(jsonHeader)
	if err != nil {
		return nil, err
	}
	if _, err := part.Write(payloadBytes); err != nil {
		return nil, err
	}

	for i, f := range files {
		ct := f.ContentType
		if ct == "" {
			ct = "application/octet-stream"
		}
		fh := make(textproto.MIMEHeader)
		fh.Set("Content-Disposition", fmt.Sprintf(`form-data; name="files[%d]"; filename=%q`, i, f.Name))
		fh.Set("Content-Type", ct)
		fp, err := mw.CreatePart(fh)
		if err != nil {
			return nil, err
		}
		if _, err := fp.Write(f.Data); err != nil {
			return nil, err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}

	path := fmt.Sprintf("/channels/%s/messages", url.PathEscape(channelID))
	data, _, err := c.doBytes(ctx, http.MethodPost, path, mw.FormDataContentType(), buf.Bytes(), opts...)
	if err != nil {
		return nil, err
	}
	var out Message
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) EditMessage(ctx context.Context, channelID, messageID string, params MessageEditParams, opts ...RequestOption) (*Message, error) {
	var out Message
	path := fmt.Sprintf("/channels/%s/messages/%s", url.PathEscape(channelID), url.PathEscape(messageID))
	if err := c.DoJSON(ctx, http.MethodPatch, path, params, &out, opts...); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeleteMessage(ctx context.Context, channelID, messageID string, opts ...RequestOption) error {
	path := fmt.Sprintf("/channels/%s/messages/%s", url.PathEscape(channelID), url.PathEscape(messageID))
	return c.DoJSON(ctx, http.MethodDelete, path, nil, nil, opts...)
}

func (c *Client) BulkDeleteMessages(ctx context.Context, channelID string, messageIDs []string, opts ...RequestOption) error {
	path := fmt.Sprintf("/channels/%s/messages/bulk-delete", url.PathEscape(channelID))
	return c.DoJSON(ctx, http.MethodPost, path, map[string][]string{"messages": messageIDs}, nil, opts...)
}

func (c *Client) CreateReaction(ctx context.Context, channelID, messageID, emoji string) error {
	path := fmt.Sprintf("/channels/%s/messages/%s/reactions/%s/@me", url.PathEscape(channelID), url.PathEscape(messageID), url.PathEscape(emoji))
	return c.DoJSON(ctx, http.MethodPut, path, nil, nil)
}

func (c *Client) DeleteOwnReaction(ctx context.Context, channelID, messageID, emoji string) error {
	path := fmt.Sprintf("/channels/%s/messages/%s/reactions/%s/@me", url.PathEscape(channelID), url.PathEscape(messageID), url.PathEscape(emoji))
	return c.DoJSON(ctx, http.MethodDelete, path, nil, nil)
}

func (c *Client) PinMessage(ctx context.Context, channelID, messageID string, opts ...RequestOption) error {
	path := fmt.Sprintf("/channels/%s/pins/%s", url.PathEscape(channelID), url.PathEscape(messageID))
	return c.DoJSON(ctx, http.MethodPut, path, nil, nil, opts...)
}

func (c *Client) UnpinMessage(ctx context.Context, channelID, messageID string, opts ...RequestOption) error {
	path := fmt.Sprintf("/channels/%s/pins/%s", url.PathEscape(channelID), url.PathEscape(messageID))
	return c.DoJSON(ctx, http.MethodDelete, path, nil, nil, opts...)
}

func (c *Client) CreatePollMessage(ctx context.Context, channelID string, content string, poll PollCreateRequest) (*Message, error) {
	return c.CreateMessage(ctx, channelID, MessageCreateParams{
		Content: content,
		Poll:    &poll,
	})
}

func (c *Client) GetPollAnswerVoters(ctx context.Context, channelID, messageID string, answerID int, opts ...RequestOption) (*PollVotersResponse, error) {
	var out PollVotersResponse
	path := fmt.Sprintf("/channels/%s/polls/%s/answers/%d", url.PathEscape(channelID), url.PathEscape(messageID), answerID)
	if err := c.DoJSON(ctx, http.MethodGet, path, nil, &out, opts...); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ExpirePoll(ctx context.Context, channelID, messageID string) (*Message, error) {
	var out Message
	path := fmt.Sprintf("/channels/%s/polls/%s/expire", url.PathEscape(channelID), url.PathEscape(messageID))
	if err := c.DoJSON(ctx, http.MethodPost, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GetGlobalCommands(ctx context.Context, appID string) ([]ApplicationCommand, error) {
	var out []ApplicationCommand
	if err := c.DoJSON(ctx, http.MethodGet, "/applications/"+url.PathEscape(appID)+"/commands", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) CreateGlobalCommand(ctx context.Context, appID string, cmd ApplicationCommand) (*ApplicationCommand, error) {
	var out ApplicationCommand
	if err := c.DoJSON(ctx, http.MethodPost, "/applications/"+url.PathEscape(appID)+"/commands", cmd, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) BulkOverwriteGlobalCommands(ctx context.Context, appID string, cmds []ApplicationCommand) ([]ApplicationCommand, error) {
	var out []ApplicationCommand
	if err := c.DoJSON(ctx, http.MethodPut, "/applications/"+url.PathEscape(appID)+"/commands", cmds, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) DeleteGlobalCommand(ctx context.Context, appID, commandID string) error {
	path := fmt.Sprintf("/applications/%s/commands/%s", url.PathEscape(appID), url.PathEscape(commandID))
	return c.DoJSON(ctx, http.MethodDelete, path, nil, nil)
}

func (c *Client) GetGuildCommands(ctx context.Context, appID, guildID string) ([]ApplicationCommand, error) {
	var out []ApplicationCommand
	path := fmt.Sprintf("/applications/%s/guilds/%s/commands", url.PathEscape(appID), url.PathEscape(guildID))
	if err := c.DoJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) CreateGuildCommand(ctx context.Context, appID, guildID string, cmd ApplicationCommand) (*ApplicationCommand, error) {
	var out ApplicationCommand
	path := fmt.Sprintf("/applications/%s/guilds/%s/commands", url.PathEscape(appID), url.PathEscape(guildID))
	if err := c.DoJSON(ctx, http.MethodPost, path, cmd, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) BulkOverwriteGuildCommands(ctx context.Context, appID, guildID string, cmds []ApplicationCommand) ([]ApplicationCommand, error) {
	var out []ApplicationCommand
	path := fmt.Sprintf("/applications/%s/guilds/%s/commands", url.PathEscape(appID), url.PathEscape(guildID))
	if err := c.DoJSON(ctx, http.MethodPut, path, cmds, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) GetGuildCommandPermissions(ctx context.Context, appID, guildID string) ([]GuildApplicationCommandPermissions, error) {
	var out []GuildApplicationCommandPermissions
	path := fmt.Sprintf("/applications/%s/guilds/%s/commands/permissions", url.PathEscape(appID), url.PathEscape(guildID))
	if err := c.DoJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) GetCommandPermissions(ctx context.Context, appID, guildID, commandID string) (*GuildApplicationCommandPermissions, error) {
	var out GuildApplicationCommandPermissions
	path := fmt.Sprintf("/applications/%s/guilds/%s/commands/%s/permissions", url.PathEscape(appID), url.PathEscape(guildID), url.PathEscape(commandID))
	if err := c.DoJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) EditCommandPermissions(ctx context.Context, appID, guildID, commandID string, perms []ApplicationCommandPermission, opts ...RequestOption) (*GuildApplicationCommandPermissions, error) {
	var out GuildApplicationCommandPermissions
	path := fmt.Sprintf("/applications/%s/guilds/%s/commands/%s/permissions", url.PathEscape(appID), url.PathEscape(guildID), url.PathEscape(commandID))
	body := map[string]any{"permissions": perms}
	if err := c.DoJSON(ctx, http.MethodPut, path, body, &out, opts...); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GetGuildMember(ctx context.Context, guildID, userID string) (*Member, error) {
	var out Member
	path := fmt.Sprintf("/guilds/%s/members/%s", url.PathEscape(guildID), url.PathEscape(userID))
	if err := c.DoJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ListGuildMembers(ctx context.Context, guildID string, limit int, after string) ([]Member, error) {
	opts := []RequestOption{}
	if limit > 0 {
		opts = append(opts, WithQuery("limit", strconv.Itoa(limit)))
	}
	if after != "" {
		opts = append(opts, WithQuery("after", after))
	}
	var out []Member
	if err := c.DoJSON(ctx, http.MethodGet, "/guilds/"+url.PathEscape(guildID)+"/members", nil, &out, opts...); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) AddGuildMember(ctx context.Context, guildID, userID string, params AddGuildMemberParams) (*Member, error) {
	var out Member
	path := fmt.Sprintf("/guilds/%s/members/%s", url.PathEscape(guildID), url.PathEscape(userID))
	if err := c.DoJSON(ctx, http.MethodPut, path, params, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ModifyGuildMember(ctx context.Context, guildID, userID string, params ModifyGuildMemberParams, opts ...RequestOption) (*Member, error) {
	var out Member
	path := fmt.Sprintf("/guilds/%s/members/%s", url.PathEscape(guildID), url.PathEscape(userID))
	if err := c.DoJSON(ctx, http.MethodPatch, path, params, &out, opts...); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) AddGuildMemberRole(ctx context.Context, guildID, userID, roleID string, opts ...RequestOption) error {
	path := fmt.Sprintf("/guilds/%s/members/%s/roles/%s", url.PathEscape(guildID), url.PathEscape(userID), url.PathEscape(roleID))
	return c.DoJSON(ctx, http.MethodPut, path, nil, nil, opts...)
}

func (c *Client) RemoveGuildMemberRole(ctx context.Context, guildID, userID, roleID string, opts ...RequestOption) error {
	path := fmt.Sprintf("/guilds/%s/members/%s/roles/%s", url.PathEscape(guildID), url.PathEscape(userID), url.PathEscape(roleID))
	return c.DoJSON(ctx, http.MethodDelete, path, nil, nil, opts...)
}

func (c *Client) RemoveGuildMember(ctx context.Context, guildID, userID string, opts ...RequestOption) error {
	path := fmt.Sprintf("/guilds/%s/members/%s", url.PathEscape(guildID), url.PathEscape(userID))
	return c.DoJSON(ctx, http.MethodDelete, path, nil, nil, opts...)
}

func (c *Client) ListDefaultSoundboardSounds(ctx context.Context) ([]SoundboardSound, error) {
	var out []SoundboardSound
	if err := c.DoJSON(ctx, http.MethodGet, "/soundboard-default-sounds", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) ListGuildSoundboardSounds(ctx context.Context, guildID string) ([]SoundboardSound, error) {
	var resp struct {
		Items []SoundboardSound `json:"items"`
	}
	if err := c.DoJSON(ctx, http.MethodGet, "/guilds/"+url.PathEscape(guildID)+"/soundboard-sounds", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Items, nil
}

func (c *Client) GetGuildSoundboardSound(ctx context.Context, guildID, soundID string) (*SoundboardSound, error) {
	var out SoundboardSound
	path := fmt.Sprintf("/guilds/%s/soundboard-sounds/%s", url.PathEscape(guildID), url.PathEscape(soundID))
	if err := c.DoJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CreateGuildSoundboardSound(ctx context.Context, guildID string, params CreateSoundboardSoundParams, opts ...RequestOption) (*SoundboardSound, error) {
	var out SoundboardSound
	path := fmt.Sprintf("/guilds/%s/soundboard-sounds", url.PathEscape(guildID))
	if err := c.DoJSON(ctx, http.MethodPost, path, params, &out, opts...); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ModifyGuildSoundboardSound(ctx context.Context, guildID, soundID string, params ModifySoundboardSoundParams, opts ...RequestOption) (*SoundboardSound, error) {
	var out SoundboardSound
	path := fmt.Sprintf("/guilds/%s/soundboard-sounds/%s", url.PathEscape(guildID), url.PathEscape(soundID))
	if err := c.DoJSON(ctx, http.MethodPatch, path, params, &out, opts...); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeleteGuildSoundboardSound(ctx context.Context, guildID, soundID string, opts ...RequestOption) error {
	path := fmt.Sprintf("/guilds/%s/soundboard-sounds/%s", url.PathEscape(guildID), url.PathEscape(soundID))
	return c.DoJSON(ctx, http.MethodDelete, path, nil, nil, opts...)
}

func (c *Client) SendSoundboardSound(ctx context.Context, channelID string, params SendSoundboardSoundParams) error {
	path := fmt.Sprintf("/channels/%s/send-soundboard-sound", url.PathEscape(channelID))
	return c.DoJSON(ctx, http.MethodPost, path, params, nil)
}

func (c *Client) ListAutoModRules(ctx context.Context, guildID string) ([]AutoModRule, error) {
	var out []AutoModRule
	if err := c.DoJSON(ctx, http.MethodGet, "/guilds/"+url.PathEscape(guildID)+"/auto-moderation/rules", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) GetAutoModRule(ctx context.Context, guildID, ruleID string) (*AutoModRule, error) {
	var out AutoModRule
	path := fmt.Sprintf("/guilds/%s/auto-moderation/rules/%s", url.PathEscape(guildID), url.PathEscape(ruleID))
	if err := c.DoJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CreateAutoModRule(ctx context.Context, guildID string, rule AutoModRule, opts ...RequestOption) (*AutoModRule, error) {
	var out AutoModRule
	path := fmt.Sprintf("/guilds/%s/auto-moderation/rules", url.PathEscape(guildID))
	if err := c.DoJSON(ctx, http.MethodPost, path, rule, &out, opts...); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ModifyAutoModRule(ctx context.Context, guildID, ruleID string, payload map[string]any, opts ...RequestOption) (*AutoModRule, error) {
	var out AutoModRule
	path := fmt.Sprintf("/guilds/%s/auto-moderation/rules/%s", url.PathEscape(guildID), url.PathEscape(ruleID))
	if err := c.DoJSON(ctx, http.MethodPatch, path, payload, &out, opts...); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeleteAutoModRule(ctx context.Context, guildID, ruleID string, opts ...RequestOption) error {
	path := fmt.Sprintf("/guilds/%s/auto-moderation/rules/%s", url.PathEscape(guildID), url.PathEscape(ruleID))
	return c.DoJSON(ctx, http.MethodDelete, path, nil, nil, opts...)
}

func (c *Client) GetGuildAuditLog(ctx context.Context, guildID string, opts ...RequestOption) (*AuditLog, error) {
	var out AuditLog
	if err := c.DoJSON(ctx, http.MethodGet, "/guilds/"+url.PathEscape(guildID)+"/audit-logs", nil, &out, opts...); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CreateStageInstance(ctx context.Context, params CreateStageInstanceParams, opts ...RequestOption) (*StageInstance, error) {
	var out StageInstance
	if err := c.DoJSON(ctx, http.MethodPost, "/stage-instances", params, &out, opts...); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GetStageInstance(ctx context.Context, channelID string) (*StageInstance, error) {
	var out StageInstance
	if err := c.DoJSON(ctx, http.MethodGet, "/stage-instances/"+url.PathEscape(channelID), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ModifyStageInstance(ctx context.Context, channelID string, params ModifyStageInstanceParams, opts ...RequestOption) (*StageInstance, error) {
	var out StageInstance
	if err := c.DoJSON(ctx, http.MethodPatch, "/stage-instances/"+url.PathEscape(channelID), params, &out, opts...); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeleteStageInstance(ctx context.Context, channelID string, opts ...RequestOption) error {
	return c.DoJSON(ctx, http.MethodDelete, "/stage-instances/"+url.PathEscape(channelID), nil, nil, opts...)
}

func (c *Client) CreateWebhook(ctx context.Context, channelID string, params CreateWebhookParams, opts ...RequestOption) (*Webhook, error) {
	var out Webhook
	if err := c.DoJSON(ctx, http.MethodPost, "/channels/"+url.PathEscape(channelID)+"/webhooks", params, &out, opts...); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GetChannelWebhooks(ctx context.Context, channelID string) ([]Webhook, error) {
	var out []Webhook
	if err := c.DoJSON(ctx, http.MethodGet, "/channels/"+url.PathEscape(channelID)+"/webhooks", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) GetGuildWebhooks(ctx context.Context, guildID string) ([]Webhook, error) {
	var out []Webhook
	if err := c.DoJSON(ctx, http.MethodGet, "/guilds/"+url.PathEscape(guildID)+"/webhooks", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) GetWebhook(ctx context.Context, webhookID string) (*Webhook, error) {
	var out Webhook
	if err := c.DoJSON(ctx, http.MethodGet, "/webhooks/"+url.PathEscape(webhookID), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ModifyWebhook(ctx context.Context, webhookID string, params ModifyWebhookParams, opts ...RequestOption) (*Webhook, error) {
	var out Webhook
	if err := c.DoJSON(ctx, http.MethodPatch, "/webhooks/"+url.PathEscape(webhookID), params, &out, opts...); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeleteWebhook(ctx context.Context, webhookID string, opts ...RequestOption) error {
	return c.DoJSON(ctx, http.MethodDelete, "/webhooks/"+url.PathEscape(webhookID), nil, nil, opts...)
}

func (c *Client) ExecuteWebhook(ctx context.Context, webhookID, webhookToken string, params ExecuteWebhookParams, wait bool, opts ...RequestOption) (*Message, error) {
	if wait {
		opts = append(opts, WithQuery("wait", "true"))
	}
	path := fmt.Sprintf("/webhooks/%s/%s", url.PathEscape(webhookID), url.PathEscape(webhookToken))
	if wait {
		var out Message
		if err := c.DoJSON(ctx, http.MethodPost, path, params, &out, opts...); err != nil {
			return nil, err
		}
		return &out, nil
	}
	if err := c.DoJSON(ctx, http.MethodPost, path, params, nil, opts...); err != nil {
		return nil, err
	}
	return nil, nil
}

func (c *Client) GetApplicationRoleConnectionMetadata(ctx context.Context, appID string) ([]RoleConnectionMetadata, error) {
	var out []RoleConnectionMetadata
	path := fmt.Sprintf("/applications/%s/role-connections/metadata", url.PathEscape(appID))
	if err := c.DoJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) UpdateApplicationRoleConnectionMetadata(ctx context.Context, appID string, records []RoleConnectionMetadata) ([]RoleConnectionMetadata, error) {
	var out []RoleConnectionMetadata
	path := fmt.Sprintf("/applications/%s/role-connections/metadata", url.PathEscape(appID))
	if err := c.DoJSON(ctx, http.MethodPut, path, records, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) ListEntitlements(ctx context.Context, appID string, opts ...RequestOption) ([]Entitlement, error) {
	var out []Entitlement
	path := fmt.Sprintf("/applications/%s/entitlements", url.PathEscape(appID))
	if err := c.DoJSON(ctx, http.MethodGet, path, nil, &out, opts...); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) CreateTestEntitlement(ctx context.Context, appID string, params CreateTestEntitlementParams) (*Entitlement, error) {
	var out Entitlement
	path := fmt.Sprintf("/applications/%s/entitlements", url.PathEscape(appID))
	if err := c.DoJSON(ctx, http.MethodPost, path, params, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeleteTestEntitlement(ctx context.Context, appID, entitlementID string) error {
	path := fmt.Sprintf("/applications/%s/entitlements/%s", url.PathEscape(appID), url.PathEscape(entitlementID))
	return c.DoJSON(ctx, http.MethodDelete, path, nil, nil)
}

func (c *Client) ConsumeEntitlement(ctx context.Context, appID, entitlementID string) error {
	path := fmt.Sprintf("/applications/%s/entitlements/%s/consume", url.PathEscape(appID), url.PathEscape(entitlementID))
	return c.DoJSON(ctx, http.MethodPost, path, nil, nil)
}

func (c *Client) CreateInteractionResponse(ctx context.Context, interactionID, interactionToken string, payload map[string]any) error {
	path := fmt.Sprintf("/interactions/%s/%s/callback", url.PathEscape(interactionID), url.PathEscape(interactionToken))
	return c.DoJSON(ctx, http.MethodPost, path, payload, nil)
}

func (c *Client) GetGateway(ctx context.Context) (*GatewayInfo, error) {
	var out GatewayInfo
	if err := c.DoJSON(ctx, http.MethodGet, "/gateway", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GetGatewayBot(ctx context.Context) (*GatewayInfo, error) {
	var out GatewayInfo
	if err := c.DoJSON(ctx, http.MethodGet, "/gateway/bot", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
