package cli

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/zalando/go-keyring"
)

// checkCommand fails unless words, which follow "mobilenext", name a command and its flags.
func checkCommand(t *testing.T, where string, words []string) {
	t.Helper()
	root := newRootCmd(&runtimeEnv{})
	cmd, _, err := root.Find(words)
	if err != nil || cmd == root {
		t.Errorf("%s: no such command: mobilenext %s", where, strings.Join(words, " "))
		return
	}
	path := strings.Fields(cmd.CommandPath())[1:]
	// A group has to be followed by one of its commands, unless it is named on its own.
	if rest := words[len(path):]; cmd.HasSubCommands() && len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		t.Errorf("%s: no such command: mobilenext %s", where, strings.Join(words, " "))
	}
	for _, word := range words {
		name, isFlag := strings.CutPrefix(word, "--")
		name, _, _ = strings.Cut(name, "=")
		if isFlag && name != "" && name != "help" && cmd.Flag(name) == nil && root.PersistentFlags().Lookup(name) == nil {
			t.Errorf("%s: mobilenext %s has no --%s", where, strings.Join(path, " "), name)
		}
	}
}

// Hints and help tell people and agents what to run, so a renamed command must not leave one
// behind that no longer exists.
func TestEveryCommandNamedInTheSourceExists(t *testing.T) {
	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	named, found := regexp.MustCompile("`mobilenext ([^`\n]+)`"), 0
	for _, source := range sources {
		if strings.HasSuffix(source, "_test.go") {
			continue
		}
		content, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range named.FindAllStringSubmatch(string(content), -1) {
			found++
			// "help topic" is checked as the topic.
			checkCommand(t, source, strings.Fields(strings.TrimPrefix(match[1], "help ")))
		}
	}
	if found == 0 {
		t.Fatal("found no commands to check")
	}
}

func TestEveryExampleRunsACommandThatExists(t *testing.T) {
	var visit func(cmd *cobra.Command)
	visit = func(cmd *cobra.Command) {
		for line := range strings.Lines(cmd.Example) {
			if words := strings.Fields(line); len(words) > 1 && words[0] == "mobilenext" {
				checkCommand(t, cmd.CommandPath(), words[1:])
			}
		}
		for _, child := range cmd.Commands() {
			visit(child)
		}
	}
	visit(newRootCmd(&runtimeEnv{}))
}

func TestTheFullReferenceCoversEveryCommandOnce(t *testing.T) {
	got := terminal{}.run("docs", "--full")
	got.expectExit(t, exitOK)
	for _, cmd := range leafCommands(newRootCmd(&runtimeEnv{})) {
		if count := strings.Count(got.stdout, "\n## "+cmd.CommandPath()+"\n"); count != 1 {
			t.Errorf("%s appears %d times", cmd.CommandPath(), count)
		}
	}
	for _, want := range []string{"Exit codes:", "--device id", "--expires-in duration", "mobilenext device io tap @e5"} {
		expectContains(t, got.stdout, want)
	}
	if count := strings.Count(got.stdout, "output JSON (the default"); count != 1 {
		t.Errorf("the global flags are repeated %d times", count)
	}

	index := terminal{}.run("docs")
	expectContains(t, index.stdout, "- `mobilenext device io tap <x,y | @ref>`: Tap once\n")
	terminal{}.run("docs", "--json").expectExit(t, exitUsage)
}

func TestTheExitCodesHaveAHelpTopicOfTheirOwn(t *testing.T) {
	const aCode = "130  interrupted"
	for _, line := range []string{"help exit-codes", "exit-codes --help"} {
		got := terminal{}.run(strings.Fields(line)...)
		got.expectExit(t, exitOK)
		expectContains(t, got.stdout, aCode)
	}

	root := terminal{}.run("--help")
	expectContains(t, root.stdout, "mobilenext help exit-codes")
	if strings.Contains(root.stdout, aCode) {
		t.Errorf("the help still lists them:\n%s", root.stdout)
	}
	if index := (terminal{}).run("docs"); strings.Contains(index.stdout, "exit-codes`:") {
		t.Errorf("a topic is listed as a command:\n%s", index.stdout)
	}
}

func TestErrorsSayWhatToDoNext(t *testing.T) {
	keyring.MockInit()
	failing := func(status int, code string) http.HandlerFunc {
		return respond(status, `{"error":{"code":"`+code+`","message":"refused"}}`)
	}
	for name, tt := range map[string]struct {
		handler http.HandlerFunc
		exit    int
		hint    string
	}{
		"known code":                {failing(http.StatusNotFound, "file_not_found"), exitNotFound, "`mobilenext file list`"},
		"code beats status":         {failing(http.StatusForbidden, "storage_quota_exceeded"), exitLimit, "`mobilenext file delete <file-id>`"},
		"unknown code, not found":   {failing(http.StatusNotFound, "brand_new"), exitNotFound, ""},
		"unknown code, conflict":    {failing(http.StatusConflict, "brand_new"), exitConflict, ""},
		"unknown code, limit":       {failing(http.StatusTooManyRequests, "brand_new"), exitLimit, ""},
		"unknown code, slow server": {failing(http.StatusGatewayTimeout, "brand_new"), exitTimeout, ""},
		"unknown code":              {failing(http.StatusInternalServerError, "brand_new"), exitFailure, ""},
		"refused token variable":    {failing(http.StatusUnauthorized, "unauthorized"), exitAuth, "unset it"},
	} {
		fake := newFakeAPI(t, map[string]http.HandlerFunc{"GET /api/v1/files/" + fileID: tt.handler})
		got := loggedIn(fake).run("file", "get", fileID)
		if got.exit != tt.exit || !strings.Contains(got.stderr, tt.hint) {
			t.Errorf("%s: exit = %d, want %d; stderr = %s", name, got.exit, tt.exit, got.stderr)
		}
		if tt.hint == "" && strings.Contains(got.stderr, "hint") {
			t.Errorf("%s: made up a hint: %s", name, got.stderr)
		}
	}

	nobody := terminal{env: map[string]string{"XDG_CONFIG_HOME": t.TempDir()}}
	expectContains(t, nobody.run("app", "list").stderr, "run `mobilenext auth login`")
}

func TestUsageErrorsPointAtTheRightHelp(t *testing.T) {
	user := terminal{env: map[string]string{"MOBILENEXT_TOKEN": goodToken}}
	for line, want := range map[string]string{
		"device io tap":          "run `mobilenext device io tap --help`",
		"device list --nope":     "run `mobilenext device list --help`",
		"device lst":             "did you mean `mobilenext device list`?",
		"device nothinglikethis": "run `mobilenext device --help`",
	} {
		got := user.run(strings.Fields(line)...)
		got.expectExit(t, exitUsage)
		expectContains(t, got.stderr, `"hint":"`+want)
	}

	user.interactive = true
	expectContains(t, user.run("device", "lst").stderr, "\nHint: did you mean `mobilenext device list`?\n")
}
