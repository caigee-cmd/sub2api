package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
)

const (
	geminiOutboundResponsesKey = "gemini_outbound_responses"
	geminiGenerateContentPath  = "/v1beta/models:generateContent"
)

func geminiWriteResponses(c *gin.Context) bool {
	if c == nil {
		return false
	}
	value, ok := c.Get(geminiOutboundResponsesKey)
	if !ok {
		return false
	}
	enabled, _ := value.(bool)
	return enabled
}

func (s *OpenAIGatewayService) geminiUpstreamCompat() *GeminiMessagesCompatService {
	var cfg *config.Config
	var upstream HTTPUpstream
	var rateLimit *RateLimitService
	if s != nil {
		cfg = s.cfg
		upstream = s.httpUpstream
		rateLimit = s.rateLimitService
	}
	return &GeminiMessagesCompatService{
		httpUpstream:         upstream,
		cfg:                  cfg,
		rateLimitService:     rateLimit,
		responseHeaderFilter: compileResponseHeaderFilter(cfg),
	}
}

func openAIResultFromGemini(res *ForwardResult, endpoint string) *OpenAIForwardResult {
	if res == nil {
		return nil
	}
	usage := res.Usage
	return &OpenAIForwardResult{
		RequestID:        res.RequestID,
		UpstreamHeaders:  res.UpstreamHeaders,
		Usage:            claudeUsageToOpenAIUsage(&usage),
		Model:            res.Model,
		BillingModel:     res.Model,
		UpstreamModel:    res.UpstreamModel,
		Stream:           res.Stream,
		Duration:         res.Duration,
		FirstTokenMs:     res.FirstTokenMs,
		ClientDisconnect: res.ClientDisconnect,
		ImageCount:       res.ImageCount,
		ImageEndpoint:    res.ImageEndpoint,
		ImageSize:        res.ImageSize,
		ImageInputSize:   res.ImageInputSize,
		ImageOutputSize:  res.ImageOutputSize,
		ImageOutputSizes: res.ImageOutputSizes,
		ImageSizeSource:  res.ImageSizeSource,
		ReasoningEffort:  res.ReasoningEffort,
		UpstreamEndpoint: endpoint,
	}
}

func (s *OpenAIGatewayService) forwardChatCompletionsViaGemini(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	defaultMappedModel string,
) (*OpenAIForwardResult, error) {
	SetActualOpenAIUpstreamEndpoint(c, geminiGenerateContentPath)
	if strings.TrimSpace(defaultMappedModel) != "" {
		body = s.ReplaceModelInBody(body, defaultMappedModel)
	}
	result, err := s.geminiUpstreamCompat().ForwardAsChatCompletions(ctx, c, account, body)
	return openAIResultFromGemini(result, geminiGenerateContentPath), err
}

func (s *OpenAIGatewayService) forwardMessagesViaGemini(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	defaultMappedModel string,
) (*OpenAIForwardResult, error) {
	SetActualOpenAIUpstreamEndpoint(c, geminiGenerateContentPath)
	if strings.TrimSpace(defaultMappedModel) != "" {
		body = s.ReplaceModelInBody(body, defaultMappedModel)
	}
	result, err := s.geminiUpstreamCompat().Forward(ctx, c, account, body)
	return openAIResultFromGemini(result, geminiGenerateContentPath), err
}

func (s *OpenAIGatewayService) forwardResponsesViaGemini(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	startTime time.Time,
) (*OpenAIForwardResult, error) {
	SetActualOpenAIUpstreamEndpoint(c, geminiGenerateContentPath)
	_ = startTime

	var responsesReq apicompat.ResponsesRequest
	if err := json.Unmarshal(body, &responsesReq); err != nil {
		writeResponsesError(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		return nil, fmt.Errorf("parse responses request: %w", err)
	}
	if strings.TrimSpace(responsesReq.Model) == "" {
		writeResponsesError(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return nil, fmt.Errorf("missing model in request")
	}
	chatReq, err := apicompat.ResponsesToChatCompletionsRequestWithOptions(&responsesReq, &apicompat.ResponsesToChatOptions{
		ReasoningContentByID: s.reasoningContentByID,
	})
	if err != nil {
		writeResponsesError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, fmt.Errorf("convert responses to chat completions: %w", err)
	}
	if responsesReq.Stream {
		chatReq.Stream = true
		chatReq.StreamOptions = &apicompat.ChatStreamOptions{IncludeUsage: true}
	}
	chatBody, err := json.Marshal(chatReq)
	if err != nil {
		return nil, fmt.Errorf("marshal chat completions request: %w", err)
	}
	c.Set(geminiOutboundResponsesKey, true)
	result, err := s.geminiUpstreamCompat().ForwardAsChatCompletions(ctx, c, account, chatBody)
	return openAIResultFromGemini(result, geminiGenerateContentPath), err
}
