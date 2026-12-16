package upgrade

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestIsNewer(t *testing.T) {
	for _, tt := range []struct {
		version, current string
		want             bool
	}{
		{"0.10.0", "0.9.0", true},
		{"1.0.0", "0.99.99", true},
		{"0.9.1", "0.9.0", true},
		{"0.9.0", "0.9.0", false},
		{"0.9.0", "0.10.0", false},
		{"0.10.0", "dev", false},
		{"0.10.0", "0.9.0-3-gabcdef", false},
		{"", "0.9.0", false},
	} {
		if got := IsNewer(tt.version, tt.current); got != tt.want {
			t.Errorf("IsNewer(%q, %q) = %v", tt.version, tt.current, got)
		}
	}
}

func TestIsHomebrew(t *testing.T) {
	for path, want := range map[string]bool{
		"/opt/homebrew/Cellar/mobilenext/0.9.0/bin/mobilenext":              true,
		"/home/linuxbrew/.linuxbrew/Cellar/mobilenext/0.9.0/bin/mobilenext": true,
		"/Users/dev/.mobilenext/bin/mobilenext":                             false,
		// Someone's own file in a folder that Homebrew also uses.
		"/opt/homebrew/bin/mobilenext": false,
	} {
		if got := IsHomebrew(path); got != want {
			t.Errorf("IsHomebrew(%s) = %v", path, got)
		}
	}
}

func TestLatestNeedsARedirectToARelease(t *testing.T) {
	for location, want := range map[string]string{
		"/releases/tag/v1.2.3":     "1.2.3",
		"/releases":                "",
		"/releases/tag/v1.2.3-rc1": "",
		"":                         "",
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", location)
			w.WriteHeader(http.StatusFound)
		}))
		got, err := (&Source{URL: server.URL}).Latest(t.Context())
		if got != want || (err == nil) != (want != "") {
			t.Errorf("%q: version = %q, err = %v", location, got, err)
		}
		server.Close()
	}
}

func TestADownloadDoesNotLeaveHTTPS(t *testing.T) {
	request := func(url string) *http.Request { return httptest.NewRequest(http.MethodGet, url, nil) }
	secure := []*http.Request{request("https://github.com/x")}
	if err := stayOnHTTPS(request("http://evil.example/x"), secure); !errors.Is(err, errRedirect) {
		t.Errorf("err = %v", err)
	}
	if err := stayOnHTTPS(request("https://files.example/x"), secure); err != nil {
		t.Error(err)
	}
}

// Both ways to swap work on every system; only a program that runs needs the one for Windows.
func TestSwap(t *testing.T) {
	for _, goos := range []string{"linux", windows} {
		dir := t.TempDir()
		path, staged := filepath.Join(dir, "mobilenext"), filepath.Join(dir, "staged")
		// What an earlier upgrade could not delete.
		for file, content := range map[string]string{path: "old", staged: "new", path + ".old": "older"} {
			if goos == "linux" && file == path+".old" {
				continue
			}
			if err := os.WriteFile(file, []byte(content), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := swap(staged, path, goos); err != nil {
			t.Fatalf("%s: %v", goos, err)
		}
		content, err := os.ReadFile(path)
		if left, _ := os.ReadDir(dir); string(content) != "new" || err != nil || len(left) != 1 {
			t.Errorf("%s: content = %q, err = %v, files = %v", goos, content, err, left)
		}
	}
}

func TestAFailedSwapKeepsTheOldOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mobilenext")
	if err := os.WriteFile(path, []byte("old"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, goos := range []string{"linux", windows} {
		if err := swap(path+".missing", path, goos); err == nil {
			t.Fatalf("%s: no error", goos)
		}
		if content, err := os.ReadFile(path); string(content) != "old" {
			t.Fatalf("%s: content = %q, err = %v", goos, content, err)
		}
	}
}
