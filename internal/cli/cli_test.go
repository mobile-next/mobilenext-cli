package cli

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zalando/go-keyring"
)

const (
	fileID    = "2f1c8e4a-1f2b-4a1e-9a2c-0b7f5d3e6a11"
	appBytes  = "pretend this is an apk"
	goodToken = "mob_good"
)

// fakeAPI answers routes by "METHOD /path" and records every request.
type fakeAPI struct {
	*httptest.Server

	mu       sync.Mutex
	requests []recordedRequest
	// onRequest, when set, is told of each request before it is answered.
	onRequest func(route string)
}

type recordedRequest struct {
	route, query, authorization, body string
	contentLength                     int64
}

func newFakeAPI(t *testing.T, routes map[string]http.HandlerFunc) *fakeAPI {
	t.Helper()
	fake := &fakeAPI{}
	fake.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		route := r.Method + " " + r.URL.Path
		fake.mu.Lock()
		fake.requests = append(fake.requests, recordedRequest{
			route, r.URL.RawQuery, r.Header.Get("Authorization"), string(body), r.ContentLength,
		})
		fake.mu.Unlock()
		if fake.onRequest != nil {
			fake.onRequest(route)
		}
		if handler, found := routes[route]; found {
			handler(w, r)
			return
		}
		respond(http.StatusNotFound, `{"error":{"code":"route_not_found","message":"no such route"}}`)(w, r)
	}))
	t.Cleanup(fake.Close)
	return fake
}

func respond(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func (f *fakeAPI) routes() string {
	names := make([]string, len(f.requests))
	for i, request := range f.requests {
		names[i] = request.route
	}
	return strings.Join(names, ", ")
}

// terminal is one invocation's surroundings.
type terminal struct {
	env         map[string]string
	stdin       string
	interactive bool
	// slow pauses long enough between checks for a timeout to pass.
	slow bool
	// jobRoot and copyLimit replace those of the CLI when set.
	jobRoot   string
	copyLimit int64
	// version, releases and program replace those of the CLI when set.
	version, releases, program string
	// out and errOut, when set, take stdout and stderr instead.
	out, errOut io.Writer
}

type result struct {
	exit           int
	stdout, stderr string
}

func loggedIn(fake *fakeAPI) terminal {
	return terminal{env: map[string]string{"MOBILENEXT_API_URL": fake.URL, "MOBILENEXT_TOKEN": goodToken}}
}

func (tt terminal) run(args ...string) result {
	return tt.runContext(context.Background(), args...)
}

func (tt terminal) runContext(ctx context.Context, args ...string) result {
	var stdout, stderr bytes.Buffer
	pollInterval := time.Millisecond
	if tt.slow {
		pollInterval = 100 * time.Millisecond
	}
	var out io.Writer = &stdout
	if tt.out != nil {
		out = tt.out
	}
	var errOut io.Writer = &stderr
	if tt.errOut != nil {
		errOut = tt.errOut
	}
	exit := Run(ctx, Streams{
		In: strings.NewReader(tt.stdin), Out: out, Err: errOut,
		InTerminal: tt.interactive, OutTerminal: tt.interactive, ErrTerminal: tt.interactive,
		Getenv: func(name string) string { return tt.env[name] },

		pollInterval: pollInterval,
		jobRoot:      tt.jobRoot,
		copyLimit:    tt.copyLimit,
		releasesURL:  tt.releases,
		program:      tt.program,
	}, cmp.Or(tt.version, "test"), args)
	return result{exit: exit, stdout: stdout.String(), stderr: stderr.String()}
}

func (r result) expectExit(t *testing.T, want int) {
	t.Helper()
	if r.exit != want {
		t.Fatalf("exit = %d, want %d\nstdout: %s\nstderr: %s", r.exit, want, r.stdout, r.stderr)
	}
}

func expectContains(t *testing.T, text, want string) {
	t.Helper()
	if !strings.Contains(text, want) {
		t.Fatalf("missing %q in:\n%s", want, text)
	}
}

func digestOf(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func fileJSON(status, extra string) string {
	return fmt.Sprintf(`{"id":%q,"object":"file","status":%q,"filename":"shop.apk","name":"Shop","filesize":%d,"sha256":%q%s}`,
		fileID, status, len(appBytes), digestOf(appBytes), extra)
}

func TestWrongUsageExitsTwoWithoutCallingTheAPI(t *testing.T) {
	fake := newFakeAPI(t, nil)
	for _, line := range []string{
		"bogus",
		"file bogus",
		"file get",
		"file get not-an-id",
		"file get ..",
		"file list --nope",
		"file list --limit 0",
		"file list --limit 101",
		"file list --platform windows",
		"session list --days 91",
		"file update " + fileID,
		"file update " + fileID + " --expires-in 1m",
		"file delete " + fileID,
	} {
		got := loggedIn(fake).run(strings.Fields(line)...)
		if got.exit != exitUsage {
			t.Errorf("%q: exit = %d, want %d (%s)", line, got.exit, exitUsage, got.stderr)
		}
	}
	// What a script passes when a variable is unset.
	loggedIn(fake).run("file", "get", "").expectExit(t, exitUsage)
	if len(fake.requests) != 0 {
		t.Fatalf("the API was called: %s", fake.routes())
	}
}

func TestErrorsAreJSONWhenPipedAndTextInATerminal(t *testing.T) {
	fake := newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /api/v1/files/" + fileID: respond(http.StatusNotFound, `{"error":{"code":"file_not_found","message":"File not found"}}`),
	})
	piped := loggedIn(fake).run("file", "get", fileID)
	piped.expectExit(t, exitNotFound)
	if piped.stdout != "" || piped.stderr != `{"error":{"code":"file_not_found","message":"File not found",`+
		`"hint":"run `+"`mobilenext file list`"+` to see your files"}}`+"\n" {
		t.Fatalf("stdout = %q, stderr = %q", piped.stdout, piped.stderr)
	}

	person := loggedIn(fake)
	person.interactive = true
	expectContains(t, person.run("file", "get", fileID).stderr, "Error: File not found (file_not_found)")
}

func TestARefusedOrMissingCredentialExitsFour(t *testing.T) {
	keyring.MockInit()
	fake := newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /api/v1/sessions": respond(http.StatusUnauthorized, `{"error":{"code":"unauthorized","message":"token expired"}}`),
	})
	loggedIn(fake).run("session", "list").expectExit(t, exitAuth)

	nobody := terminal{env: map[string]string{"MOBILENEXT_API_URL": fake.URL, "XDG_CONFIG_HOME": t.TempDir()}}
	got := nobody.run("session", "list")
	got.expectExit(t, exitAuth)
	expectContains(t, got.stderr, "not_logged_in")
}

func TestThePlainHTTPServerNeverGetsTheToken(t *testing.T) {
	remote := terminal{env: map[string]string{"MOBILENEXT_API_URL": "http://api.example.com", "MOBILENEXT_TOKEN": goodToken}}
	got := remote.run("session", "list")
	got.expectExit(t, exitFailure)
	expectContains(t, got.stderr, "must be https")
}

func TestSessionListSendsItsFiltersAndFollowsEveryPage(t *testing.T) {
	fake := newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /api/v1/sessions": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("cursor") == "" {
				respond(http.StatusOK, `{"object":"list","data":[{"id":"one","devices":[]}],"nextCursor":"next"}`)(w, r)
				return
			}
			respond(http.StatusOK, `{"object":"list","data":[{"id":"two","devices":[]}]}`)(w, r)
		},
	})
	got := picked(t, loggedIn(fake).run("session", "list", "--mine", "--active", "--days", "7", "--platform", "ios", "--all"), ".data[].id")
	got.expectExit(t, exitOK)
	if got.stdout != "one\ntwo\n" {
		t.Fatalf("stdout = %q", got.stdout)
	}
	if want := "active=true&days=7&limit=100&mine=true&platform=ios"; fake.requests[0].query != want {
		t.Fatalf("query = %s, want %s", fake.requests[0].query, want)
	}
	if fake.requests[0].authorization != "Bearer "+goodToken {
		t.Fatalf("authorization = %q", fake.requests[0].authorization)
	}
}

func TestASessionShowsItsSandboxesUnderEitherName(t *testing.T) {
	const sandbox = `[{"id":"mac-1","status":"ready","image":"macos-26"}]`
	session := func(fields string) string { return `{"id":"` + sessionID + `","devices":[],` + fields + `}` }
	get, list := []string{"session", "get", sessionID}, []string{"session", "list"}
	for name, tt := range map[string]struct {
		body   string
		args   []string
		filter string
	}{
		"sandboxes":      {session(`"sandboxes":` + sandbox), get, ".sandboxes[].id"},
		"instances":      {session(`"instances":` + sandbox), get, ".sandboxes[].id"},
		"sandboxes wins": {session(`"sandboxes":` + sandbox + `,"instances":[{"id":"old"}]`), get, ".sandboxes[].id"},
		"listed":         {`{"object":"list","data":[` + session(`"instances":`+sandbox) + `]}`, list, ".data[].sandboxes[].id"},
	} {
		fake := newFakeAPI(t, map[string]http.HandlerFunc{
			"GET /api/v1/sessions/" + sessionID: respond(http.StatusOK, tt.body),
			"GET /api/v1/sessions":              respond(http.StatusOK, tt.body),
		})
		if got := picked(t, loggedIn(fake).run(tt.args...), tt.filter); got.stdout != "mac-1\n" {
			t.Errorf("%s: stdout = %q", name, got.stdout)
		}
		if got := loggedIn(fake).run(tt.args...); strings.Contains(got.stdout, "instances") {
			t.Errorf("%s: the output still says instances: %s", name, got.stdout)
		}
	}

	fake := newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /api/v1/sessions/" + sessionID: respond(http.StatusOK, session(`"instances":`+sandbox)),
	})
	person := loggedIn(fake)
	person.interactive = true
	table := person.run(get...).stdout
	expectContains(t, table, "Sandbox ")
	expectContains(t, table, " macos-26, ready, mac-1\n")
}

func TestAnEmptyListIsStillAJSONArray(t *testing.T) {
	fake := newFakeAPI(t, map[string]http.HandlerFunc{"GET /api/v1/apps": respond(http.StatusOK, `{"object":"list","data":null}`)})
	if got := loggedIn(fake).run("app", "list"); got.stdout != `{"object":"list","data":[]}`+"\n" {
		t.Fatalf("stdout = %q", got.stdout)
	}
}

func TestATableDropsTerminalEscapesFromNames(t *testing.T) {
	fake := newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /api/v1/apps": respond(http.StatusOK,
			`{"object":"list","data":[{"id":"a1","platform":"ios","bundleId":"com.acme","name":"Evil\u001b[2J"}],"nextCursor":"more"}`),
	})
	person := loggedIn(fake)
	person.interactive = true
	got := person.run("app", "list")
	got.expectExit(t, exitOK)
	expectContains(t, got.stdout, "BUNDLE ID")
	expectContains(t, got.stderr, "--cursor more")
	if strings.Contains(got.stdout, "\x1b") {
		t.Fatalf("escape reached the terminal: %q", got.stdout)
	}
}

func writeApp(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(appBytes), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestUploadSendsTheBytesToStorageAndCompletes(t *testing.T) {
	var fake *fakeAPI
	fake = newFakeAPI(t, map[string]http.HandlerFunc{
		"POST /api/v1/files": func(w http.ResponseWriter, r *http.Request) {
			upload := fmt.Sprintf(`,"upload":{"method":"PUT","url":"%s/storage?sig=secret","headers":{"Content-Length":"%d"}}`,
				fake.URL, len(appBytes))
			respond(http.StatusCreated, fileJSON("pendingUpload", upload))(w, r)
		},
		"PUT /storage": respond(http.StatusOK, ""),
		"POST /api/v1/files/" + fileID + "/complete": respond(http.StatusOK, fileJSON("ready", "")),
	})

	got := loggedIn(fake).run("file", "upload", writeApp(t, "My Shop.apk"), "--branch", "main", "--expires-in", "24h")
	got.expectExit(t, exitOK)
	expectContains(t, got.stdout, `"status":"ready"`)
	if strings.Contains(got.stdout, "secret") {
		t.Fatal("the presigned URL leaked into the output")
	}

	var created map[string]any
	if err := json.Unmarshal([]byte(fake.requests[0].body), &created); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprint(map[string]any{
		"filename": "My-Shop.apk", "filesize": float64(len(appBytes)), "sha256": digestOf(appBytes),
		"expiresIn": float64(86400), "build": map[string]any{"branch": "main"},
	})
	if fmt.Sprint(created) != want {
		t.Fatalf("created %v, want %v", created, want)
	}
	put := fake.requests[1]
	if put.body != appBytes || put.contentLength != int64(len(appBytes)) || put.authorization != "" {
		t.Fatalf("storage got %+v", put)
	}
}

func TestUploadSkipsTheBytesOfAStoredFile(t *testing.T) {
	fake := newFakeAPI(t, map[string]http.HandlerFunc{"POST /api/v1/files": respond(http.StatusOK, fileJSON("ready", ""))})
	loggedIn(fake).run("file", "upload", writeApp(t, "shop.apk")).expectExit(t, exitOK)
	if fake.routes() != "POST /api/v1/files" {
		t.Fatalf("requests: %s", fake.routes())
	}
}

func TestUploadFailsWhenTheServerRejectsTheFile(t *testing.T) {
	fake := newFakeAPI(t, map[string]http.HandlerFunc{
		"POST /api/v1/files":                         respond(http.StatusOK, fileJSON("processing", "")),
		"POST /api/v1/files/" + fileID + "/complete": respond(http.StatusOK, fileJSON("failed", `,"failureReason":"blocked_app"`)),
	})
	got := loggedIn(fake).run("file", "upload", writeApp(t, "shop.apk"))
	got.expectExit(t, exitFailure)
	expectContains(t, got.stderr, "blocked_app")
}

func downloadAPI(t *testing.T, content string) *fakeAPI {
	t.Helper()
	var fake *fakeAPI
	fake = newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /api/v1/files/" + fileID: respond(http.StatusOK, fileJSON("ready", "")),
		"GET /api/v1/files/" + fileID + "/download": func(w http.ResponseWriter, r *http.Request) {
			respond(http.StatusOK, fmt.Sprintf(`{"url":"%s/storage"}`, fake.URL))(w, r)
		},
		"GET /storage": respond(http.StatusOK, content),
	})
	return fake
}

func TestDownloadSavesTheFileAndDoesNotReplaceOne(t *testing.T) {
	t.Chdir(t.TempDir())
	user := loggedIn(downloadAPI(t, appBytes))
	user.run("file", "download", fileID).expectExit(t, exitOK)
	saved, err := os.ReadFile("shop.apk")
	if err != nil || string(saved) != appBytes {
		t.Fatalf("saved %q, %v", saved, err)
	}
	user.run("file", "download", fileID).expectExit(t, exitUsage)
	user.run("file", "download", fileID, "--force").expectExit(t, exitOK)

	if got := user.run("file", "download", fileID, "--output", "-"); got.stdout != appBytes {
		t.Fatalf("stdout = %q", got.stdout)
	}
}

func TestDownloadKeepsNothingWhenTheChecksumIsWrong(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	got := loggedIn(downloadAPI(t, "tampered")).run("file", "download", fileID)
	got.expectExit(t, exitFailure)
	expectContains(t, got.stderr, "SHA-256")
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestDeleteAsksFirstInATerminal(t *testing.T) {
	fake := newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /api/v1/files/" + fileID:    respond(http.StatusOK, fileJSON("ready", "")),
		"DELETE /api/v1/files/" + fileID: respond(http.StatusNoContent, ""),
	})
	person := loggedIn(fake)
	person.interactive = true
	person.stdin = "\n"
	person.run("file", "delete", fileID).expectExit(t, exitFailure)
	if strings.Contains(fake.routes(), "DELETE") {
		t.Fatal("deleted without a yes")
	}

	person.stdin = "y\n"
	person.run("file", "delete", fileID).expectExit(t, exitOK)
	expectContains(t, fake.routes(), "DELETE")
}

func accountAPI(t *testing.T) *fakeAPI {
	t.Helper()
	return newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /api/v1/me": func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+goodToken {
				respond(http.StatusUnauthorized, `{"error":{"code":"unauthorized","message":"bad token"}}`)(w, r)
				return
			}
			respond(http.StatusOK, `{"id":"u1","email":"dev@example.com","organization":"o2"}`)(w, r)
		},
		// The real server refuses this to every token the CLI can hold.
		"GET /api/v1/organizations": respond(http.StatusForbidden,
			`{"error":{"code":"api_key_not_allowed","message":"API keys cannot list organizations; sign in"}}`),
	})
}

func TestLoginStatusAndLogout(t *testing.T) {
	for _, storage := range []struct{ flag, source string }{{"--insecure-storage=true", "file"}, {"--insecure-storage=false", "keyring"}} {
		keyring.MockInit()
		user := terminal{
			env:   map[string]string{"MOBILENEXT_API_URL": accountAPI(t).URL, "XDG_CONFIG_HOME": t.TempDir()},
			stdin: goodToken + "\n",
		}
		user.run("auth", "login", "--with-token", storage.flag).expectExit(t, exitOK)

		status := picked(t, user.run("auth", "status"), ".user.email, .user.organization, .source")
		if want := "dev@example.com\no2\n" + storage.source + "\n"; status.stdout != want {
			t.Fatalf("status = %q, want %q", status.stdout, want)
		}

		// A bad key does not replace a working login.
		user.stdin = "mob_bad\n"
		user.run("auth", "login", "--with-token", storage.flag).expectExit(t, exitAuth)
		if got := user.run("auth", "token"); got.stdout != goodToken+"\n" {
			t.Fatalf("token = %q", got.stdout)
		}

		user.run("auth", "logout").expectExit(t, exitOK)
		user.run("auth", "status").expectExit(t, exitAuth)
		user.run("auth", "logout").expectExit(t, exitOK)
	}
}

// logoutFrom logs in with goodToken against a server that gives answer to a revocation, then
// logs out.
func logoutFrom(t *testing.T, answer http.HandlerFunc) (*fakeAPI, terminal, result) {
	t.Helper()
	keyring.MockInit()
	fake := newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /api/v1/me":           respond(http.StatusOK, `{"id":"u1","email":"dev@example.com","organization":"o2"}`),
		"POST /login/oauth/revoke": answer,
	})
	user := terminal{
		env:   map[string]string{"MOBILENEXT_API_URL": fake.URL, "XDG_CONFIG_HOME": t.TempDir()},
		stdin: goodToken,
	}
	user.run("auth", "login", "--with-token").expectExit(t, exitOK)
	return fake, user, user.run("auth", "logout")
}

func (f *fakeAPI) revocations() []string {
	bodies := []string{}
	for _, request := range f.requests {
		if request.route == "POST /login/oauth/revoke" {
			bodies = append(bodies, request.body)
		}
	}
	return bodies
}

func TestLogoutRevokesTheLogin(t *testing.T) {
	fake, user, got := logoutFrom(t, respond(http.StatusOK, ""))
	got.expectExit(t, exitOK)
	expectContains(t, got.stdout, `"revoked":true`)
	if got.stderr != "" {
		t.Errorf("stderr = %q", got.stderr)
	}

	// Nothing is stored now, and a token in the environment is not the CLI's to revoke.
	user.env["MOBILENEXT_TOKEN"] = "mob_from_ci"
	again := user.run("auth", "logout")
	expectContains(t, again.stdout, `"loggedOut":false`)
	expectContains(t, again.stdout, `"revoked":false`)
	if sent := strings.Join(fake.revocations(), " "); sent != "token="+goodToken {
		t.Fatalf("revoked %q", sent)
	}
}

func TestLogoutDeletesATokenItCannotRevoke(t *testing.T) {
	for name, tt := range map[string]struct {
		answer  http.HandlerFunc
		warning string
	}{
		"API key":      {respond(http.StatusBadRequest, `{"error":"unsupported_token_type"}`), "was an API key"},
		"server error": {respond(http.StatusInternalServerError, `{"error":"server_error"}`), "was not revoked"},
		"redirect":     {func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/", http.StatusFound) }, "was not revoked"},
	} {
		t.Run(name, func(t *testing.T) {
			_, user, got := logoutFrom(t, tt.answer)
			got.expectExit(t, exitOK)
			expectContains(t, got.stderr, tt.warning)
			expectContains(t, got.stdout, `"loggedOut":true`)
			expectContains(t, got.stdout, `"revoked":false`)
			if strings.Contains(got.stderr, goodToken) {
				t.Errorf("the token is in the output: %s", got.stderr)
			}
			user.run("auth", "token").expectExit(t, exitAuth)
		})
	}
}

func TestAnInterruptedLogoutKeepsTheLogin(t *testing.T) {
	fake, user, _ := logoutFrom(t, respond(http.StatusOK, ""))
	user.run("auth", "login", "--with-token").expectExit(t, exitOK)

	ctx, cancel := context.WithCancel(t.Context())
	fake.onRequest = func(string) { cancel() }
	if got := user.runContext(ctx, "auth", "logout"); got.exit == exitOK {
		t.Fatalf("exit = %d, stdout = %s", got.exit, got.stdout)
	}
	fake.onRequest = nil
	user.run("auth", "token").expectExit(t, exitOK)
}

func TestALoginNamesItsOrganization(t *testing.T) {
	for name, want := range map[string]string{"": "o2", `,"organizationName":"Acme"`: "Acme (o2)"} {
		fake := newFakeAPI(t, map[string]http.HandlerFunc{
			"GET /api/v1/me": respond(http.StatusOK, `{"id":"u1","email":"dev@example.com","organization":"o2"`+name+`}`),
		})
		user := loggedIn(fake)
		user.interactive = true
		expectContains(t, user.run("auth", "status").stdout, "Organization   "+want+"\n")
	}
}

// picked keeps only the values at these paths of each JSON value the command printed, one a
// line and strings bare: ".id, .user.email" or ".data[].id".
func picked(t *testing.T, r result, paths string) result {
	t.Helper()
	var lines strings.Builder
	decoder := json.NewDecoder(strings.NewReader(r.stdout))
	for decoder.More() {
		var value any
		if err := decoder.Decode(&value); err != nil {
			t.Fatalf("stdout is not JSON: %v\n%s", err, r.stdout)
		}
		for path := range strings.SplitSeq(paths, ", ") {
			for _, found := range walk([]any{value}, strings.Split(strings.TrimPrefix(path, "."), ".")) {
				if text, isText := found.(string); isText {
					lines.WriteString(text + "\n")
					continue
				}
				encoded, err := json.Marshal(found)
				if err != nil {
					t.Fatal(err)
				}
				lines.WriteString(string(encoded) + "\n")
			}
		}
	}
	r.stdout = lines.String()
	return r
}

func walk(values []any, keys []string) []any {
	if len(keys) == 0 {
		return values
	}
	key, each := strings.CutSuffix(keys[0], "[]")
	var next []any
	for _, value := range values {
		object, _ := value.(map[string]any)
		child := object[key]
		if !each {
			next = append(next, child)
			continue
		}
		items, _ := child.([]any)
		next = append(next, items...)
	}
	return walk(next, keys[1:])
}
