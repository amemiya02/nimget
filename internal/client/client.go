// Package client implements the CLI's thin JSON client for the service API.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/settings"
)

// ErrNoReply means that a command was sent and nobody knows what became of it.
var ErrNoReply = errors.New("the service gave no usable answer")

type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

func New(baseURL, token string, httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &Client{baseURL: strings.TrimRight(baseURL, "/"), token: token, http: httpClient}
}

func (c *Client) List(ctx context.Context) ([]download.Item, error) {
	var items []download.Item
	if err := c.do(ctx, http.MethodGet, "/v1/downloads", nil, http.StatusOK, &items); err != nil {
		return nil, err
	}
	return items, nil
}

func (c *Client) Add(ctx context.Context, req download.Request) (download.Item, error) {
	var item download.Item
	if err := c.do(ctx, http.MethodPost, "/v1/downloads", req, http.StatusAccepted, &item); err != nil {
		return download.Item{}, err
	}
	return item, nil
}

// AddAll queues reqs in their order and returns an item for each. A refused one
// has no ID.
func (c *Client) AddAll(ctx context.Context, reqs []download.Request) ([]download.Item, error) {
	var results []struct{ Item download.Item }
	if err := c.do(ctx, http.MethodPost, "/v1/downloads:batch", reqs, http.StatusOK, &results); err != nil {
		return nil, err
	}
	if len(results) != len(reqs) {
		return nil, fmt.Errorf("%w: it reported %d of %d downloads", ErrNoReply, len(results), len(reqs))
	}
	items := make([]download.Item, len(results))
	for i, result := range results {
		items[i] = result.Item
	}
	return items, nil
}

func (c *Client) Update(ctx context.Context, id string, patch download.Patch) error {
	return c.do(ctx, http.MethodPatch, "/v1/downloads/"+url.PathEscape(id), patch, http.StatusNoContent, nil)
}

func (c *Client) Settings(ctx context.Context) (settings.Settings, error) {
	var s settings.Settings
	err := c.do(ctx, http.MethodGet, "/v1/settings", nil, http.StatusOK, &s)
	return s, err
}

func (c *Client) PutSettings(ctx context.Context, s settings.Settings) (settings.Settings, error) {
	var saved settings.Settings
	err := c.do(ctx, http.MethodPut, "/v1/settings", s, http.StatusOK, &saved)
	return saved, err
}

func (c *Client) Pause(ctx context.Context, id string) error   { return c.command(ctx, id, "pause") }
func (c *Client) Resume(ctx context.Context, id string) error  { return c.command(ctx, id, "resume") }
func (c *Client) Retry(ctx context.Context, id string) error   { return c.command(ctx, id, "retry") }
func (c *Client) Restart(ctx context.Context, id string) error { return c.command(ctx, id, "restart") }

func (c *Client) command(ctx context.Context, id, verb string) error {
	return c.do(ctx, http.MethodPost, "/v1/downloads/"+url.PathEscape(id)+":"+verb, nil, http.StatusNoContent, nil)
}

func (c *Client) Delete(ctx context.Context, id string, removeFiles bool) error {
	path := "/v1/downloads/" + url.PathEscape(id)
	if removeFiles {
		path += "?files=true"
	}
	return c.do(ctx, http.MethodDelete, path, nil, http.StatusNoContent, nil)
}

func (c *Client) do(ctx context.Context, method, path string, body any, wantStatus int, output any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode request: %w", err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if method != http.MethodGet {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return fmt.Errorf("no nimget service at %s (%w); start it with 'nimget service' or open the desktop app", c.baseURL, op.Err)
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNoReply, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != wantStatus {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		var reply struct {
			Error struct{ Code, Message string }
		}
		if json.Unmarshal(data, &reply) == nil && reply.Error.Message != "" {
			return fmt.Errorf("%s (%s, %s)", reply.Error.Message, resp.Status, reply.Error.Code)
		}
		if resp.StatusCode == http.StatusNotFound {
			return errors.New("the running NimGet does not know this command; restart it to finish its update")
		}
		return fmt.Errorf("service returned HTTP %s: %s", resp.Status, strings.TrimSpace(string(data)))
	}
	if output != nil {
		if err := json.NewDecoder(resp.Body).Decode(output); err != nil {
			return fmt.Errorf("%w: %w", ErrNoReply, err)
		}
	}
	return nil
}
