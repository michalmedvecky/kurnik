/*
Copyright 2026 The kurnik authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package proxmox is the tenant operator's client for the Proxmox VE API.
// Every request that changes something passes the Guard first: the client
// cannot touch an object that does not belong to its installation.
package proxmox

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client calls the Proxmox VE API with one API token.
type Client struct {
	BaseURL string // https://host:8006
	TokenID string // user@realm!name
	Secret  string
	Guard   *Guard
	HTTP    *http.Client
}

// APIError is a non-2xx answer from Proxmox.
type APIError struct {
	Method, Path string
	Status       int
	Message      string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("proxmox %s %s: %d %s", e.Method, e.Path, e.Status, strings.TrimSpace(e.Message))
}

// IsNotFound tells whether err says the object does not exist.
func IsNotFound(err error) bool {
	var ae *APIError
	if !errors.As(err, &ae) {
		return false
	}
	if ae.Status == http.StatusNotFound {
		return true
	}
	m := strings.ToLower(ae.Message)
	return (ae.Status == http.StatusInternalServerError || ae.Status == http.StatusBadRequest) &&
		(strings.Contains(m, "does not exist") || strings.Contains(m, "no such") ||
			strings.Contains(m, "not found") || strings.Contains(m, "could not find"))
}

// IsForbidden tells whether Proxmox refused the request for missing privileges.
func IsForbidden(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && (ae.Status == http.StatusForbidden || ae.Status == http.StatusUnauthorized)
}

// NewClient returns a client. caPEM empty means the system trust store;
// insecure skips verification and exists for test systems with self-signed
// certificates only.
func NewClient(baseURL, tokenID, secret string, caPEM []byte, insecure bool, guard *Guard) (*Client, error) {
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if len(caPEM) > 0 {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(caPEM) {
			return nil, errors.New("caBundle holds no PEM certificate")
		}
		tlsCfg.RootCAs = pool
	}
	if insecure {
		tlsCfg.InsecureSkipVerify = true //nolint:gosec // explicit opt-in for test systems
	}
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		TokenID: tokenID,
		Secret:  secret,
		Guard:   guard,
		HTTP:    &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{TLSClientConfig: tlsCfg}},
	}, nil
}

// Get reads path into out (the "data" member of the answer).
func (c *Client) Get(ctx context.Context, path string, query url.Values, out any) error {
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	return c.do(ctx, http.MethodGet, path, nil, out)
}

// Post, Put and Delete change something; the Guard decides first.
func (c *Client) Post(ctx context.Context, path string, params url.Values, out any) error {
	return c.change(ctx, http.MethodPost, path, params, out)
}

// Put changes an object.
func (c *Client) Put(ctx context.Context, path string, params url.Values, out any) error {
	return c.change(ctx, http.MethodPut, path, params, out)
}

// Delete removes an object.
func (c *Client) Delete(ctx context.Context, path string, params url.Values, out any) error {
	return c.change(ctx, http.MethodDelete, path, params, out)
}

func (c *Client) change(ctx context.Context, method, path string, params url.Values, out any) error {
	if c.Guard == nil {
		return errors.New("proxmox client without a guard refuses every change")
	}
	if err := c.Guard.Check(method, path, params); err != nil {
		return err
	}
	if method == http.MethodDelete && len(params) > 0 {
		return c.do(ctx, method, path+"?"+params.Encode(), nil, out)
	}
	return c.do(ctx, method, path, params, out)
}

func (c *Client) do(ctx context.Context, method, path string, form url.Values, out any) error {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+"/api2/json"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "PVEAPIToken="+c.TokenID+"="+c.Secret)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("proxmox %s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		msg := resp.Status
		var env struct {
			Message string            `json:"message"`
			Errors  map[string]string `json:"errors"`
		}
		if json.Unmarshal(raw, &env) == nil {
			if env.Message != "" {
				msg = env.Message
			}
			for k, v := range env.Errors {
				msg += fmt.Sprintf("; %s: %s", k, v)
			}
		}
		return &APIError{Method: method, Path: path, Status: resp.StatusCode, Message: msg}
	}
	if out == nil {
		return nil
	}
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("proxmox %s %s: decoding answer: %w", method, path, err)
	}
	if len(env.Data) == 0 || string(env.Data) == "null" {
		return nil
	}
	return json.Unmarshal(env.Data, out)
}

// WaitTask waits for a task (UPID) to end and returns its error, if any.
func (c *Client) WaitTask(ctx context.Context, upid string) error {
	parts := strings.Split(upid, ":")
	if len(parts) < 2 {
		return fmt.Errorf("not a task ID: %q", upid)
	}
	node := parts[1]
	for {
		var st struct {
			Status     string `json:"status"`
			ExitStatus string `json:"exitstatus"`
		}
		if err := c.Get(ctx, "/nodes/"+node+"/tasks/"+url.PathEscape(upid)+"/status", nil, &st); err != nil {
			return err
		}
		if st.Status == "stopped" {
			if st.ExitStatus != "OK" {
				return fmt.Errorf("proxmox task %s failed: %s", upid, st.ExitStatus)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}
