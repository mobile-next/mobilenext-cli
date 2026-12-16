// Package upgrade finds the latest release of the CLI and puts it in place of this one.
package upgrade

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
)

// DefaultReleasesURL is where the releases are published.
const DefaultReleasesURL = "https://github.com/mobile-next/mobilenext-cli/releases"

const (
	// maxDownload is far more than a release needs, and keeps a bad answer from filling memory.
	maxDownload     = 200 << 20
	downloadTimeout = 10 * time.Minute
	lookupTimeout   = 30 * time.Second
	maxRedirects    = 10

	windows = "windows"
)

var (
	// ErrBadRelease means a release that cannot be trusted or used. Nothing was installed.
	ErrBadRelease = errors.New("the release cannot be installed")

	errAnswer   = errors.New("the download server gave an unexpected answer")
	errRedirect = errors.New("refused a redirect off https")
)

// Source is the page that releases are downloaded from.
type Source struct {
	URL       string
	UserAgent string
}

// Latest returns the version of the latest release, such as 1.2.3. It reads where the page of
// the latest release redirects to, which unlike the API has no rate limit.
func (s *Source) Latest(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()

	req, err := s.request(ctx, http.MethodHead, "/latest")
	if err != nil {
		return "", err
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("look up the latest release: %w", err)
	}
	_ = resp.Body.Close()

	version := strings.TrimPrefix(path.Base(resp.Header.Get("Location")), "v")
	if !IsRelease(version) {
		return "", fmt.Errorf("look up the latest release: %w (HTTP %d)", errAnswer, resp.StatusCode)
	}
	return version, nil
}

// Program downloads the CLI of a release for a system, and checks it against the release's
// checksums.
func (s *Source) Program(ctx context.Context, version, goos, goarch string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()

	if goos == "darwin" {
		goos = "macos"
	}
	name := fmt.Sprintf("mobilenext-%s-%s-%s.zip", version, goos, goarch)
	folder := "/download/v" + version + "/"
	checksums, err := s.download(ctx, folder+"checksums.txt")
	if err != nil {
		return nil, err
	}
	want, found := checksumOf(string(checksums), name)
	if !found {
		return nil, fmt.Errorf("%w: its checksums do not list %s", ErrBadRelease, name)
	}
	packed, err := s.download(ctx, folder+name)
	if err != nil {
		return nil, err
	}
	if sum := sha256.Sum256(packed); hex.EncodeToString(sum[:]) != want {
		return nil, fmt.Errorf("%w: %s does not match its checksum", ErrBadRelease, name)
	}
	return unpack(packed, goos)
}

func (s *Source) request(ctx context.Context, method, page string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, s.URL+page, nil)
	if err != nil {
		return nil, fmt.Errorf("build release request: %w", err)
	}
	req.Header.Set("User-Agent", s.UserAgent)
	return req, nil
}

func (s *Source) download(ctx context.Context, page string) ([]byte, error) {
	req, err := s.request(ctx, http.MethodGet, page)
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{CheckRedirect: stayOnHTTPS}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", path.Base(page), err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s: %w (HTTP %d)", path.Base(page), errAnswer, resp.StatusCode)
	}
	return readAll(resp.Body, path.Base(page))
}

// stayOnHTTPS allows the redirect to the server that has the files.
func stayOnHTTPS(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects || (via[0].URL.Scheme == "https" && req.URL.Scheme != "https") {
		return errRedirect
	}
	return nil
}

func readAll(in io.Reader, name string) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(in, maxDownload+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	if len(data) > maxDownload {
		return nil, fmt.Errorf("%w: %s is too large", ErrBadRelease, name)
	}
	return data, nil
}

// checksumOf finds name in lines of "checksum  name", as sha256sum writes them.
func checksumOf(checksums, name string) (string, bool) {
	const fields = 2
	for line := range strings.Lines(checksums) {
		if words := strings.Fields(line); len(words) == fields && words[1] == name {
			return words[0], true
		}
	}
	return "", false
}

func unpack(packed []byte, goos string) ([]byte, error) {
	archive, err := zip.NewReader(bytes.NewReader(packed), int64(len(packed)))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadRelease, err)
	}
	name := "mobilenext"
	if goos == windows {
		name += ".exe"
	}
	file, err := archive.Open(name)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadRelease, err)
	}
	defer func() { _ = file.Close() }()
	return readAll(file, name)
}

// IsRelease reports whether version is one of a release: 1.2.3, and not what a build from
// source has, such as "dev" or 1.2.3-4-gabcdef.
func IsRelease(version string) bool {
	_, ok := parse(version)
	return ok
}

// IsNewer reports whether version comes after current. Neither counts unless it is a release.
func IsNewer(version, current string) bool {
	one, ok := parse(version)
	other, otherOK := parse(current)
	if !ok || !otherOK {
		return false
	}
	for i := range one {
		if one[i] != other[i] {
			return one[i] > other[i]
		}
	}
	return false
}

func parse(version string) ([3]uint64, bool) {
	numbers := [3]uint64{}
	parts := strings.Split(version, ".")
	if len(parts) != len(numbers) {
		return numbers, false
	}
	for i, part := range parts {
		number, err := strconv.ParseUint(part, 10, 32)
		if err != nil {
			return numbers, false
		}
		numbers[i] = number
	}
	return numbers, true
}
