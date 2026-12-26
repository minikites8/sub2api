// Package migrationproto 定义 apinode → CoveOne 自助迁移的共享协议 v1。
//
// 本包在两个仓库中必须保持字节一致，因此只依赖标准库；修改协议时需同步更新
// testdata/v1.json 并复制到另一仓库。
package migrationproto

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	ProtocolVersion      = 1
	MinSharedSecretBytes = 32
	DefaultIntentTTL     = 15 * time.Minute
	MaxRequestClockSkew  = 5 * time.Minute

	HeaderTimestamp = "X-Migration-Timestamp"
	HeaderSignature = "X-Migration-Signature"
)

// 错误响应中的 reason。
const (
	ReasonBadSignature     = "MIGRATION_BAD_SIGNATURE"
	ReasonExportNotFound   = "MIGRATION_EXPORT_NOT_FOUND"
	ReasonSettling         = "MIGRATION_SETTLING"
	ReasonAlreadyCompleted = "MIGRATION_ALREADY_COMPLETED"
	ReasonNotClaimed       = "MIGRATION_NOT_CLAIMED"
	ReasonUserMigrated     = "USER_MIGRATED"
)

// API Key 的跳过原因。
const (
	SkipNoGroup             = "no_group"
	SkipGroupUnmapped       = "group_unmapped"
	SkipPlatformUnsupported = "platform_unsupported"
	SkipPlatformMismatch    = "platform_mismatch"
	SkipHasLimits           = "has_limits"
	SkipInactive            = "inactive"
	SkipExpired             = "expired"
	SkipInvalidFormat       = "invalid_format"
	SkipKeyConflict         = "key_conflict"
	SkipGroupUnavailable    = "group_unavailable"
)

var (
	ErrSecretTooShort   = fmt.Errorf("migration shared secret must be at least %d bytes", MinSharedSecretBytes)
	ErrBadSignature     = errors.New("migration signature is invalid")
	ErrInvalidIntent    = errors.New("migration intent is invalid")
	ErrIntentExpired    = errors.New("migration intent has expired")
	ErrInvalidTimestamp = errors.New("migration request timestamp is invalid or outside the allowed clock skew")
	ErrInvalidAmount    = errors.New("migration amount is invalid")
	ErrInvalidGroupMap  = errors.New("migration group map is invalid")
	ErrInvalidURL       = errors.New("migration URL is invalid")
)

const (
	intentPrefix   = "migration-v1:intent\n"
	callbackPrefix = "migration-v1:callback\n"
	requestPrefix  = "migration-v1:request\n"

	exportIDPrefix = "mig_"
	randomIDBytes  = 16

	usdDecimals        = 8
	microcreditsPerUSD = 100_000_000

	keyHintEdge   = 4
	keyHintMinLen = 16
)

// IntentPayload 是 CoveOne 签发、由浏览器带到 apinode 的迁移意图。
type IntentPayload struct {
	V             int    `json:"v"`
	CoveOneUserID int64  `json:"coveone_user_id"`
	CoveOneEmail  string `json:"coveone_email"`
	Nonce         string `json:"nonce"`
	IssuedAt      int64  `json:"iat"`
	ExpiresAt     int64  `json:"exp"`
	// Groups 为 apinode 分组 ID → CoveOne 目标分组平台。
	Groups          map[string]string `json:"groups"`
	DefaultPlatform string            `json:"default_platform"`
}

type ClaimRequest struct {
	Nonce         string `json:"nonce"`
	CoveOneUserID int64  `json:"coveone_user_id"`
}

// ClaimKey 含明文 API Key，禁止写入日志。
type ClaimKey struct {
	SourceKeyID   int64      `json:"source_key_id"`
	Key           string     `json:"key"`
	Name          string     `json:"name"`
	SourceGroupID int64      `json:"source_group_id"`
	Platform      string     `json:"platform"`
	ExpiresAt     *time.Time `json:"expires_at"`
	IPWhitelist   []string   `json:"ip_whitelist"`
	IPBlacklist   []string   `json:"ip_blacklist"`
	LimitsCleared bool       `json:"limits_cleared"`
}

type SkippedKey struct {
	SourceKeyID int64  `json:"source_key_id"`
	Name        string `json:"name"`
	KeyHint     string `json:"key_hint"`
	Reason      string `json:"reason"`
}

// ClaimResponse 的金额为固定 8 位小数的 USD 字符串，用 ParseUSDToMicrocredits 解析。
type ClaimResponse struct {
	V             int          `json:"v"`
	ExportID      string       `json:"export_id"`
	Nonce         string       `json:"nonce"`
	CoveOneUserID int64        `json:"coveone_user_id"`
	ApinodeUserID int64        `json:"apinode_user_id"`
	ApinodeEmail  string       `json:"apinode_email"`
	PaidUSD       string       `json:"paid_usd"`
	GiftUSD       string       `json:"gift_usd"`
	IsPaidUser    bool         `json:"is_paid_user,omitempty"`
	ClaimedAt     time.Time    `json:"claimed_at"`
	Keys          []ClaimKey   `json:"keys"`
	SkippedKeys   []SkippedKey `json:"skipped_keys"`
}

type AckRequest struct {
	ExportID      string `json:"export_id"`
	CoveOneUserID int64  `json:"coveone_user_id"`
	Status        string `json:"status"`
	ImportedKeys  int    `json:"imported_keys"`
	SkippedKeys   int    `json:"skipped_keys"`
}

type AckResponse struct {
	ExportID string `json:"export_id"`
	Status   string `json:"status"`
}

// GroupMapConfig 为 apinode 分组 ID → CoveOne 分组 ID；DefaultGroupID 为 0 表示无默认分组。
type GroupMapConfig struct {
	Groups         map[int64]int64 `json:"groups"`
	DefaultGroupID int64           `json:"default_group_id"`
}

// SignIntent 返回 base64url_nopad(JSON) + "." + 签名。
func SignIntent(secret string, payload IntentPayload) (string, error) {
	if len(secret) < MinSharedSecretBytes {
		return "", ErrSecretTooShort
	}
	if err := validateIntent(payload); err != nil {
		return "", err
	}
	if payload.Groups == nil {
		payload.Groups = map[string]string{}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal migration intent: %w", err)
	}
	encoded := base64.RawURLEncoding.EncodeToString(raw)
	return encoded + "." + sign(secret, intentPrefix+encoded), nil
}

// VerifyIntent 先验签再解析，返回的 payload 仅在 err 为 nil 时可信。
func VerifyIntent(secret string, token string, now time.Time) (IntentPayload, error) {
	if len(secret) < MinSharedSecretBytes {
		return IntentPayload{}, ErrSecretTooShort
	}
	encoded, sig, ok := strings.Cut(token, ".")
	if !ok || encoded == "" {
		return IntentPayload{}, ErrInvalidIntent
	}
	if !signatureEqual(sign(secret, intentPrefix+encoded), sig) {
		return IntentPayload{}, ErrBadSignature
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return IntentPayload{}, fmt.Errorf("%w: malformed encoding", ErrInvalidIntent)
	}
	var payload IntentPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return IntentPayload{}, fmt.Errorf("%w: malformed payload", ErrInvalidIntent)
	}
	if err := validateIntent(payload); err != nil {
		return IntentPayload{}, err
	}
	if payload.IssuedAt > now.Add(MaxRequestClockSkew).Unix() {
		return IntentPayload{}, fmt.Errorf("%w: issued in the future", ErrInvalidIntent)
	}
	if now.Unix() >= payload.ExpiresAt {
		return IntentPayload{}, ErrIntentExpired
	}
	return payload, nil
}

func validateIntent(payload IntentPayload) error {
	switch {
	case payload.V != ProtocolVersion:
		return fmt.Errorf("%w: unsupported version %d", ErrInvalidIntent, payload.V)
	case payload.CoveOneUserID <= 0:
		return fmt.Errorf("%w: coveone_user_id must be positive", ErrInvalidIntent)
	case payload.CoveOneEmail == "":
		return fmt.Errorf("%w: coveone_email is required", ErrInvalidIntent)
	case !isRandomID(payload.Nonce):
		return fmt.Errorf("%w: malformed nonce", ErrInvalidIntent)
	case payload.IssuedAt <= 0 || payload.ExpiresAt <= payload.IssuedAt:
		return fmt.Errorf("%w: malformed validity window", ErrInvalidIntent)
	}
	return nil
}

// SignCallback 对回跳参数签名。
func SignCallback(secret, exportID, nonce string, coveoneUserID int64) string {
	return sign(secret, callbackPrefix+exportID+"\n"+nonce+"\n"+strconv.FormatInt(coveoneUserID, 10))
}

// VerifyCallback 对过短的密钥和格式非法的 ID 一律返回 false。
func VerifyCallback(secret, exportID, nonce string, coveoneUserID int64, sig string) bool {
	if len(secret) < MinSharedSecretBytes || coveoneUserID <= 0 {
		return false
	}
	hexID, ok := strings.CutPrefix(exportID, exportIDPrefix)
	if !ok || !isRandomID(hexID) || !isRandomID(nonce) {
		return false
	}
	return signatureEqual(SignCallback(secret, exportID, nonce, coveoneUserID), sig)
}

// SignS2SRequest 对服务间请求签名，rawBody 必须是实际发送的原始字节。
func SignS2SRequest(secret, method, path string, unixTS int64, rawBody []byte) string {
	bodyHash := sha256.Sum256(rawBody)
	return sign(secret, requestPrefix+method+"\n"+path+"\n"+strconv.FormatInt(unixTS, 10)+"\n"+hex.EncodeToString(bodyHash[:]))
}

// VerifyS2SRequest 校验时间偏差与签名，rawBody 必须是解析前收到的原始字节。
func VerifyS2SRequest(secret, method, path, tsHeader, sigHeader string, rawBody []byte, now time.Time) error {
	if len(secret) < MinSharedSecretBytes {
		return ErrSecretTooShort
	}
	ts, err := strconv.ParseInt(tsHeader, 10, 64)
	if err != nil || strconv.FormatInt(ts, 10) != tsHeader {
		return ErrInvalidTimestamp
	}
	if ts < now.Add(-MaxRequestClockSkew).Unix() || ts > now.Add(MaxRequestClockSkew).Unix() {
		return ErrInvalidTimestamp
	}
	if !signatureEqual(SignS2SRequest(secret, method, path, ts, rawBody), sigHeader) {
		return ErrBadSignature
	}
	return nil
}

func sign(secret, message string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(message))
	return hex.EncodeToString(mac.Sum(nil))
}

func signatureEqual(expected, actual string) bool {
	return hmac.Equal([]byte(expected), []byte(actual))
}

// ParseUSDToMicrocredits 精确解析协议金额（1 USD = 1e8 microcredits），全程不经过浮点。
// 只接受规范格式：无符号、无多余前导零、恰好 8 位小数，如 "12.34567890"。
func ParseUSDToMicrocredits(usd string) (int64, error) {
	whole, frac, ok := strings.Cut(usd, ".")
	if !ok || len(frac) != usdDecimals || !isDigits(whole) || !isDigits(frac) {
		return 0, fmt.Errorf("%w: expected a non-negative decimal with exactly %d fraction digits", ErrInvalidAmount, usdDecimals)
	}
	if len(whole) > 1 && whole[0] == '0' {
		return 0, fmt.Errorf("%w: unexpected leading zero", ErrInvalidAmount)
	}
	micro, err := strconv.ParseInt(whole+frac, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: out of range", ErrInvalidAmount)
	}
	return micro, nil
}

// FormatMicrocreditsToUSD 输出固定 8 位小数的 USD 字符串。
func FormatMicrocreditsToUSD(micro int64) string {
	prefix, abs := "", uint64(micro)
	if micro < 0 {
		// 无符号取负，避免 math.MinInt64 溢出。
		prefix, abs = "-", -abs
	}
	return fmt.Sprintf("%s%d.%0*d", prefix, abs/microcreditsPerUSD, usdDecimals, abs%microcreditsPerUSD)
}

// MaskAPIKeyHint 保留首尾各 4 个字符；过短的 Key 完全隐藏，避免泄露大部分内容。
func MaskAPIKeyHint(rawKey string) string {
	runes := []rune(rawKey)
	if len(runes) < keyHintMinLen {
		return "…"
	}
	return string(runes[:keyHintEdge]) + "…" + string(runes[len(runes)-keyHintEdge:])
}

// GenerateNonce 返回 32 位小写十六进制随机串。
func GenerateNonce() (string, error) {
	buf := make([]byte, randomIDBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate migration random id: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// GenerateExportID 返回 "mig_" 加 32 位小写十六进制随机串。
func GenerateExportID() (string, error) {
	id, err := GenerateNonce()
	if err != nil {
		return "", err
	}
	return exportIDPrefix + id, nil
}

// ParseGroupMapJSON 解析分组映射配置，拒绝未知字段、多余内容和非法 ID。
func ParseGroupMapJSON(raw string) (GroupMapConfig, error) {
	var cfg GroupMapConfig
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cfg); err != nil {
		return GroupMapConfig{}, fmt.Errorf("%w: %v", ErrInvalidGroupMap, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return GroupMapConfig{}, fmt.Errorf("%w: unexpected trailing data", ErrInvalidGroupMap)
	}
	if cfg.Groups == nil && cfg.DefaultGroupID == 0 {
		return GroupMapConfig{}, fmt.Errorf("%w: groups or default_group_id is required", ErrInvalidGroupMap)
	}
	if cfg.DefaultGroupID < 0 {
		return GroupMapConfig{}, fmt.Errorf("%w: default_group_id must not be negative", ErrInvalidGroupMap)
	}
	for source, target := range cfg.Groups {
		if source <= 0 || target <= 0 {
			return GroupMapConfig{}, fmt.Errorf("%w: group ids must be positive (%d -> %d)", ErrInvalidGroupMap, source, target)
		}
	}
	if cfg.Groups == nil {
		cfg.Groups = map[int64]int64{}
	}
	return cfg, nil
}

// ValidateMigrationURL 要求绝对 HTTPS URL，仅本机地址允许 HTTP。
func ValidateMigrationURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		// 不回显原始 URL，其中可能带有凭据。
		return fmt.Errorf("%w: malformed", ErrInvalidURL)
	}
	host := parsed.Hostname()
	if host == "" {
		return fmt.Errorf("%w: absolute URL with host is required", ErrInvalidURL)
	}
	if parsed.User != nil || parsed.Fragment != "" {
		return fmt.Errorf("%w: credentials and fragments are not allowed", ErrInvalidURL)
	}
	switch parsed.Scheme {
	case "https":
		return nil
	case "http":
		if strings.EqualFold(host, "localhost") || host == "127.0.0.1" || host == "::1" {
			return nil
		}
	}
	return fmt.Errorf("%w: https is required", ErrInvalidURL)
}

func isDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

func isRandomID(s string) bool {
	if len(s) != randomIDBytes*2 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if (s[i] < '0' || s[i] > '9') && (s[i] < 'a' || s[i] > 'f') {
			return false
		}
	}
	return true
}
