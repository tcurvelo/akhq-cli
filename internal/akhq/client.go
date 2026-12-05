// Package akhq is a client for the AKHQ HTTP API.
package akhq

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

type Client struct {
	BaseURL string
	Cluster string
	Token   string // JWT sent as a cookie; set by the caller or from Login
	HTTP    *http.Client
	Backoff time.Duration // base sleep between retries of transport errors
}

func New(baseURL, cluster string, insecure bool) *Client {
	return &Client{
		BaseURL: baseURL,
		Cluster: cluster,
		Backoff: 5 * time.Second,
		HTTP: &http.Client{
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: insecure},
			},
			// AKHQ answers a successful login with a redirect that carries the JWT cookie.
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// Login returns the JWT from the login response, or "" if there is none.
func (c *Client) Login(user, pass string) (string, error) {
	body, err := json.Marshal(map[string]string{"username": user, "password": pass})
	if err != nil {
		return "", err
	}
	resp, err := c.HTTP.Post(c.BaseURL+"/login", "application/json", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	for _, cookie := range resp.Cookies() {
		if cookie.Name == "JWT" {
			return cookie.Value, nil
		}
	}
	return "", nil
}

type ConsumerGroup struct {
	ID      string            `json:"id"`
	Offsets []PartitionOffset `json:"offsets"`
}

type PartitionOffset struct {
	OffsetLag *float64 `json:"offsetLag"` // nil when the group never committed on this partition; float64 accepts 3.0 and 1e3
}

// TopicGroups returns the consumer groups of a topic with per-partition offset lag.
func (c *Client) TopicGroups(topic string) ([]ConsumerGroup, error) {
	var groups []ConsumerGroup
	err := c.get(c.topicPath(topic, "groups"), &groups)
	if err != nil {
		return nil, err
	}
	for _, g := range groups {
		if g.Offsets == nil {
			return nil, fmt.Errorf("group %q has no offsets", g.ID)
		}
	}
	return groups, nil
}

type SearchParams struct {
	After               string
	Partition           int
	Sort                string // OLDEST or NEWEST
	Timestamp           string
	SearchByKey         string
	SearchByValue       string
	SearchByHeaderKey   string
	SearchByHeaderValue string
}

// Search searches a topic's data.
// shortcut: result is untyped because the response shape is unconfirmed (maybe SSE); type it in #8.
func (c *Client) Search(topic string, p SearchParams) (any, error) {
	q := url.Values{}
	q.Set("partition", strconv.Itoa(p.Partition))
	for key, val := range map[string]string{
		"after":               p.After,
		"sort":                p.Sort,
		"timestamp":           p.Timestamp,
		"searchByKey":         p.SearchByKey,
		"searchByValue":       p.SearchByValue,
		"searchByHeaderKey":   p.SearchByHeaderKey,
		"searchByHeaderValue": p.SearchByHeaderValue,
	} {
		if val != "" {
			q.Set(key, val)
		}
	}
	var data any
	err := c.get(c.topicPath(topic, "data/search")+"?"+q.Encode(), &data)
	return data, err
}

func (c *Client) topicPath(topic, rest string) string {
	return fmt.Sprintf("%s/api/%s/topic/%s/%s", c.BaseURL, url.PathEscape(c.Cluster), url.PathEscape(topic), rest)
}

func (c *Client) get(rawURL string, out any) error {
	return c.getCtx(context.Background(), rawURL, out)
}

func (c *Client) getCtx(ctx context.Context, rawURL string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.AddCookie(&http.Cookie{Name: "JWT", Value: c.Token})
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return &transportError{err}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("%s: %s", resp.Status, msg)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// getRetry retries transport errors (TLS resets under load); HTTP errors fail at once.
func (c *Client) getRetry(ctx context.Context, rawURL string, out any) error {
	var err error
	for try := 1; try <= 3; try++ {
		var te *transportError
		if err = c.getCtx(ctx, rawURL, out); !errors.As(err, &te) || ctx.Err() != nil {
			return err
		}
		select {
		case <-time.After(time.Duration(try) * c.Backoff):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return err
}

type transportError struct{ error }

// Partitions returns the partition ids of a topic.
func (c *Client) Partitions(topic string) ([]int, error) {
	var parts []struct {
		ID int `json:"id"`
	}
	if err := c.get(c.topicPath(topic, "partitions"), &parts); err != nil {
		return nil, err
	}
	ids := make([]int, len(parts))
	for i, p := range parts {
		ids[i] = p.ID
	}
	return ids, nil
}

type Record struct {
	Partition int    `json:"partition"`
	Offset    int64  `json:"offset"`
	Value     string `json:"value"` // JSON text for Avro/JSON topics
}

// Records calls fn for every record of one partition from timestamp (RFC3339) on,
// following the server's paging links. contains is a server-side substring match on the value.
func (c *Client) Records(ctx context.Context, topic string, partition int, timestamp, contains string, fn func(Record) error) error {
	q := url.Values{"partition": {strconv.Itoa(partition)}, "timestamp": {timestamp}}
	if contains != "" {
		q.Set("searchByValue", contains)
	}
	next := "/api/" + url.PathEscape(c.Cluster) + "/topic/" + url.PathEscape(topic) + "/data?" + q.Encode()
	for next != "" {
		var page struct {
			Results []Record `json:"results"`
			After   string   `json:"after"`
		}
		if err := c.getRetry(ctx, c.BaseURL+next, &page); err != nil {
			return err
		}
		for _, r := range page.Results {
			if err := fn(r); err != nil {
				return err
			}
		}
		if len(page.Results) == 0 {
			return nil
		}
		next = page.After
	}
	return nil
}
