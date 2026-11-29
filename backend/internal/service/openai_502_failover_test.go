package service

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestShouldNotFailoverOpenAIBadGatewayOrCyberPolicy(t *testing.T) {
	svc := &OpenAIGatewayService{}
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	cyberBody := []byte(`{"error":{"type":"content_policy","code":"cyber_policy","message":"This content was flagged for possible cybersecurity risk."}}`)
	cyberMsg := "This content was flagged for possible cybersecurity risk. If this seems wrong, try rephrasing."

	require.False(t, svc.shouldFailoverUpstreamError(http.StatusBadGateway))
	require.True(t, svc.shouldFailoverUpstreamError(http.StatusServiceUnavailable))
	require.True(t, svc.shouldFailoverUpstreamError(http.StatusInternalServerError))
	require.False(t, svc.shouldFailoverOpenAIUpstreamResponse(http.StatusBadGateway, "bad gateway", []byte(`{"error":{"message":"bad gateway"}}`)))
	require.False(t, svc.shouldFailoverOpenAIUpstreamResponse(http.StatusForbidden, cyberMsg, cyberBody))
	require.False(t, svc.shouldFailoverOpenAIUpstreamResponseForAccount(account, http.StatusBadGateway, cyberMsg, cyberBody, "gpt-6.2-sol"))
	require.False(t, svc.shouldFailoverOpenAIUpstreamResponseForAccount(account, http.StatusOK, cyberMsg, cyberBody, "gpt-6.2-sol"))
	require.True(t, svc.shouldFailoverOpenAIUpstreamResponseForAccount(account, http.StatusTooManyRequests, "rate limit", []byte(`{"error":{"message":"rate limit"}}`), "gpt-6.2-sol"))
}
