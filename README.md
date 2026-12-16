# mobilenext-cli

The command line for the [Mobile Next](https://mobilenext.ai) cloud.

## Install

With [Homebrew](https://brew.sh), on macOS and Linux:

```sh
brew install mobile-next/tap/mobilenext
```

Or with the install script:

```sh
curl -fsSL https://raw.githubusercontent.com/mobile-next/mobilenext-cli/main/install.sh | sh
```

It uses Homebrew if you have it. If not, it checks a download against the checksums of the
release, puts `mobilenext` in `~/.mobilenext/bin` and adds that to your `PATH`. The top of
[install.sh](install.sh) lists the variables that change this.

On Windows, in PowerShell:

```powershell
irm https://raw.githubusercontent.com/mobile-next/mobilenext-cli/main/install.ps1 | iex
```

Or from any other terminal, and then open a new one:

```bat
powershell -ExecutionPolicy Bypass -Command "irm https://raw.githubusercontent.com/mobile-next/mobilenext-cli/main/install.ps1 | iex"
```

It checks the download in the same way, and puts it in `%LOCALAPPDATA%\mobilenext\bin`.

## Use

```sh
mobilenext auth login
mobilenext file upload ./app-release.apk --branch main
mobilenext app list --platform ios
mobilenext device allocate --platform android --app ./app-release.apk --launch
mobilenext device snapshot                    # what is on the screen, with refs
mobilenext device io tap @e5
mobilenext device screenshot -o home.png
mobilenext device release                     # stops the paid minutes
```

| Command | What it does |
| --- | --- |
| `auth` | `login`, `logout`, `status`, `token` |
| `app` | `list`, `get` |
| `file` | `upload`, `list`, `get`, `download`, `update`, `delete`, `usage` |
| `session` | `list`, `get` |
| `device` | `allocate`, `list`, `get`, `release`, `models`, `install` |
| | `snapshot`, `screenshot`, `url`, `logs`, `orientation` |
| | `app`: `list`, `foreground`, `launch`, `terminate`, `uninstall` |
| | `io`: `tap`, `doubletap`, `longpress`, `swipe`, `drag`, `pinch`, `button`, `keys`, `text`, `fill`, `keyboard`, `clipboard` |
| `sandbox` | `allocate`, `list`, `get`, `release`, `exec`, `push`, `pull` |
| `artifact` | `list`, `get`, `download`, `delete` |
| `billing` | `balance`, `usage` |
| `upgrade` | upgrades the command line itself; `--check` only looks |

Device commands act on `--device`, else `$MOBILENEXT_DEVICE`, else your only device. Sandbox
commands do the same with `--sandbox` and `$MOBILENEXT_SANDBOX`.

## Scripts and CI

Set `MOBILENEXT_TOKEN` to an API key instead of logging in.

Output is JSON when piped, or with `--json`, and `--jq` filters it. The exceptions are
`device snapshot`, `docs` and `auth token`, which print text, and `--output -`, which writes
the bytes of a file. `sandbox exec` passes on the output and the exit code of the command. Errors are then JSON on
stderr: `{"error":{"code","message","hint"}}`, where `hint` says what to run next.
The error is the last line; a warning can come before it, and progress is only shown in a
terminal. `mobilenext help exit-codes` lists the exit codes, and `mobilenext docs --full` prints the whole
reference on one page.

```sh
file=$(mobilenext file upload ./app.apk --jq .id)
```

## Upgrading

`mobilenext upgrade` installs the latest release, after checking it against the checksums of that
release. Once a day, a command also looks for a newer version on GitHub and says so on stderr. It
does that in a terminal and for coding agents, not in scripts or CI. Set
`MOBILENEXT_NO_UPDATE_CHECK=1` to turn it off.

## Releasing

Push a tag such as `v1.0.0`. GitHub Actions runs the checks and publishes a release with one
zip each for Linux, macOS and Windows, on amd64 and arm64, and their `checksums.txt`. `make dist`
builds the same files.

## Development

```sh
make check    # tidy, lint, test, build
make fmt
make help     # the rest
```

`make lint` installs a pinned golangci-lint into `GOPATH/bin` on first use. Every linter is on;
the few that are off have their reason in `.golangci.yml`.

- `internal/api`: the API client. The REST contract is `mobilefleet-server/public-api.json` in
  the backend repository. Controlling a device goes through `/rpc`, which that file does not
  cover: the methods are mobilecli's.
- `internal/auth`: the login flows and the stored token.
- `internal/cli`: the commands.

## License

[Apache 2.0](LICENSE)
