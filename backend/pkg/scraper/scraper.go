package scraper

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	neturl "net/url"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"
)

type Scraper struct {
	client  *http.Client
	limiter <-chan time.Time
	referer string
}

func New(requestInterval time.Duration) *Scraper {
	jar, _ := cookiejar.New(nil)
	return &Scraper{
		client:  &http.Client{Timeout: 15 * time.Second, Jar: jar},
		limiter: time.Tick(requestInterval),
	}
}

func NewWithReferer(requestInterval time.Duration, referer string) *Scraper {
	s := New(requestInterval)
	s.referer = referer
	return s
}

func (s *Scraper) FetchDoc(ctx context.Context, url string) (*goquery.Document, error) {
	return s.FetchDocEncoding(ctx, url, "")
}

func (s *Scraper) FetchDocEncoding(ctx context.Context, url string, encoding string) (*goquery.Document, error) {
	resp, err := s.do(ctx, http.MethodGet, url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var reader io.Reader = resp.Body
	if enc := strings.ToLower(encoding); enc == "gbk" || enc == "gb2312" || enc == "gb18030" {
		reader = transform.NewReader(reader, simplifiedchinese.GBK.NewDecoder())
	}

	return goquery.NewDocumentFromReader(reader)
}

func (s *Scraper) Head(ctx context.Context, url string) (int, error) {
	resp, err := s.do(ctx, http.MethodHead, url)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

func (s *Scraper) FetchDocRetry(ctx context.Context, url string, maxRetries int) (*goquery.Document, error) {
	var lastErr error
	for attempt := range maxRetries {
		doc, err := s.FetchDoc(ctx, url)
		if err == nil {
			return doc, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		time.Sleep(time.Duration(attempt+1) * 2 * time.Second)
	}
	return nil, fmt.Errorf("after %d retries: %w", maxRetries, lastErr)
}

func (s *Scraper) PostForm(ctx context.Context, url string, data map[string]string) (*goquery.Document, error) {
	vals := make(neturl.Values, len(data))
	for k, v := range data {
		vals.Set(k, v)
	}

	resp, err := s.doReq(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(vals.Encode()))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return req, nil
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return goquery.NewDocumentFromReader(resp.Body)
}

func (s *Scraper) PostMultipart(ctx context.Context, url string, data map[string]string) (*goquery.Document, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, v := range data {
		w.WriteField(k, v)
	}
	w.Close()

	resp, err := s.doReq(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, &buf)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", w.FormDataContentType())
		return req, nil
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return goquery.NewDocumentFromReader(resp.Body)
}

func (s *Scraper) PostFormRaw(ctx context.Context, url string, data map[string]string) ([]byte, error) {
	vals := make(neturl.Values, len(data))
	for k, v := range data {
		vals.Set(k, v)
	}

	resp, err := s.doReq(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(vals.Encode()))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return req, nil
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

func (s *Scraper) do(ctx context.Context, method, url string) (*http.Response, error) {
	return s.doReq(ctx, func() (*http.Request, error) {
		return http.NewRequestWithContext(ctx, method, url, nil)
	})
}

func (s *Scraper) doReq(ctx context.Context, buildReq func() (*http.Request, error)) (*http.Response, error) {
	select {
	case <-s.limiter:
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	req, err := buildReq()
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36")
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "text/html,application/xhtml+xml")
	}
	if s.referer != "" && req.Header.Get("Referer") == "" {
		req.Header.Set("Referer", s.referer)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("HTTP %d for %s", resp.StatusCode, req.URL.String())
	}

	return resp, nil
}

// FetchDocHeaders fetches url with extra request headers on top of the defaults
// (User-Agent, Accept, Referer). It exists for sites that need a session
// Cookie header — the value is a secret and is never logged here or by the
// caller.
func (s *Scraper) FetchDocHeaders(ctx context.Context, url string, headers map[string]string) (*goquery.Document, error) {
	resp, err := s.doReq(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		return req, nil
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	return goquery.NewDocumentFromReader(resp.Body)
}

// Response is a raw HTTP response: the headers the caller must look at and the
// full body. It exists for replies that are not HTML pages — a file download
// is identified by its Content-Disposition, not by its markup.
type Response struct {
	Header http.Header
	Body   []byte
}

// PostFormHeaders POSTs an application/x-www-form-urlencoded body with extra
// request headers (a session Cookie: a secret, never logged here or by the
// caller) and returns the raw response. Unlike PostForm it keeps repeated form
// keys (`download[]=1&download[]=2`) and the response headers.
func (s *Scraper) PostFormHeaders(ctx context.Context, url string, form neturl.Values, headers map[string]string) (*Response, error) {
	body := form.Encode()
	resp, err := s.doReq(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		return req, nil
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response from %s: %w", url, err)
	}
	return &Response{Header: resp.Header, Body: raw}, nil
}
