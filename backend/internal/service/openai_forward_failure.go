package service

import (
	"context"
	"errors"

	"github.com/gin-gonic/gin"
)

// RecordOpenAIForwardFailure retains failures behind the generic client error.
// They have no upstream HTTP status; the route is the one bound to the selected
// account, or unknown when the failure is not tied to an account.
func RecordOpenAIForwardFailure(c *gin.Context, account *Account, stage, reason string, err error) {
	if c == nil || err == nil || errors.Is(err, context.Canceled) ||
		(c.Request != nil && c.Request.Context().Err() != nil) {
		return
	}
	message := truncateString(redactContentModerationSecrets(sanitizeUpstreamErrorMessage(err.Error())), 2048)
	c.Set(OpsUpstreamStatusCodeKey, 0)
	c.Set(OpsUpstreamErrorDetailKey, "")
	setOpsUpstreamError(c, 0, message, "")
	event := OpsUpstreamErrorEvent{
		Platform: PlatformOpenAI, Kind: "forward_error", Stage: stage,
		Reason: reason, Message: message,
	}
	if account != nil {
		event.Platform, event.AccountID, event.AccountName = account.Platform, account.ID, account.Name
		event.ProxyID, event.ProxyName = opsUpstreamProxyAttribution(account)
		if c.GetString("openai_ws_transport_decision") == string(OpenAIUpstreamTransportResponsesWebsocketV2) {
			event.ProxyID, event.ProxyName = opsUpstreamWSProxyAttribution(account)
		}
	}
	appendOpsUpstreamError(c, event)
}

// openAIForwardFailureReason reuses the classification an upstream stream
// failure already carries, so only genuinely unknown errors stay unclassified.
func openAIForwardFailureReason(err error) string {
	if code, _, ok := OpenAIUpstreamStreamReadErrorDetails(err); ok {
		return code
	}
	return "unclassified_forward_error"
}

// Compare diagnostics per attempt: an earlier account's error must not hide a
// later local failure, and a specific error from this attempt must take priority.
func openAIForwardFailureRecorder(c *gin.Context, account *Account) func(error) {
	if c == nil {
		return func(error) {}
	}
	initialMessage := c.GetString(OpsUpstreamErrorMessageKey)
	initialEvents, _ := c.Get(OpsUpstreamErrorsKey)
	before, _ := initialEvents.([]*OpsUpstreamErrorEvent)
	return func(err error) {
		var failover *UpstreamFailoverError
		if err == nil || errors.As(err, &failover) || IsOpenAITurnAdmissionError(err) {
			return
		}
		currentEvents, _ := c.Get(OpsUpstreamErrorsKey)
		after, _ := currentEvents.([]*OpsUpstreamErrorEvent)
		if len(after) != len(before) || c.GetString(OpsUpstreamErrorMessageKey) != initialMessage {
			return
		}
		RecordOpenAIForwardFailure(c, account, "forward", openAIForwardFailureReason(err), err)
	}
}
