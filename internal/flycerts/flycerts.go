// Package flycerts implements customdomain.CertIssuer on Fly.io's GraphQL API
// (https://api.fly.io/graphql). It never logs or returns the API token.
package flycerts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"aumkeeper/internal/customdomain"
)

var _ customdomain.CertIssuer = (*Client)(nil)

// DefaultEndpoint is Fly's GraphQL API.
const DefaultEndpoint = "https://api.fly.io/graphql"

const (
	defaultTimeout = 10 * time.Second
	maxAttempts    = 3
)

// Client talks to Fly's GraphQL API for one app.
type Client struct {
	app      string
	token    string
	http     *http.Client
	endpoint string
	backoff  time.Duration
}

// New returns a Client for appName. A nil httpClient gets a 10s timeout.
func New(appName, token string, httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultTimeout}
	}
	return &Client{app: appName, token: token, http: httpClient, endpoint: DefaultEndpoint, backoff: 300 * time.Millisecond}
}

type gqlError struct {
	Message string `json:"message"`
}

type gqlResponse struct {
	Data   json.RawMessage `json:"data"`
	Errors []gqlError      `json:"errors"`
}

// do sends one GraphQL request, retrying 5xx and network errors with backoff.
func (c *Client) do(ctx context.Context, query string, vars map[string]any) (json.RawMessage, error) {
	body, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return nil, err
	}
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(c.backoff << (attempt - 1)):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
		if err != nil {
			return nil, errors.New("flycerts: build request failed")
		}
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := c.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// url.Error text can echo the URL; the token is only in a header,
			// but keep the message generic anyway.
			lastErr = errors.New("flycerts: request failed")
			continue
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("flycerts: fly returned HTTP %d", resp.StatusCode)
			continue
		}
		if rerr != nil {
			lastErr = errors.New("flycerts: read response failed")
			continue
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return nil, fmt.Errorf("flycerts: fly rejected credentials (HTTP %d)", resp.StatusCode)
		}
		var out gqlResponse
		if err := json.Unmarshal(raw, &out); err != nil {
			if resp.StatusCode >= 400 {
				return nil, fmt.Errorf("flycerts: fly returned HTTP %d", resp.StatusCode)
			}
			return nil, errors.New("flycerts: invalid response from fly")
		}
		if len(out.Errors) > 0 {
			msgs := make([]string, len(out.Errors))
			for i, e := range out.Errors {
				msgs[i] = e.Message
			}
			return out.Data, &apiError{msg: strings.Join(msgs, "; ")}
		}
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("flycerts: fly returned HTTP %d", resp.StatusCode)
		}
		return out.Data, nil
	}
	return nil, lastErr
}

type apiError struct{ msg string }

func (e *apiError) Error() string { return "flycerts: " + e.msg }

func hasMsg(err error, sub string) bool {
	var ae *apiError
	return errors.As(err, &ae) && strings.Contains(strings.ToLower(ae.msg), sub)
}

const addMutation = `mutation($appId: ID!, $hostname: String!) {
  addCertificate(appId: $appId, hostname: $hostname) { certificate { id hostname } }
}`

const certQuery = `query($name: String!, $hostname: String!) {
  app(name: $name) { certificate(hostname: $hostname) { id clientStatus configured issued { nodes { type } } } }
}`

const deleteMutation = `mutation($appId: ID!, $hostname: String!) {
  deleteCertificate(appId: $appId, hostname: $hostname) { app { name } }
}`

type certInfo struct {
	ID           string `json:"id"`
	ClientStatus string `json:"clientStatus"`
	Configured   bool   `json:"configured"`
	Issued       struct {
		Nodes []struct {
			Type string `json:"type"`
		} `json:"nodes"`
	} `json:"issued"`
}

func (c *Client) lookup(ctx context.Context, hostname string) (*certInfo, error) {
	data, err := c.do(ctx, certQuery, map[string]any{"name": c.app, "hostname": hostname})
	if err != nil {
		return nil, err
	}
	var d struct {
		App *struct {
			Certificate *certInfo `json:"certificate"`
		} `json:"app"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return nil, errors.New("flycerts: invalid response from fly")
	}
	if d.App == nil {
		return nil, errors.New("flycerts: fly app not found")
	}
	return d.App.Certificate, nil
}

// Add requests a certificate for hostname. Adding one that already exists
// succeeds and returns the existing certificate's ID.
func (c *Client) Add(ctx context.Context, hostname string) (string, error) {
	data, err := c.do(ctx, addMutation, map[string]any{"appId": c.app, "hostname": hostname})
	if err != nil {
		if hasMsg(err, "already exists") {
			info, lerr := c.lookup(ctx, hostname)
			if lerr != nil {
				return "", lerr
			}
			if info == nil {
				return "", nil
			}
			return info.ID, nil
		}
		return "", err
	}
	var d struct {
		AddCertificate struct {
			Certificate struct {
				ID string `json:"id"`
			} `json:"certificate"`
		} `json:"addCertificate"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return "", errors.New("flycerts: invalid response from fly")
	}
	return d.AddCertificate.Certificate.ID, nil
}

// Status reports whether hostname's certificate is configured and issued.
func (c *Client) Status(ctx context.Context, hostname string) (customdomain.CertStatus, error) {
	info, err := c.lookup(ctx, hostname)
	if err != nil {
		return customdomain.CertStatus{}, err
	}
	if info == nil {
		return customdomain.CertStatus{Detail: "no certificate requested for this hostname"}, nil
	}
	if info.Configured && len(info.Issued.Nodes) > 0 {
		return customdomain.CertStatus{Issued: true}, nil
	}
	detail := "waiting for DNS to point at AumKeeper"
	if info.Configured {
		detail = "DNS is correct; certificate is being issued"
	}
	if info.ClientStatus != "" {
		detail += " (" + info.ClientStatus + ")"
	}
	return customdomain.CertStatus{Detail: detail}, nil
}

// Delete removes hostname's certificate. A missing certificate is success.
func (c *Client) Delete(ctx context.Context, hostname string) error {
	_, err := c.do(ctx, deleteMutation, map[string]any{"appId": c.app, "hostname": hostname})
	if err != nil && hasMsg(err, "not found") {
		return nil
	}
	return err
}

// DNSRecord is one record a shop owner must create at their DNS host.
type DNSRecord struct {
	Type  string // CNAME, A or AAAA
	Name  string // hostname the record is created on
	Value string
}

// RequiredRecords lists the DNS records that point hostname at the Fly app.
// A subdomain gets a CNAME to <app>.fly.dev. An apex (registrable root, e.g.
// example.com) cannot hold a CNAME, so it gets A/AAAA records for the app's
// IPs, which the caller supplies (IPv4 and IPv6 are told apart by ':').
// A hostname with three or more labels is treated as a subdomain; owners on
// two-part public suffixes such as example.co.uk should pass apex explicitly.
func RequiredRecords(app, hostname string, ips []string, apex bool) []DNSRecord {
	if !apex {
		return []DNSRecord{{Type: "CNAME", Name: hostname, Value: app + ".fly.dev"}}
	}
	var out []DNSRecord
	for _, ip := range ips {
		t := "A"
		if strings.Contains(ip, ":") {
			t = "AAAA"
		}
		out = append(out, DNSRecord{Type: t, Name: hostname, Value: ip})
	}
	return out
}

// IsApex guesses whether hostname is a two-label apex like example.com.
func IsApex(hostname string) bool { return strings.Count(hostname, ".") == 1 }
