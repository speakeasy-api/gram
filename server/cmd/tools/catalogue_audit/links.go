package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/speakeasy-api/gram/server/internal/guardian"
)

type linkStatus int

const (
	// linkOK resolved on the same site.
	linkOK linkStatus = iota
	// linkBroken returned 404 or 410, directly or after redirects.
	linkBroken
	// linkMoved redirected to a different site.
	linkMoved
	// linkUnverified could not be checked: a network error, a timeout, or a
	// status such as 403 or 503 that bot protection and outages also return.
	// Reported in the job summary only, never ticketed.
	linkUnverified
)

type linkResult struct {
	URL    string
	Status linkStatus
	Code   int
	Final  string
	Detail string
}

const (
	linkConcurrency = 8
	linkTimeout     = 20 * time.Second
	userAgent       = "Speakeasy-Catalogue-Audit/1 (+https://github.com/speakeasy-api/aicp)"
)

// linkChecker fetches each link once, letting the client follow redirects,
// and judges the final response and the URL it came from.
type linkChecker struct {
	client *guardian.HTTPClient
}

func newLinkChecker(policy *guardian.Policy) *linkChecker {
	client := policy.Client()
	client.Timeout = linkTimeout
	return &linkChecker{client: client}
}

func (c *linkChecker) checkAll(ctx context.Context, urls []string) map[string]linkResult {
	results := make(map[string]linkResult, len(urls))
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, linkConcurrency)
	for _, u := range urls {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			r := c.check(ctx, u)
			mu.Lock()
			results[u] = r
			mu.Unlock()
		}()
	}
	wg.Wait()
	return results
}

func (c *linkChecker) check(ctx context.Context, raw string) linkResult {
	start, err := url.Parse(raw)
	if err != nil {
		return linkResult{URL: raw, Status: linkUnverified, Code: 0, Final: raw, Detail: "not a valid URL"}
	}
	code, final, err := c.fetch(ctx, raw)
	if err != nil {
		return linkResult{URL: raw, Status: linkUnverified, Code: 0, Final: raw, Detail: err.Error()}
	}
	return classify(raw, start, final, code)
}

// classify decides what a link's final response means. A page that is gone
// is broken wherever it ended up; a page that resolves is moved only when it
// landed on another site.
func classify(raw string, start, final *url.URL, code int) linkResult {
	r := linkResult{URL: raw, Status: linkUnverified, Code: code, Final: final.String(), Detail: fmt.Sprintf("status %d", code)}
	switch {
	case code == http.StatusNotFound || code == http.StatusGone:
		r.Status = linkBroken
	case code >= 200 && code < 300:
		r.Status = linkOK
		if site(start.Hostname()) != site(final.Hostname()) {
			r.Status = linkMoved
		}
	}
	return r
}

// fetch returns the final status and the URL of the request that produced
// it, after any redirects.
func (c *linkChecker) fetch(ctx context.Context, target string) (int, *url.URL, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
	resp, err := c.client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("fetch: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return resp.StatusCode, resp.Request.URL, nil
}
