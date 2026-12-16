package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"

	"github.com/spf13/cobra"

	"github.com/mobile-next/mobilenext-cli/internal/upgrade"
)

const (
	upgradeCommand     = "mobilenext upgrade"
	brewUpgradeCommand = "brew upgrade mobilenext"
)

var (
	errBuiltFromSource = errors.New("this version was built from source, so there is nothing to upgrade it to")
	errHomebrew        = errors.New("Homebrew installed this version, and has to upgrade it") //nolint:staticcheck // A name.
)

type upgradeResult struct {
	// Version is the one that is installed when the command ends.
	Version          string `json:"version"`
	Latest           string `json:"latest"`
	UpgradeAvailable bool   `json:"upgradeAvailable"`
	Upgraded         bool   `json:"upgraded"`
}

func newUpgradeCmd(env *runtimeEnv) *cobra.Command {
	check := false
	cmd := &cobra.Command{
		Use:   "upgrade",
		Short: "Upgrade this command line to the latest version",
		Long: `Upgrade this command line to the latest version.

The download is checked against the checksums of the release, and has to run on this machine,
before it replaces this version. A version from Homebrew is upgraded with
"` + brewUpgradeCommand + `" instead.

JSON: {"version","latest","upgradeAvailable","upgraded"}. "version" is the installed one.`,
		Example: `  mobilenext upgrade
  mobilenext upgrade --check --jq .upgradeAvailable`,
		Args: exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error { return runUpgrade(cmd.Context(), env, check) },
	}
	cmd.Flags().BoolVar(&check, "check", false, "only say whether there is a newer version")
	return cmd
}

func runUpgrade(ctx context.Context, env *runtimeEnv, check bool) error {
	if !upgrade.IsRelease(env.version) {
		return withHint(errBuiltFromSource, "releases are at "+upgrade.DefaultReleasesURL)
	}
	source := env.releases()
	latest, err := source.Latest(ctx)
	if err != nil {
		return err
	}
	result := upgradeResult{Version: env.version, Latest: latest, UpgradeAvailable: upgrade.IsNewer(latest, env.version)}
	if !result.UpgradeAvailable {
		return env.print(result, [][]string{{"mobilenext " + env.version + " is the latest version."}})
	}

	program, err := env.programPath()
	if err != nil {
		return err
	}
	if check {
		return env.print(result, [][]string{{env.upgradeNotice(latest, program)}})
	}
	if upgrade.IsHomebrew(program) {
		return withHint(errHomebrew, "run `"+brewUpgradeCommand+"`")
	}

	env.progress("Downloading mobilenext " + latest + "...")
	content, err := source.Program(ctx, latest, runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return err
	}
	err = upgrade.Replace(ctx, program, content, latest)
	if errors.Is(err, fs.ErrPermission) {
		return withHint(err, "run it as a user who can write to "+filepath.Dir(program))
	}
	if err != nil {
		return err
	}
	return env.print(
		upgradeResult{Version: latest, Latest: latest, Upgraded: true},
		[][]string{{fmt.Sprintf("Upgraded mobilenext from %s to %s.", env.version, latest)}},
	)
}

func (e *runtimeEnv) releases() *upgrade.Source {
	source := &upgrade.Source{URL: upgrade.DefaultReleasesURL, UserAgent: e.userAgent()}
	if e.releasesURL != "" {
		source.URL = e.releasesURL
	}
	return source
}

// programPath is the file of this program itself, not of a link to it.
func (e *runtimeEnv) programPath() (string, error) {
	if e.program != "" {
		return e.program, nil
	}
	path, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("find this program: %w", err)
	}
	if path, err = filepath.EvalSymlinks(path); err != nil {
		return "", fmt.Errorf("find this program: %w", err)
	}
	return path, nil
}

func (e *runtimeEnv) upgradeNotice(latest, program string) string {
	command := upgradeCommand
	if upgrade.IsHomebrew(program) {
		command = brewUpgradeCommand
	}
	return fmt.Sprintf("mobilenext %s is available, and this is %s. Upgrade with: %s", latest, e.version, command)
}
