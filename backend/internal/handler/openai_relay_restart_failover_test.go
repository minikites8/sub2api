//go:build unit

package handler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	relayRestartPrimaryID = int64(1537)
	relayRestartBackupID  = int64(1546)
)

var errRelayRestartHTTP2Reset = errors.New("stream error: stream ID 119; INTERNAL_ERROR; received from peer")

var relayRestartEndpoints = []struct{ path, body string }{
	{"/v1/responses", `{"model":"gpt-5.2","input":"hello","stream":true}`},
	{"/v1/messages", `{"model":"gpt-5.2","messages":[{"role":"user","content":"hello"}],"max_tokens":32,"stream":true}`},
	{"/v1/chat/completions", `{"model":"gpt-5.2","messages":[{"role":"user","content":"hello"}],"stream":true}`},
}

// relayRestartUpstream answers per account, so a test can take a relay down and
// bring it back between requests.
type relayRestartUpstream struct {
	service.HTTPUpstream
	hits   []int64
	answer func(accountID int64) *http.Response
}

func (u *relayRestartUpstream) Do(_ *http.Request, _ string, id int64, _ int) (*http.Response, error) {
	u.hits = append(u.hits, id)
	return u.answer(id), nil
}

// relayRestartBody yields its payload and then the transport error, like an
// HTTP/2 response body whose stream was reset by the peer.
type relayRestartBody struct {
	io.Reader
}

func (b *relayRestartBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err == io.EOF {
		err = errRelayRestartHTTP2Reset
	}
	return n, err
}

func (b *relayRestartBody) Close() error { return nil }

// relayRestartGatewayError is the plain-text page Cloudflare serves while the
// origin is restarting.
func relayRestartGatewayError(status int) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"text/plain; charset=UTF-8"}},
		Body: io.NopCloser(strings.NewReader(fmt.Sprintf("error code: %d", status)))}
}

func relayRestartReset(payload string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}},
		Body: &relayRestartBody{Reader: strings.NewReader(payload)}}
}

// relayRestartHealthy streams a delta as well as the terminal event, because
// the Chat Completions bridge only forwards text it received as deltas.
func relayRestartHealthy() *http.Response {
	const delta = "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"done\"}\n\n"
	resp := excelBPSCompleted()
	resp.Body = io.NopCloser(io.MultiReader(strings.NewReader(delta), resp.Body))
	return resp
}

// relayRestartRepo also answers the no-account diagnosis query.
type relayRestartRepo struct {
	*openAI502503AdmissionRepo
}

func (r *relayRestartRepo) ListModelAvailabilityCandidates(context.Context, *int64, []string, bool) ([]service.Account, error) {
	return r.accounts, nil
}

// newRelayRestartRouter wires the real rate-limit service, which is what
// records account+model cooldowns, and exposes the last request's ops events.
func newRelayRestartRouter(t *testing.T, upstream service.HTTPUpstream, passthrough bool, events *[]*service.OpsUpstreamErrorEvent) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	var accounts []service.Account
	for i, id := range []int64{relayRestartPrimaryID, relayRestartBackupID} {
		accounts = append(accounts, service.Account{ID: id, Name: fmt.Sprint(id), Platform: service.PlatformOpenAI,
			Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: i + 1,
			Credentials: map[string]any{"api_key": "test-key", "base_url": "https://api.openai.com"},
			Extra:       map[string]any{"openai_passthrough": passthrough}})
	}
	repo := &relayRestartRepo{&openAI502503AdmissionRepo{grokCredentialHandlerRepo: &grokCredentialHandlerRepo{accounts: accounts}}}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Gateway.MaxAccountSwitches = 3
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	gateway := service.NewOpenAIGatewayService(repo, nil, nil, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), service.NewRateLimitService(repo, nil, cfg, nil, nil), billing, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil, nil)
	cache := &concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	}
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(cache), billing, &service.APIKeyService{}, nil, nil, nil, nil, nil, cfg)
	groupID := int64(901)
	key := &service.APIKey{AllowLongContext: true, ID: 902, GroupID: &groupID, User: &service.User{ID: 903, Status: service.StatusActive},
		Group: &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive, AllowMessagesDispatch: true}}
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), key)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: key.User.ID, Concurrency: 1})
		c.Next()
		value, _ := c.Get(service.OpsUpstreamErrorsKey)
		*events, _ = value.([]*service.OpsUpstreamErrorEvent)
	})
	r.POST("/v1/responses", h.Responses)
	r.POST("/v1/messages", h.Messages)
	r.POST("/v1/chat/completions", h.ChatCompletions)
	return r
}

func serveRelayRestart(r *gin.Engine, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(rec, req)
	return rec
}

func TestOpenAIRelayRestartGatewayErrorSwitchesAccount(t *testing.T) {
	for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			u := &relayRestartUpstream{answer: func(id int64) *http.Response {
				if id == relayRestartPrimaryID {
					return relayRestartGatewayError(status)
				}
				return relayRestartHealthy()
			}}
			var events []*service.OpsUpstreamErrorEvent
			rec := serveRelayRestart(newRelayRestartRouter(t, u, false, &events), "/v1/responses", relayRestartEndpoints[0].body)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, []int64{relayRestartPrimaryID, relayRestartPrimaryID, relayRestartBackupID}, u.hits)
		})
	}
}

// The backup keeps its account+model cooldown for seconds after it recovers.
// When the primary then fails, that cooldown must not leave the request without
// any account to switch to.
func TestOpenAIRelayRestart502SwitchesToRecoveredCoolingAccount(t *testing.T) {
	for _, endpoint := range relayRestartEndpoints {
		for _, primaryCooling := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/primary_cooling=%t", endpoint.path, primaryCooling), func(t *testing.T) {
				down := map[int64]bool{}
				u := &relayRestartUpstream{answer: func(id int64) *http.Response {
					if down[id] {
						return relayRestartGatewayError(http.StatusBadGateway)
					}
					return relayRestartHealthy()
				}}
				var events []*service.OpsUpstreamErrorEvent
				r := newRelayRestartRouter(t, u, false, &events)

				// Two outages put the backup into cooldown. A primary success in
				// between resets only the primary's streak.
				down[relayRestartPrimaryID], down[relayRestartBackupID] = true, true
				require.Equal(t, http.StatusBadGateway, serveRelayRestart(r, endpoint.path, endpoint.body).Code)
				if !primaryCooling {
					down[relayRestartPrimaryID] = false
					require.Equal(t, http.StatusOK, serveRelayRestart(r, endpoint.path, endpoint.body).Code)
					down[relayRestartPrimaryID] = true
				}
				require.Equal(t, http.StatusBadGateway, serveRelayRestart(r, endpoint.path, endpoint.body).Code)

				down[relayRestartBackupID] = false
				u.hits = nil
				rec := serveRelayRestart(r, endpoint.path, endpoint.body)
				require.Equal(t, http.StatusOK, rec.Code, "hits=%v body=%s", u.hits, rec.Body.String())
				require.Equal(t, []int64{relayRestartPrimaryID, relayRestartPrimaryID, relayRestartBackupID}, u.hits)
			})
		}
	}
}

func TestOpenAIRelayRestartHTTP2ResetBeforeOutputSwitchesAccount(t *testing.T) {
	const (
		created   = "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_broken\"}}\n\n"
		delta     = "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n"
		truncated = "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"part"
	)
	for _, endpoint := range relayRestartEndpoints {
		for _, tc := range []struct{ name, payload string }{
			{"empty stream", ""},
			{"after lifecycle metadata", created},
			{"after an undispatched first event", created + delta},
			{"inside the first output line", created + truncated},
		} {
			t.Run(endpoint.path+"/"+tc.name, func(t *testing.T) {
				u := &relayRestartUpstream{answer: func(id int64) *http.Response {
					if id == relayRestartPrimaryID {
						return relayRestartReset(tc.payload)
					}
					return relayRestartHealthy()
				}}
				var events []*service.OpsUpstreamErrorEvent
				rec := serveRelayRestart(newRelayRestartRouter(t, u, false, &events), endpoint.path, endpoint.body)
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				require.Equal(t, relayRestartBackupID, u.hits[len(u.hits)-1], rec.Body.String())
				require.Contains(t, rec.Body.String(), "done")
				for _, leaked := range []string{"resp_broken", "part", "event: error", "INTERNAL_ERROR"} {
					require.NotContains(t, rec.Body.String(), leaked)
				}
				require.NotEmpty(t, events)
				for _, event := range events {
					require.Equal(t, "failover", event.Kind)
					require.Equal(t, "direct/no_proxy", event.ProxyName)
				}
			})
		}
	}
}

func TestOpenAIRelayRestartHTTP2ResetAfterOutputIsReportedOnce(t *testing.T) {
	const visible = "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"visible\"}\n\n"
	for _, passthrough := range []bool{false, true} {
		for _, tc := range []struct{ name, tail string }{
			{"between events", ""},
			{"after an undispatched event", "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"next\"}\n"},
			{"after an event name", "event: response.output_text.delta\n"},
		} {
			t.Run(fmt.Sprintf("passthrough=%t/%s", passthrough, tc.name), func(t *testing.T) {
				u := &relayRestartUpstream{answer: func(int64) *http.Response { return relayRestartReset(visible + tc.tail) }}
				var events []*service.OpsUpstreamErrorEvent
				rec := serveRelayRestart(newRelayRestartRouter(t, u, passthrough, &events), "/v1/responses", relayRestartEndpoints[0].body)
				require.Equal(t, []int64{relayRestartPrimaryID}, u.hits, "delivered output must never be replayed")

				// A client joins every data line of one frame, so the failure is
				// only readable when it does not share a frame with other data.
				var types []string
				for _, frame := range strings.Split(strings.TrimSuffix(rec.Body.String(), "\n\n"), "\n\n") {
					var data []string
					for _, line := range strings.Split(frame, "\n") {
						if value, ok := strings.CutPrefix(line, "data: "); ok {
							data = append(data, value)
						}
					}
					if len(data) == 0 {
						continue
					}
					require.True(t, gjson.Valid(strings.Join(data, "\n")), "unparseable frame %q", frame)
					types = append(types, gjson.Get(data[0], "type").String())
				}
				require.Equal(t, "response.output_text.delta", types[0])
				failure := "error"
				if passthrough {
					failure = "response.failed"
				}
				require.Equal(t, failure, types[len(types)-1])
				require.Equal(t, 1, strings.Count(rec.Body.String(), "event: "+failure+"\n"))

				require.Len(t, events, 1)
				require.Equal(t, "forward_error", events[0].Kind)
				require.Equal(t, service.OpenAIUpstreamHTTP2StreamErrorCode, events[0].Reason)
				require.Equal(t, relayRestartPrimaryID, events[0].AccountID)
				require.Nil(t, events[0].ProxyID)
				require.Equal(t, "direct/no_proxy", events[0].ProxyName)
				require.Contains(t, events[0].Message, "INTERNAL_ERROR; received from peer")
			})
		}
	}
}
