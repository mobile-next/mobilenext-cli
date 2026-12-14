package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var (
	// ErrUnsupportedFile is returned for anything but an .apk or .ipa.
	ErrUnsupportedFile = errors.New("only .apk and .ipa files can be uploaded")
	// ErrNotRegularFile is returned for a directory, pipe or device.
	ErrNotRegularFile = errors.New("not a regular file")
	// ErrChecksum means the downloaded bytes are not the stored file.
	ErrChecksum = errors.New("downloaded bytes do not match the file's SHA-256")
	// ErrStorage is a refusal from object storage, outside the API.
	ErrStorage = errors.New("storage refused the transfer")
	// ErrFileRejected means the server stored the bytes but found the file unusable.
	ErrFileRejected = errors.New("the server rejected the file")
	// ErrNotReady means the file did not finish processing.
	ErrNotReady = errors.New("the file is not ready")
	// ErrIncomplete means fewer or more bytes arrived than the file has.
	ErrIncomplete = errors.New("the download is incomplete")
	// ErrStalled means a transfer stopped moving.
	ErrStalled = errors.New("the transfer stalled")
	// errTooManyRedirects ends a redirect loop.
	errTooManyRedirects = errors.New("too many redirects")
	// errUnsafeURL guards the presigned URLs the API hands out.
	errUnsafeURL = errors.New("the API returned a transfer URL that is not https")
)

// UploadError is an upload that failed after the server had recorded the file. The record
// takes up storage until the upload is finished, or the server sweeps it.
type UploadError struct {
	FileID string
	Err    error
}

func (e *UploadError) Error() string { return "upload file " + e.FileID + ": " + e.Err.Error() }
func (e *UploadError) Unwrap() error { return e.Err }

// UploadOptions are the optional properties of a new file.
type UploadOptions struct {
	Name string
	// ExpiresIn is in seconds. Zero leaves the server's default.
	ExpiresIn int64
	Build     *FileBuild
	// OnTransfer, when set, is called before the bytes are sent. It is not called when the
	// organization already stores the file.
	OnTransfer func(size int64)
}

type createFileRequest struct {
	Filename  string     `json:"filename"`
	Filesize  int64      `json:"filesize"`
	SHA256    string     `json:"sha256"`
	ExpiresIn int64      `json:"expiresIn,omitempty"`
	Name      string     `json:"name,omitempty"`
	Build     *FileBuild `json:"build,omitempty"`
}

type fileUpload struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

type createFileResult struct {
	File

	Upload *fileUpload `json:"upload"`
}

// UploadFile stores the app at path and returns it once the server has verified it.
// Bytes the organization already stores are not sent again.
func (c *Client) UploadFile(ctx context.Context, path string, opts UploadOptions) (*File, error) {
	filename, err := uploadFilename(path)
	if err != nil {
		return nil, err
	}
	source, size, err := openRegular(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = source.Close() }()

	digest, err := hashFile(ctx, source)
	if err != nil {
		return nil, err
	}

	created := &createFileResult{}
	request := createFileRequest{
		Filename: filename, Filesize: size, SHA256: digest,
		ExpiresIn: opts.ExpiresIn, Name: opts.Name, Build: opts.Build,
	}
	if err := c.do(ctx, http.MethodPost, filesPath, nil, request, created); err != nil {
		return nil, err
	}

	// The presence of upload says whether bytes are needed; the status code does not.
	if created.Upload != nil {
		if opts.OnTransfer != nil {
			opts.OnTransfer(size)
		}
		if err := c.putBytes(ctx, created.Upload, source, size); err != nil {
			return nil, &UploadError{FileID: created.ID, Err: err}
		}
	}
	if created.Status == FileStatusReady {
		return &created.File, nil
	}
	file, err := c.completeFile(ctx, created.ID)
	if err != nil {
		return nil, &UploadError{FileID: created.ID, Err: err}
	}
	return file, nil
}

func (c *Client) completeFile(ctx context.Context, id string) (*File, error) {
	ctx, cancel := context.WithTimeout(ctx, completeTimeout)
	defer cancel()

	file := &File{}
	if err := c.send(ctx, http.MethodPost, filePath(id)+"/complete", nil, nil, file); err != nil {
		return nil, err
	}
	if file.Status == FileStatusReady {
		return file, nil
	}
	if file.FailureReason != nil {
		return nil, fmt.Errorf("%w: %s", ErrFileRejected, *file.FailureReason)
	}
	return nil, fmt.Errorf("%w: status is %s", ErrNotReady, file.Status)
}

// putBytes sends the file to its presigned URL. The URL is the credential there, so the
// API token is not sent.
func (c *Client) putBytes(ctx context.Context, upload *fileUpload, source io.ReadSeeker, size int64) error {
	if _, err := source.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("rewind file: %w", err)
	}
	request := transferRequest{method: upload.Method, url: upload.URL, headers: upload.Headers, body: source, size: size}
	return c.transfer(ctx, request, io.Discard)
}

// DownloadFile writes a file's bytes to w and checks them against its SHA-256.
func (c *Client) DownloadFile(ctx context.Context, file *File, w io.Writer) error {
	digest := sha256.New()
	if err := c.download(ctx, filePath(file.ID)+"/download", io.MultiWriter(w, digest)); err != nil {
		return err
	}
	if hex.EncodeToString(digest.Sum(nil)) != file.SHA256 {
		return ErrChecksum
	}
	return nil
}

// download asks linkPath for a temporary link and writes what it serves to w.
func (c *Client) download(ctx context.Context, linkPath string, w io.Writer) error {
	link := &downloadLink{}
	if err := c.get(ctx, linkPath, nil, link); err != nil {
		return err
	}
	return c.transfer(ctx, transferRequest{method: http.MethodGet, url: link.URL}, w)
}

type transferRequest struct {
	method  string
	url     string
	headers map[string]string
	// body is nil for a download.
	body io.Reader
	size int64
}

// watcher wraps a reader of a transfer, so that a transfer that stops moving is noticed.
type watcher func(source io.Reader, uploading bool) io.Reader

// transfer sends a request to a presigned link and writes the answer to w. How long it may
// take depends on the size of the file, so it only ends when nothing moves any more.
func (c *Client) transfer(ctx context.Context, request transferRequest, w io.Writer) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	watchdog := time.AfterFunc(c.stallTimeout, func() { cancel(ErrStalled) })
	defer watchdog.Stop()
	restart := func() { watchdog.Reset(c.stallTimeout) }
	watch := func(source io.Reader, uploading bool) io.Reader {
		if uploading {
			// What was read is being sent, and the answer is waited for after the last of it.
			return &watchedReader{source: source, before: func() {}, after: restart}
		}
		// Only storage is timed. Whoever takes the bytes, such as a pipe, may be slow.
		return &watchedReader{source: source, before: restart, after: func() { watchdog.Stop() }}
	}

	err := c.exchange(ctx, request, w, watch)
	if errors.Is(context.Cause(ctx), ErrStalled) {
		return fmt.Errorf("%w: nothing moved for %s", ErrStalled, c.stallTimeout)
	}
	return err
}

func (c *Client) exchange(ctx context.Context, request transferRequest, w io.Writer, watch watcher) error {
	target, err := url.Parse(request.url)
	if err != nil || !isSafeTransport(target) {
		return errUnsafeURL
	}
	var body io.Reader
	if request.body != nil {
		body = watch(request.body, true)
	}
	req, err := http.NewRequestWithContext(ctx, request.method, target.String(), body)
	if err != nil {
		return fmt.Errorf("build transfer: %w", err)
	}
	for name, value := range request.headers {
		req.Header.Set(name, value)
	}
	req.Header.Set("User-Agent", c.userAgent)
	// Go takes the length from this field and ignores the header.
	req.ContentLength = request.size

	resp, err := c.storage.Do(req)
	if err != nil {
		// A url.Error prints the URL, and a presigned URL is a credential.
		if urlErr, ok := errors.AsType[*url.Error](err); ok {
			err = urlErr.Err
		}
		return fmt.Errorf("transfer file: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: HTTP %d", ErrStorage, resp.StatusCode)
	}
	if _, err := io.Copy(w, watch(resp.Body, false)); err != nil {
		return fmt.Errorf("transfer file: %w", err)
	}
	return nil
}

// checkStorageRedirect lets a link lead to storage, over https only. The link it came from is
// a credential, so it is not passed on as the referrer.
func checkStorageRedirect(req *http.Request, via []*http.Request) error {
	const maxRedirects = 5
	if len(via) >= maxRedirects {
		return errTooManyRedirects
	}
	// Go repeats a redirected upload as a GET, which would look like it had worked.
	if via[0].Method != http.MethodGet {
		return http.ErrUseLastResponse
	}
	// http to this machine is for local development, and does not follow from https.
	if !isSafeTransport(req.URL) || (via[0].URL.Scheme == schemeHTTPS && req.URL.Scheme != schemeHTTPS) {
		return errUnsafeURL
	}
	req.Header.Del("Referer")
	return nil
}

type watchedReader struct {
	source io.Reader
	before func()
	after  func()
}

func (r *watchedReader) Read(p []byte) (int, error) {
	r.before()
	defer r.after()
	return r.source.Read(p) //nolint:wrapcheck // io.Reader must return io.EOF as it is.
}

// uploadFilename returns path's name with the characters the API refuses replaced.
func uploadFilename(path string) (string, error) {
	name := filepath.Base(path)
	switch strings.ToLower(filepath.Ext(name)) {
	case ".apk", ".ipa":
		return regexp.MustCompile(`[^0-9a-zA-Z_.-]+`).ReplaceAllString(name, "-"), nil
	default:
		return "", fmt.Errorf("%w: %s", ErrUnsupportedFile, path)
	}
}

func openRegular(path string) (*os.File, int64, error) {
	// Checked before opening: opening a pipe would block.
	info, err := os.Stat(path)
	if err != nil {
		return nil, 0, fmt.Errorf("read file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("%w: %s", ErrNotRegularFile, path)
	}
	file, err := os.Open(path) //nolint:gosec // The user names the file to upload.
	if err != nil {
		return nil, 0, fmt.Errorf("open file: %w", err)
	}
	return file, info.Size(), nil
}

func hashFile(ctx context.Context, source io.Reader) (string, error) {
	digest := sha256.New()
	if _, err := io.Copy(digest, &contextReader{ctx: ctx, source: source}); err != nil {
		return "", fmt.Errorf("hash file: %w", err)
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

// contextReader lets Ctrl-C stop the hashing of a large file.
type contextReader struct {
	ctx    context.Context //nolint:containedctx // The reader lives for one io.Copy.
	source io.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, fmt.Errorf("interrupted: %w", err)
	}
	return r.source.Read(p) //nolint:wrapcheck // io.Reader must return io.EOF as it is.
}
