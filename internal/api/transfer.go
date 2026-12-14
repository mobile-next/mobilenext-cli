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
	// errUnsafeURL guards the presigned URLs the API hands out.
	errUnsafeURL = errors.New("the API returned a transfer URL that is not https")
)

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
			return nil, err
		}
	}
	if created.Status == FileStatusReady {
		return &created.File, nil
	}
	return c.completeFile(ctx, created.ID)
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
		return nil, fmt.Errorf("%w: %s (file %s)", ErrFileRejected, *file.FailureReason, file.ID)
	}
	return nil, fmt.Errorf("%w: status is %s (file %s)", ErrNotReady, file.Status, file.ID)
}

// putBytes sends the file to its presigned URL. The URL is the credential there, so the
// API token is not sent.
func (c *Client) putBytes(ctx context.Context, upload *fileUpload, source io.ReadSeeker, size int64) error {
	if _, err := source.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("rewind file: %w", err)
	}
	// NopCloser: the transport closes a request body, and the caller owns the file.
	req, err := c.newTransferRequest(ctx, upload.Method, upload.URL, io.NopCloser(source))
	if err != nil {
		return err
	}
	for name, value := range upload.Headers {
		req.Header.Set(name, value)
	}
	// Go takes the length from this field and ignores the header.
	req.ContentLength = size

	resp, err := c.transfer(req)
	if err != nil {
		return err
	}
	if err := resp.Body.Close(); err != nil {
		return fmt.Errorf("finish upload: %w", err)
	}
	return nil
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
	req, err := c.newTransferRequest(ctx, http.MethodGet, link.URL, nil)
	if err != nil {
		return err
	}
	resp, err := c.transfer(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if _, err := io.Copy(w, resp.Body); err != nil {
		return fmt.Errorf("download: %w", err)
	}
	return nil
}

func (c *Client) newTransferRequest(ctx context.Context, method, rawURL string, body io.Reader) (*http.Request, error) {
	target, err := url.Parse(rawURL)
	if err != nil || !isSafeTransport(target) {
		return nil, errUnsafeURL
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), body)
	if err != nil {
		return nil, fmt.Errorf("build transfer: %w", err)
	}
	req.Header.Set("User-Agent", c.userAgent)
	return req, nil
}

// transfer has no deadline of its own: how long it takes depends on the size of the file.
func (c *Client) transfer(req *http.Request) (*http.Response, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		// A url.Error prints the URL, and a presigned URL is a credential.
		if urlErr, ok := errors.AsType[*url.Error](err); ok {
			err = urlErr.Err
		}
		return nil, fmt.Errorf("transfer file: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("%w: HTTP %d", ErrStorage, resp.StatusCode)
	}
	return resp, nil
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
