/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package stream

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"github.com/codera1ex/crispy-music/internal/config"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultRequestTimeout = 4 * time.Second
	apiRequestTimeout     = 1800 * time.Millisecond
	mediaDownloadTimeout  = 30 * time.Second
	defaultConnectTimeout = 3 * time.Second
	maxRetries            = 1
	initialBackoff        = 250 * time.Millisecond
)

var client = &http.Client{
	Timeout: mediaDownloadTimeout,
	Transport: &http.Transport{
		TLSHandshakeTimeout: defaultConnectTimeout,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
		},

		ResponseHeaderTimeout: defaultRequestTimeout,
		ExpectContinueTimeout: 1 * time.Second,
		DialContext: (&net.Dialer{
			Timeout:   defaultConnectTimeout,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		IdleConnTimeout:     90 * time.Second,
		MaxIdleConns:        200,
		MaxIdleConnsPerHost: 64,
		MaxConnsPerHost:     100,
		DisableCompression:  false,
		ForceAttemptHTTP2:   true,
	},
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 2 {
			return fmt.Errorf("too many redirects (%d)", len(via))
		}
		return nil
	},
}

// sendRequest performs an HTTP request with a given context, method, URL, body, and headers.
func sendRequest(method, fullURL string, body io.Reader, headers map[string]string) (*http.Response, error) {
	baseReq, err := http.NewRequest(method, fullURL, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create base request: %w", err)
	}

	baseReq.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/91.0.4472.124 Safari/537.36")
	baseReq.Header.Set("Accept", "*/*")

	for k, v := range headers {
		baseReq.Header.Set(k, v)
	}

	var resp *http.Response
	var reqErr error
	backoff := initialBackoff

	for attempt := range maxRetries {
		if attempt > 0 {
			time.Sleep(backoff)
			backoff *= 2
		}

		reqTimeout := defaultRequestTimeout
		if strings.Contains(fullURL, "/api/") && !strings.Contains(fullURL, "googlevideo.com") {
			reqTimeout = apiRequestTimeout
		} else {
			reqTimeout = mediaDownloadTimeout
		}
		ctx, cancel := context.WithTimeout(context.Background(), reqTimeout)
		req, err := http.NewRequestWithContext(ctx, method, fullURL, body)
		if err != nil {
			cancel()
			reqErr = err
			break
		}
		req.Header = baseReq.Header.Clone()

		resp, reqErr = client.Do(req)
		if reqErr == nil {
			if resp.StatusCode < 500 {
				resp.Body = &cancelOnClose{ReadCloser: resp.Body, cancel: cancel}
				return resp, nil
			}
			cancel()
			if err = resp.Body.Close(); err != nil {
				slog.Info("failed to close response body", "error", err)
			}
			reqErr = fmt.Errorf("unexpected status code: %d", resp.StatusCode)
			if resp.StatusCode >= 500 {
				reqErr = fmt.Errorf("%w: HTTP %d", ErrAPIUpstreamUnavailable, resp.StatusCode)
			}
		} else {
			cancel()
			if isTemporaryError(reqErr) {
				slog.Info("Temporary error on", "attempt", attempt+1, "maxRetries", maxRetries, "error", reqErr)
				continue
			}
			break // Do not retry on permanent errors
		}
	}

	if reqErr == nil {
		reqErr = fmt.Errorf("request failed after %d attempts", maxRetries)
	}

	errMsg := maskSensitiveInfo(reqErr.Error())
	if errors.Is(reqErr, context.DeadlineExceeded) || (isTemporaryError(reqErr) && isTimeoutError(reqErr)) {
		return nil, fmt.Errorf("%w: %s", ErrAPIRequestTimeout, errMsg)
	}
	if errors.Is(reqErr, ErrAPIUpstreamUnavailable) {
		return nil, fmt.Errorf("%w: %s", ErrAPIUpstreamUnavailable, errMsg)
	}
	return nil, fmt.Errorf("request failed: %s", errMsg)
}

func isTimeoutError(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// maskSensitiveInfo removes the API key from error messages.
func maskSensitiveInfo(msg string) string {
	if config.ApiKey == "" {
		return msg
	}
	return strings.ReplaceAll(msg, config.ApiKey, "REDACTED")
}

// isTemporaryError determines if an error is temporary and thus worth retrying.
func isTemporaryError(err error) bool {
	if netErr, ok := errors.AsType[net.Error](err); ok {
		return netErr.Timeout() || netErr.Temporary()
	}
	return false
}

// generateUniqueName creates a pseudo-random filename using a combination of the current timestamp and a random number.
func generateUniqueName(ext string) string {
	n, _ := rand.Int(rand.Reader, big.NewInt(99999))
	return fmt.Sprintf("%d_%05d%s", time.Now().UnixNano(), n.Int64(), ext)
}

// determineFilename safely determines a valid filename for a download.
func determineFilename(urlStr, contentDisp string) string {
	if filename := extractFilename(contentDisp); filename != "" {
		return filepath.Join(config.DownloadsDir, sanitizeFilename(filename))
	}

	if parsedURL, err := url.Parse(urlStr); err == nil {
		filename := path.Base(parsedURL.Path)
		if filename != "" && filename != "/" && !strings.Contains(filename, "?") {
			return filepath.Join(config.DownloadsDir, sanitizeFilename(filename))
		}
	}

	return filepath.Join(config.DownloadsDir, generateUniqueName(".tmp"))
}

// writeToFile writes data from an io.Reader to a specified file.
func writeToFile(filename string, data io.Reader) error {
	out, err := os.Create(filename)
	if err != nil {
		return fmt.Errorf("failed to create the file: %w", err)
	}
	defer func(out *os.File) {
		_ = out.Close()
	}(out)

	if _, err := io.Copy(out, data); err != nil {
		return fmt.Errorf("failed to write to the file: %w", err)
	}

	return nil
}

// downloadFile downloads a file from a URL and saves it to a local path.
func downloadFile(urlStr, fileName string, overwrite bool) (string, error) {
	if urlStr == "" {
		return "", errors.New("an empty URL was provided")
	}

	ctx, cancel := context.WithTimeout(context.Background(), downloadTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return "", fmt.Errorf("failed to create the request: %w", err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("the request failed: %w", err)
	}
	defer func(Body io.ReadCloser) {
		_ = Body.Close()
	}(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("unexpected status code received: %d", resp.StatusCode)
	}

	if fileName == "" {
		fileName = determineFilename(urlStr, resp.Header.Get("Content-Disposition"))
	}

	if !overwrite {
		if _, err = os.Stat(fileName); err == nil {
			return fileName, nil // File already exists, no need to download again.
		}
	}

	if err = os.MkdirAll(filepath.Dir(fileName), defaultDownloadDirPerm); err != nil {
		return "", fmt.Errorf("failed to create the directory: %w", err)
	}

	tempPath := fileName + ".part"
	removeTemp := true
	defer func() {
		if removeTemp {
			_ = os.Remove(tempPath)
		}
	}()
	out, err := os.Create(tempPath)
	if err != nil {
		return "", fmt.Errorf("failed to create the temporary file: %w", err)
	}
	written, copyErr := io.Copy(out, resp.Body)
	closeErr := out.Close()
	if copyErr != nil {
		return "", fmt.Errorf("failed to write the file: %w", copyErr)
	}
	if closeErr != nil {
		return "", fmt.Errorf("failed to close the temporary file: %w", closeErr)
	}
	if resp.ContentLength > 0 && written < resp.ContentLength {
		return "", fmt.Errorf("truncated media download: received %d of %d bytes", written, resp.ContentLength)
	}
	if err := validateDownloadedMedia(tempPath, written, resp.Header.Get("Content-Type")); err != nil {
		return "", err
	}

	if err = os.Rename(tempPath, fileName); err != nil {
		return "", fmt.Errorf("failed to rename the temporary file: %w", err)
	}
	removeTemp = false

	return fileName, nil
}

var minDownloadedMediaBytes int64 = 10 * 1024

func validateDownloadedMedia(filename string, size int64, contentType string) error {
	if size < minDownloadedMediaBytes {
		return fmt.Errorf("media download is too small: %d bytes", size)
	}
	lowerType := strings.ToLower(contentType)
	if strings.Contains(lowerType, "text/html") || strings.Contains(lowerType, "application/json") {
		return fmt.Errorf("media endpoint returned non-media content type %q", contentType)
	}
	f, err := os.Open(filename)
	if err != nil {
		return err
	}
	defer f.Close()
	header := make([]byte, 16)
	n, err := io.ReadFull(f, header)
	if errors.Is(err, io.EOF) || n == 0 {
		return errors.New("downloaded file is empty")
	}
	if err != nil && err != io.ErrUnexpectedEOF {
		return err
	}
	header = header[:n]
	trimmed := bytes.TrimSpace(header)
	lower := bytes.ToLower(trimmed)
	if bytes.HasPrefix(lower, []byte("<!doctype")) || bytes.HasPrefix(lower, []byte("<html")) || bytes.HasPrefix(trimmed, []byte("{")) || bytes.HasPrefix(trimmed, []byte("[")) {
		return errors.New("media endpoint returned HTML or JSON content")
	}
	box := ""
	if len(header) >= 8 {
		box = string(header[4:8])
	}
	valid := box == "ftyp" || box == "styp" || box == "moov"
	valid = valid || bytes.HasPrefix(header, []byte{0x1a, 0x45, 0xdf, 0xa3})
	valid = valid || bytes.HasPrefix(header, []byte("ID3"))
	valid = valid || (len(header) >= 2 && header[0] == 0xff && header[1]&0xe0 == 0xe0)
	valid = valid || bytes.HasPrefix(header, []byte("OggS")) || bytes.HasPrefix(header, []byte("fLaC"))
	valid = valid || (len(header) >= 12 && bytes.HasPrefix(header, []byte("RIFF")) && string(header[8:12]) == "WAVE")
	if !valid {
		return errors.New("downloaded file does not have a recognized audio/container signature")
	}
	return nil
}

// cancelOnClose cancels the request context after the response body is closed.
type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c *cancelOnClose) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}
