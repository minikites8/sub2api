//go:build unit

package migrationproto

import (
	"encoding/json"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type goldenVectors struct {
	Secret string `json:"secret"`
	Intent struct {
		Payload IntentPayload `json:"payload"`
		Token   string        `json:"token"`
	} `json:"intent"`
	Callback struct {
		ExportID      string `json:"export_id"`
		Nonce         string `json:"nonce"`
		CoveOneUserID int64  `json:"coveone_user_id"`
		Signature     string `json:"signature"`
	} `json:"callback"`
	Requests []struct {
		Method    string `json:"method"`
		Path      string `json:"path"`
		Timestamp int64  `json:"timestamp"`
		Body      string `json:"body"`
		Signature string `json:"signature"`
	} `json:"requests"`
	ClaimResponse json.RawMessage `json:"claim_response"`
	AckResponse   json.RawMessage `json:"ack_response"`
	Amounts       []struct {
		USD          string `json:"usd"`
		Microcredits int64  `json:"microcredits"`
	} `json:"amounts"`
}

func loadGolden(t *testing.T) goldenVectors {
	t.Helper()
	raw, err := os.ReadFile("testdata/v1.json")
	require.NoError(t, err)
	var golden goldenVectors
	require.NoError(t, json.Unmarshal(raw, &golden))
	return golden
}

func TestIntentGolden(t *testing.T) {
	golden := loadGolden(t)
	token, err := SignIntent(golden.Secret, golden.Intent.Payload)
	require.NoError(t, err)
	require.Equal(t, golden.Intent.Token, token)

	payload, err := VerifyIntent(golden.Secret, golden.Intent.Token, time.Unix(golden.Intent.Payload.IssuedAt, 0))
	require.NoError(t, err)
	require.Equal(t, golden.Intent.Payload, payload)
}

func TestVerifyIntentRejects(t *testing.T) {
	golden := loadGolden(t)
	token := golden.Intent.Token
	issued := time.Unix(golden.Intent.Payload.IssuedAt, 0)
	expires := time.Unix(golden.Intent.Payload.ExpiresAt, 0)
	encoded, sig, _ := strings.Cut(token, ".")
	signed := func(body string) string { return body + "." + sign(golden.Secret, intentPrefix+body) }

	tests := []struct {
		name   string
		secret string
		token  string
		now    time.Time
		want   error
	}{
		{"密钥过短", "short", token, issued, ErrSecretTooShort},
		{"密钥不符", strings.Repeat("x", MinSharedSecretBytes), token, issued, ErrBadSignature},
		{"payload 被篡改", golden.Secret, "A" + encoded[1:] + "." + sig, issued, ErrBadSignature},
		{"签名被截断", golden.Secret, token[:len(token)-1], issued, ErrBadSignature},
		{"大写签名", golden.Secret, encoded + "." + strings.ToUpper(sig), issued, ErrBadSignature},
		{"缺少签名", golden.Secret, encoded, issued, ErrInvalidIntent},
		{"空 token", golden.Secret, "", issued, ErrInvalidIntent},
		{"签名正确但编码非法", golden.Secret, signed("!!!"), issued, ErrInvalidIntent},
		{"签名正确但版本缺失", golden.Secret, signed("e30"), issued, ErrInvalidIntent},
		{"恰好到期", golden.Secret, token, expires, ErrIntentExpired},
		{"签发时间超前", golden.Secret, token, issued.Add(-MaxRequestClockSkew - time.Second), ErrInvalidIntent},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			payload, err := VerifyIntent(tt.secret, tt.token, tt.now)
			require.ErrorIs(t, err, tt.want)
			require.Empty(t, payload)
		})
	}

	_, err := VerifyIntent(golden.Secret, token, expires.Add(-time.Second))
	require.NoError(t, err)
}

func TestSignIntentRejects(t *testing.T) {
	golden := loadGolden(t)
	_, err := SignIntent("short", golden.Intent.Payload)
	require.ErrorIs(t, err, ErrSecretTooShort)

	for name, mutate := range map[string]func(*IntentPayload){
		"版本":    func(p *IntentPayload) { p.V = 2 },
		"用户 ID": func(p *IntentPayload) { p.CoveOneUserID = 0 },
		"邮箱":    func(p *IntentPayload) { p.CoveOneEmail = "" },
		"nonce": func(p *IntentPayload) { p.Nonce = strings.ToUpper(p.Nonce) },
		"有效期":   func(p *IntentPayload) { p.ExpiresAt = p.IssuedAt },
	} {
		t.Run(name, func(t *testing.T) {
			payload := golden.Intent.Payload
			mutate(&payload)
			_, err := SignIntent(golden.Secret, payload)
			require.ErrorIs(t, err, ErrInvalidIntent)
		})
	}
}

func TestCallback(t *testing.T) {
	golden := loadGolden(t)
	cb := golden.Callback
	require.Equal(t, cb.Signature, SignCallback(golden.Secret, cb.ExportID, cb.Nonce, cb.CoveOneUserID))
	require.True(t, VerifyCallback(golden.Secret, cb.ExportID, cb.Nonce, cb.CoveOneUserID, cb.Signature))

	otherID := strings.Repeat("f", 32)
	require.False(t, VerifyCallback(golden.Secret, "mig_"+otherID, cb.Nonce, cb.CoveOneUserID, cb.Signature))
	require.False(t, VerifyCallback(golden.Secret, cb.ExportID, otherID, cb.CoveOneUserID, cb.Signature))
	require.False(t, VerifyCallback(golden.Secret, cb.ExportID, cb.Nonce, cb.CoveOneUserID+1, cb.Signature))
	require.False(t, VerifyCallback(golden.Secret, cb.ExportID, cb.Nonce, cb.CoveOneUserID, ""))

	// 即使签名匹配，空密钥和非法 ID 也必须拒绝。
	require.False(t, VerifyCallback("", cb.ExportID, cb.Nonce, cb.CoveOneUserID, SignCallback("", cb.ExportID, cb.Nonce, cb.CoveOneUserID)))
	require.False(t, VerifyCallback(golden.Secret, "bad", cb.Nonce, cb.CoveOneUserID, SignCallback(golden.Secret, "bad", cb.Nonce, cb.CoveOneUserID)))
}

func TestS2SRequest(t *testing.T) {
	golden := loadGolden(t)
	require.Len(t, golden.Requests, 2)
	for _, req := range golden.Requests {
		t.Run(req.Path, func(t *testing.T) {
			body, ts, now := []byte(req.Body), strconv.FormatInt(req.Timestamp, 10), time.Unix(req.Timestamp, 0)
			require.Equal(t, req.Signature, SignS2SRequest(golden.Secret, req.Method, req.Path, req.Timestamp, body))

			verify := func(method, path, ts, sig string, body []byte, now time.Time) error {
				return VerifyS2SRequest(golden.Secret, method, path, ts, sig, body, now)
			}
			for _, skew := range []time.Duration{-MaxRequestClockSkew, 0, MaxRequestClockSkew} {
				require.NoError(t, verify(req.Method, req.Path, ts, req.Signature, body, now.Add(skew)))
			}
			for _, skew := range []time.Duration{-MaxRequestClockSkew - time.Second, MaxRequestClockSkew + time.Second} {
				require.ErrorIs(t, verify(req.Method, req.Path, ts, req.Signature, body, now.Add(skew)), ErrInvalidTimestamp)
			}
			for _, bad := range []string{"", "abc", "+" + ts, " " + ts, ts + ".0", "99999999999999999999", strconv.FormatInt(math.MinInt64, 10)} {
				require.ErrorIs(t, verify(req.Method, req.Path, bad, req.Signature, body, now), ErrInvalidTimestamp, bad)
			}

			require.ErrorIs(t, verify(req.Method, req.Path, ts, req.Signature, []byte(req.Body+" "), now), ErrBadSignature)
			require.ErrorIs(t, verify("GET", req.Path, ts, req.Signature, body, now), ErrBadSignature)
			require.ErrorIs(t, verify(req.Method, req.Path+"/x", ts, req.Signature, body, now), ErrBadSignature)
			require.ErrorIs(t, verify(req.Method, req.Path, strconv.FormatInt(req.Timestamp+1, 10), req.Signature, body, now), ErrBadSignature)
			require.ErrorIs(t, verify(req.Method, req.Path, ts, "", body, now), ErrBadSignature)
			require.ErrorIs(t, VerifyS2SRequest("", req.Method, req.Path, ts, req.Signature, body, now), ErrSecretTooShort)
		})
	}
}

func TestWireFormatRoundTrip(t *testing.T) {
	golden := loadGolden(t)
	require.Len(t, golden.Requests, 2)
	for name, tc := range map[string]struct {
		raw    string
		target any
	}{
		"claim request":  {golden.Requests[0].Body, &ClaimRequest{}},
		"claim response": {string(golden.ClaimResponse), &ClaimResponse{}},
		"ack request":    {golden.Requests[1].Body, &AckRequest{}},
		"ack response":   {string(golden.AckResponse), &AckResponse{}},
	} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, json.Unmarshal([]byte(tc.raw), tc.target))
			encoded, err := json.Marshal(tc.target)
			require.NoError(t, err)
			require.JSONEq(t, tc.raw, string(encoded))
		})
	}

	t.Run("claim response omits false is_paid_user", func(t *testing.T) {
		var resp ClaimResponse
		require.NoError(t, json.Unmarshal(golden.ClaimResponse, &resp))
		require.True(t, resp.IsPaidUser)
		resp.IsPaidUser = false
		encoded, err := json.Marshal(&resp)
		require.NoError(t, err)
		require.NotContains(t, string(encoded), "is_paid_user")
		var decoded ClaimResponse
		require.NoError(t, json.Unmarshal(encoded, &decoded))
		require.False(t, decoded.IsPaidUser)
	})
}

func TestAmounts(t *testing.T) {
	amounts := loadGolden(t).Amounts
	require.NotEmpty(t, amounts)
	for _, amount := range amounts {
		micro, err := ParseUSDToMicrocredits(amount.USD)
		require.NoError(t, err, amount.USD)
		require.Equal(t, amount.Microcredits, micro)
		require.Equal(t, amount.USD, FormatMicrocreditsToUSD(micro))
	}

	for _, bad := range []string{
		"", ".", "0", "1.5", "1.", ".00000000", "1.0000000", "1.000000000",
		"-1.00000000", "-0.00000000", "+1.00000000", "01.00000000", "00.00000000",
		" 1.00000000", "1.00000000\n", "1e8", "1.0000000e", "1,000.00000000", "1.0000.000",
		"1_0.00000000", "NaN", "Inf", "0x1.00000000", "１.00000000",
		"92233720368.54775808", "999999999999999999999999.00000000",
	} {
		_, err := ParseUSDToMicrocredits(bad)
		require.ErrorIs(t, err, ErrInvalidAmount, "%q", bad)
	}

	require.Equal(t, "-0.00000001", FormatMicrocreditsToUSD(-1))
	require.Equal(t, "-92233720368.54775808", FormatMicrocreditsToUSD(math.MinInt64))
}

func TestMaskAPIKeyHint(t *testing.T) {
	require.Equal(t, "sk-a…9f2c", MaskAPIKeyHint("sk-abcdef01234567899f2c"))
	require.Equal(t, "0123…cdef", MaskAPIKeyHint("0123456789abcdef"))
	require.Equal(t, "…", MaskAPIKeyHint("0123456789abcde"))
	require.Equal(t, "…", MaskAPIKeyHint(""))
}

func TestGenerateIDs(t *testing.T) {
	nonce, err := GenerateNonce()
	require.NoError(t, err)
	require.Regexp(t, `^[0-9a-f]{32}$`, nonce)
	other, err := GenerateNonce()
	require.NoError(t, err)
	require.NotEqual(t, nonce, other)

	exportID, err := GenerateExportID()
	require.NoError(t, err)
	require.Regexp(t, `^mig_[0-9a-f]{32}$`, exportID)
}

func TestParseGroupMapJSON(t *testing.T) {
	cfg, err := ParseGroupMapJSON(`{"groups":{"3":12,"7":15},"default_group_id":0}`)
	require.NoError(t, err)
	require.Equal(t, GroupMapConfig{Groups: map[int64]int64{3: 12, 7: 15}}, cfg)

	cfg, err = ParseGroupMapJSON(`{"default_group_id":9}`)
	require.NoError(t, err)
	require.Equal(t, GroupMapConfig{Groups: map[int64]int64{}, DefaultGroupID: 9}, cfg)

	for _, bad := range []string{
		"", "null", "{}", "[]", "{", `{"groups":{"a":1}}`, `{"groups":{"3":"12"}}`, `{"groups":{"3":1.5}}`,
		`{"groups":{"0":1}}`, `{"groups":{"3":0}}`, `{"groups":{"3":-1}}`,
		`{"groups":{},"default_group_id":-1}`, `{"groups":{},"default_group":1}`, `{"groups":{"3":12}} x`,
	} {
		_, err := ParseGroupMapJSON(bad)
		require.ErrorIs(t, err, ErrInvalidGroupMap, "%q", bad)
	}
}

func TestValidateMigrationURL(t *testing.T) {
	for _, ok := range []string{
		"https://coveone.example/migrate/apinode/callback", "https://localhost",
		"http://localhost:8080/x", "http://127.0.0.1:8080", "http://[::1]:8080",
	} {
		require.NoError(t, ValidateMigrationURL(ok), ok)
	}
	for _, bad := range []string{
		"", "coveone.example", "/path", "https://", "https://:443", "http://coveone.example",
		"http://localhost.evil.example", "http://127.0.0.1.evil.example", "ftp://localhost", "javascript:alert(1)",
		"https://user:pass@coveone.example", "https://coveone.example/#x", "https://bad host",
	} {
		require.ErrorIs(t, ValidateMigrationURL(bad), ErrInvalidURL, "%q", bad)
	}
}
