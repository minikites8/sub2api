package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAIForwardFailureRecorderClassifiesAndAttributes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	proxyID := int64(7)
	direct := &Account{ID: 1537, Name: "relay", Platform: PlatformOpenAI}
	proxied := &Account{ID: 1546, Name: "proxied", Platform: PlatformOpenAI, ProxyID: &proxyID, Proxy: &Proxy{ID: proxyID, Name: "eu-1"}}
	reset := newOpenAIUpstreamStreamReadError(errors.New("stream error: stream ID 119; INTERNAL_ERROR; received from peer"))
	for _, tc := range []struct {
		name       string
		account    *Account
		transport  OpenAIUpstreamTransport
		err        error
		reason     string
		wantProxy  *int64
		wantRoute  string
		wantDetail string
	}{
		{"http2 reset", direct, OpenAIUpstreamTransportHTTPSSE, reset, OpenAIUpstreamHTTP2StreamErrorCode, nil, opsProxyNameDirect, "INTERNAL_ERROR"},
		{"connection reset", direct, OpenAIUpstreamTransportHTTPSSE, newOpenAIUpstreamStreamReadError(errors.New("connection reset by peer")), OpenAIUpstreamStreamReadErrorCode, nil, opsProxyNameDirect, "connection reset"},
		{"truncated", direct, OpenAIUpstreamTransportHTTPSSE, newOpenAIUpstreamMissingTerminalError(), OpenAIUpstreamStreamTruncatedCode, nil, opsProxyNameDirect, "missing terminal event"},
		{"proxied", proxied, OpenAIUpstreamTransportHTTPSSE, reset, OpenAIUpstreamHTTP2StreamErrorCode, &proxyID, "eu-1", "INTERNAL_ERROR"},
		{"local failure", direct, OpenAIUpstreamTransportHTTPSSE, errors.New("token expired"), "unclassified_forward_error", nil, opsProxyNameDirect, "token expired"},
		// The WS dialer honors HTTP_PROXY, so an unproxied account is not proof
		// of a direct route there.
		{"websocket", direct, OpenAIUpstreamTransportResponsesWebsocketV2, errors.New("ws failed"), "unclassified_forward_error", nil, opsProxyNameUnknown, "ws failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			record := openAIForwardFailureRecorder(c, tc.account)
			c.Set("openai_ws_transport_decision", string(tc.transport))
			record(tc.err)

			value, _ := c.Get(OpsUpstreamErrorsKey)
			events, _ := value.([]*OpsUpstreamErrorEvent)
			require.Len(t, events, 1)
			require.Equal(t, tc.reason, events[0].Reason)
			require.Equal(t, tc.wantProxy, events[0].ProxyID)
			require.Equal(t, tc.wantRoute, events[0].ProxyName)
			require.Contains(t, events[0].Message, tc.wantDetail)
		})
	}

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	RecordOpenAIForwardFailure(c, nil, "forward", "gateway_panic", errors.New("panic"))
	value, _ := c.Get(OpsUpstreamErrorsKey)
	require.Equal(t, opsProxyNameUnknown, value.([]*OpsUpstreamErrorEvent)[0].ProxyName)
}

func TestOpenAIModelTransientCooldownFailsOpenOnlyAsLastResort(t *testing.T) {
	const model = "gpt-5.5"
	accounts := []Account{
		{ID: 1537, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 1},
		{ID: 1546, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 2},
	}
	svc := &OpenAIGatewayService{accountRepo: stubOpenAIAccountRepo{accounts: accounts}, cfg: &config.Config{RunMode: config.RunModeSimple}}
	cool := func(account *Account) {
		for range 2 {
			svc.recordOpenAIAccountModelTransientFailure(account, model, time.Now())
		}
		require.True(t, svc.isOpenAIAccountModelRuntimeBlocked(account, model))
	}
	selectAccount := func(excluded ...int64) (*AccountSelectionResult, error) {
		ids := make(map[int64]struct{}, len(excluded))
		for _, id := range excluded {
			ids[id] = struct{}{}
		}
		selection, _, err := svc.SelectAccountWithScheduler(context.Background(), nil, "", "", model, ids, OpenAIUpstreamTransportAny, false)
		return selection, err
	}

	// A healthy account always wins, even at a lower priority.
	cool(&accounts[0])
	selection, err := selectAccount()
	require.NoError(t, err)
	require.Equal(t, int64(1546), selection.Account.ID)
	require.True(t, svc.isOpenAIAccountModelRuntimeBlocked(&accounts[0], model), "an unneeded cooldown stays in force")

	// With the healthy account excluded, the cooling one is probed.
	selection, err = selectAccount(1546)
	require.NoError(t, err)
	require.Equal(t, int64(1537), selection.Account.ID)
	require.False(t, svc.isOpenAIAccountModelRuntimeBlocked(&accounts[0], model), "final admission must accept the probe")

	// The streak survives the probe: one failure restores the long cooldown.
	decision := svc.recordOpenAIAccountModelTransientFailure(&accounts[0], model, time.Now())
	require.Equal(t, 3, decision.FailureStreak)
	require.Equal(t, openAIModelTransientLongCooldown, decision.Cooldown)

	// Accounts this request already tried are never re-selected.
	_, err = selectAccount(1537, 1546)
	require.ErrorIs(t, err, ErrNoAvailableAccounts)
}
