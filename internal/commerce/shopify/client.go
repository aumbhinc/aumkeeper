package shopify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"time"
)

var shopPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}\.myshopify\.com$`)

type Client struct {
	shop   string
	token  string
	client *http.Client
}

func NewClient(shop, token string) (*Client, error) {
	if !shopPattern.MatchString(shop) || token == "" {
		return nil, errors.New("invalid Shopify connection")
	}
	return &Client{
		shop:  shop,
		token: token,
		client: &http.Client{
			Timeout: 20 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

type Product struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type Page struct {
	Nodes    []Product `json:"nodes"`
	PageInfo struct {
		HasNextPage bool   `json:"hasNextPage"`
		EndCursor   string `json:"endCursor"`
	} `json:"pageInfo"`
}

func (c *Client) Products(ctx context.Context, cursor *string) (Page, error) {
	const query = `query Products($after: String) { products(first: 50, after: $after) { nodes { id title } pageInfo { hasNextPage endCursor } } }`
	body, err := json.Marshal(map[string]any{"query": query, "variables": map[string]any{"after": cursor}})
	if err != nil {
		return Page{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+c.shop+"/admin/api/2026-10/graphql.json", bytes.NewReader(body))
	if err != nil {
		return Page{}, errors.New("invalid Shopify request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Shopify-Access-Token", c.token)
	resp, err := c.client.Do(req)
	if err != nil {
		return Page{}, errors.New("shopify: request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Page{}, errors.New("shopify: returned unsuccessful status")
	}
	var result struct {
		Data struct {
			Products *Page `json:"products"`
		} `json:"data"`
		Errors []json.RawMessage `json:"errors"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&result); err != nil || len(result.Errors) != 0 || result.Data.Products == nil {
		return Page{}, errors.New("invalid Shopify product response")
	}
	page := *result.Data.Products
	if page.PageInfo.HasNextPage && page.PageInfo.EndCursor == "" {
		return Page{}, errors.New("missing Shopify pagination cursor")
	}
	return page, nil
}
