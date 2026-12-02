package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	tencentInferenceHost = "freeinference.qq.com"
	maxResponseBytes     = 16 << 20
)

type UpstreamError struct {
	StatusCode int
	Detail     string
}

func (e *UpstreamError) Error() string {
	return fmt.Sprintf("LLM returned HTTP %d: %q", e.StatusCode, e.Detail)
}

func (e *UpstreamError) Unwrap() error { return ErrUpstream }

type Client struct {
	endpoint string
	apiKey   string
	model    string
	http     *http.Client
}

func NewClient(baseURL, apiKey, model string) (*Client, error) {
	if baseURL == "" {
		baseURL = "https://" + tencentInferenceHost + "/v1"
	}
	if err := ValidateModel(model); err != nil {
		return nil, err
	}
	base, err := url.Parse(baseURL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return nil, errors.New("invalid LLM base URL")
	}
	if model == "" {
		if strings.EqualFold(base.Hostname(), tencentInferenceHost) {
			model = "deepseek-v4.1-flash"
		} else {
			model = "deepseek-flash"
		}
	}
	return &Client{
		endpoint: base.JoinPath("chat/completions").String(),
		apiKey:   strings.TrimSpace(apiKey),
		model:    model,
		http: &http.Client{
			Timeout:       3 * time.Minute,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

func (c *Client) RequestBody(req Request) (json.RawMessage, error) {
	return req.body(c.model)
}

func (c *Client) Complete(ctx context.Context, req Request) (Result, error) {
	body, err := c.RequestBody(req)
	if err != nil {
		return Result{}, err
	}
	if c.apiKey == "" {
		return Result{}, ErrNotConfigured
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return Result{}, err
	}
	request.Header.Set("Authorization", "Bearer "+c.apiKey)
	request.Header.Set("Content-Type", "application/json")
	response, err := c.http.Do(request)
	if err != nil {
		return Result{}, fmt.Errorf("%w: %w", ErrUpstream, err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		detail, err := io.ReadAll(io.LimitReader(response.Body, 512))
		upstream := &UpstreamError{StatusCode: response.StatusCode, Detail: string(detail)}
		if err != nil {
			return Result{}, fmt.Errorf("%w: %w", upstream, err)
		}
		return Result{}, upstream
	}
	var reply struct {
		Result
		Error json.RawMessage `json:"error"`
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil {
		return Result{}, fmt.Errorf("%w: read LLM response: %w", ErrUpstream, err)
	}
	if len(data) > maxResponseBytes || !utf8.Valid(data) {
		return Result{}, fmt.Errorf("%w: oversized response or invalid UTF-8", ErrInvalidResponse)
	}
	if err := json.Unmarshal(data, &reply); err != nil {
		return Result{}, fmt.Errorf("%w: %v", ErrInvalidResponse, err)
	}
	if reply.Error != nil && string(reply.Error) != "null" {
		return Result{}, fmt.Errorf("%w: provider reported a generation error", ErrInvalidResponse)
	}
	if err := reply.validate(req.ResponseFormat); err != nil {
		return reply.Result, err
	}
	return reply.Result, nil
}
