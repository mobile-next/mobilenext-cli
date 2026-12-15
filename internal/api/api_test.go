package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

func newTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	base, err := ParseBaseURL(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return NewClient(base, "mob_secret", "test")
}

func TestOnlyHTTPSOrThisMachineGetsTheToken(t *testing.T) {
	for raw, safe := range map[string]bool{
		"https://app.mobilenext.ai": true,
		"http://localhost:8080":     true,
		"http://127.0.0.1:8080":     true,
		"http://[::1]:8080":         true,
		"http://app.mobilenext.ai":  false,
		"http://localhost.evil.com": false,
		"http://127.0.0.1.evil.com": false,
		"ftp://app.mobilenext.ai":   false,
		"app.mobilenext.ai":         false,
		"":                          false,
	} {
		if _, err := ParseBaseURL(raw); (err == nil) != safe {
			t.Errorf("%q: err = %v, want safe = %v", raw, err, safe)
		}
	}
}

func TestTheAPIClientDoesNotFollowARedirect(t *testing.T) {
	var paths []string
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	})
	_, err := client.GetMe(t.Context())
	if apiErr, ok := errors.AsType[*Error](err); !ok || apiErr.Status != http.StatusTemporaryRedirect {
		t.Fatalf("err = %v", err)
	}
	if strings.Join(paths, " ") != "/api/v1/me" {
		t.Fatalf("requested %v", paths)
	}
}

func TestAStorageRedirectGetsNeitherTheTokenNorTheLink(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/link":
			http.Redirect(w, r, "/storage", http.StatusFound)
		case "/storage":
			if r.Header.Get("Referer") != "" || r.Header.Get("Authorization") != "" {
				t.Errorf("storage got %v", r.Header)
			}
			_, _ = io.WriteString(w, "bytes")
		}
	})
	var got strings.Builder
	err := client.transfer(t.Context(), transferRequest{method: http.MethodGet, url: client.base.String() + "/link?signature=s"}, &got)
	if err != nil || got.String() != "bytes" {
		t.Fatalf("got %q, %v", got.String(), err)
	}
}

func TestAStorageRedirectOffHTTPSIsRefused(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://storage.example.com/", http.StatusFound)
	})
	err := client.transfer(t.Context(), transferRequest{method: http.MethodGet, url: client.base.String()}, io.Discard)
	if !errors.Is(err, errUnsafeURL) {
		t.Fatalf("err = %v", err)
	}
}

func TestATransferThatStopsMovingEnds(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "some")
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	})
	client.stallTimeout = 50 * time.Millisecond
	err := client.transfer(t.Context(), transferRequest{method: http.MethodGet, url: client.base.String()}, io.Discard)
	if !errors.Is(err, ErrStalled) {
		t.Fatalf("err = %v", err)
	}
}

func TestAnArtifactWithMissingBytesIsAnError(t *testing.T) {
	var client *Client
	client = newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/download") {
			_, _ = io.WriteString(w, `{"url":"`+client.base.String()+`/storage"}`)
			return
		}
		_, _ = io.WriteString(w, "shor")
	})
	if err := client.DownloadArtifact(t.Context(), "s", &Artifact{ID: "a", Size: 5}, io.Discard); !errors.Is(err, ErrIncomplete) {
		t.Fatalf("err = %v", err)
	}
}

func TestAnAnswerThatIsNotJSONRPCIsNotASuccess(t *testing.T) {
	for _, body := range []string{`{}`, `{"jsonrpc":"2.0","id":7,"result":{"status":"ok"}}`} {
		client := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) })
		if err := client.Control("d").Tap(t.Context(), Point{}); !errors.Is(err, errBadAnswer) {
			t.Errorf("%s: err = %v", body, err)
		}
	}
	client := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"format":"png"}}`)
	})
	if _, err := client.Control("d").Screenshot(t.Context(), ScreenshotOptions{}); !errors.Is(err, errBadAnswer) {
		t.Errorf("empty screenshot: err = %v", err)
	}
}

func TestFetchAllStopsOnACycleOfPages(t *testing.T) {
	next := map[string]string{"": "a", "a": "b", "b": "a"}
	_, err := FetchAll(t.Context(), PageRequest{}, func(_ context.Context, page PageRequest) (*Page[int], error) {
		return &Page[int]{Data: []int{1}, NextCursor: next[page.Cursor]}, nil
	})
	if !errors.Is(err, ErrRepeatedCursor) {
		t.Fatalf("err = %v", err)
	}
}

func TestARedirectedUploadIsNotASuccess(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		}
	})
	request := transferRequest{method: http.MethodPut, url: client.base.String(), body: strings.NewReader("app"), size: 3}
	if err := client.transfer(t.Context(), request, io.Discard); !errors.Is(err, ErrStorage) {
		t.Fatalf("err = %v", err)
	}
}

// slowWriter is a program on the other end of a pipe that takes its time.
type slowWriter struct{}

func (slowWriter) Write(p []byte) (int, error) {
	time.Sleep(150 * time.Millisecond)
	return len(p), nil
}

func TestASlowReaderOfADownloadIsNotAStall(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "bytes") })
	client.stallTimeout = 100 * time.Millisecond
	request := transferRequest{method: http.MethodGet, url: client.base.String()}
	if err := client.transfer(t.Context(), request, slowWriter{}); err != nil {
		t.Fatal(err)
	}
}

func TestAPlaceInLineNeedsAnID(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"object":"queued_allocation","position":1}`)
	})
	if _, err := client.AllocateDevice(t.Context(), "s", AllocateRequest{}); !errors.Is(err, errBadAnswer) {
		t.Fatalf("err = %v", err)
	}
}

func TestErrorCodesAreWords(t *testing.T) {
	word := regexp.MustCompile(`^[a-z]+(_[a-z]+)*$`)
	for number, name := range rpcCodeNames() {
		if !word.MatchString(name) {
			t.Errorf("%d is %q", number, name)
		}
	}
	for _, status := range []int{400, 418, 502, 504, 599} {
		if name := statusCodeName(status); !word.MatchString(name) {
			t.Errorf("HTTP %d is %q", status, name)
		}
	}

	unknown := (&rpcError{Code: -32099, Message: "Server error", Data: "odd"}).asError()
	if unknown.Code != "unknown_error" || unknown.Message != "odd (server code -32099)" {
		t.Errorf("unknown = %+v", unknown)
	}
}
