package veiled

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const (
	Version = "0.2.0"

	DefaultAPIBase = "https://api.veiled.lol/api/v10"

	DefaultCDNBase = "https://cdn.veiled.lol"

	DefaultGatewayURL = "wss://gateway.veiled.lol/?v=10&encoding=json&compress=zlib-stream"

	UserAgent = "VeiledBot (https://github.com/veiled-official/veiled.go, " + Version + ")"
)

type APIError struct {
	StatusCode int             `json:"-"`
	Code       int             `json:"code"`
	Message    string          `json:"message"`
	Errors     json.RawMessage `json:"errors,omitempty"`
	RawBody    []byte          `json:"-"`
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("veiled api error %d (code %d): %s", e.StatusCode, e.Code, e.Message)
	}
	return fmt.Sprintf("veiled api error %d: %s", e.StatusCode, string(e.RawBody))
}

type RequestOption func(*requestConfig)

type requestConfig struct {
	headers http.Header
	query   url.Values
}

func WithAuditLogReason(reason string) RequestOption {
	return func(cfg *requestConfig) {
		if reason == "" {
			return
		}
		if cfg.headers == nil {
			cfg.headers = make(http.Header)
		}
		cfg.headers.Set("X-Audit-Log-Reason", url.PathEscape(reason))
	}
}

func WithHeader(key, value string) RequestOption {
	return func(cfg *requestConfig) {
		if cfg.headers == nil {
			cfg.headers = make(http.Header)
		}
		cfg.headers.Set(key, value)
	}
}

func WithQuery(key, value string) RequestOption {
	return func(cfg *requestConfig) {
		if cfg.query == nil {
			cfg.query = make(url.Values)
		}
		cfg.query.Set(key, value)
	}
}

func EncodeDataURI(mimeType string, data []byte) string {
	return "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(data)
}

func ValidateSnowflake(id string) error {
	if id == "" || len(id) > 20 {
		return fmt.Errorf("invalid snowflake %q: must be a 1-20 digit uint64", id)
	}
	if _, err := strconv.ParseUint(id, 10, 64); err != nil {
		return fmt.Errorf("invalid snowflake %q: %w", id, err)
	}
	return nil
}

type Session struct {
	*Client
}

func New(token string) *Session {
	return &Session{Client: NewClient(token)}
}

func (s *Session) RouteURL(path string) string {
	return s.Client.RouteURL(path)
}

func (s *Session) Request(ctx context.Context, method, path string, body any) ([]byte, int, error) {
	return s.Client.DoRaw(ctx, method, path, body)
}

func normalizeBotToken(token string) string {
	token = strings.TrimSpace(token)
	if token == "" {
		return ""
	}
	if strings.HasPrefix(token, "Bot ") || strings.HasPrefix(token, "Bearer ") {
		return token
	}
	return "Bot " + token
}
