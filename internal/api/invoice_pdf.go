package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/beatinaniwa/mf-cli/internal/auth"
)

func (c Client) DownloadBillingPDF(ctx context.Context, id string, dst io.Writer) error {
	c.httpClient = &http.Client{
		Timeout:       c.httpClient.Timeout,
		Transport:     c.httpClient.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return fmt.Errorf("unexpected invoice redirect") },
	}
	data, err := c.GetBilling(ctx, id)
	if err != nil {
		var requestErr *url.Error
		if errors.As(err, &requestErr) {
			return fmt.Errorf("invoice request failed before PDF download")
		}
		return err
	}
	var billing struct {
		URL string `json:"pdf_url"`
	}
	if err := json.Unmarshal(data, &billing); err != nil {
		return fmt.Errorf("decoding invoice: %w", err)
	}
	if strings.TrimSpace(billing.URL) == "" {
		return fmt.Errorf("cannot download PDF: invoice has no pdf_url")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, billing.URL, nil)
	if err != nil || req.URL.User != nil || req.URL.Host == "" {
		return fmt.Errorf("invalid invoice pdf_url")
	}
	allowHTTP := strings.HasPrefix(c.baseURL, "http://") && req.URL.Scheme == "http"
	if req.URL.Scheme != "https" && !allowHTTP {
		return fmt.Errorf("invalid invoice pdf_url")
	}
	if req.URL.Scheme+"://"+req.URL.Host == c.baseURL {
		token, err := auth.GetValidToken(c.cfg)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token.AccessToken)
	}
	pdfClient := http.Client{Timeout: c.httpClient.Timeout, Transport: c.httpClient.Transport, CheckRedirect: checkPDFRedirect}
	resp, err := pdfClient.Do(req)
	if err != nil {
		return fmt.Errorf("invoice PDF download failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("invoice PDF download: HTTP %d", resp.StatusCode)
	}
	if _, err := io.Copy(dst, resp.Body); err != nil {
		return fmt.Errorf("saving invoice PDF: %w", err)
	}
	return nil
}

func checkPDFRedirect(next *http.Request, via []*http.Request) error {
	if len(via) >= 10 || next.URL.User != nil || (via[len(via)-1].URL.Scheme == "https" && next.URL.Scheme != "https") {
		return fmt.Errorf("invalid PDF redirect")
	}
	next.Header.Del("Authorization")
	next.Header.Del("Referer")
	return nil
}
