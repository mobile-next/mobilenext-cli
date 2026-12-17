## [1.2.0](https://github.com/mobile-next/mobilenext-cli/releases/tag/v1.2.0) (2026-12-17)
* Feat: `device crashes list` lists the crash reports on a device, and `device crashes get <crash-id>` prints one with its stack trace. An id the device does not have is `crash_not_found`, exit 5 ([#16](https://github.com/mobile-next/mobilenext-cli/pull/16))
* Feat: `device allocate` links to the session's page in the web console, where you can watch the device: a Web row in the table, and `webUrl` in the JSON ([#17](https://github.com/mobile-next/mobilenext-cli/pull/17))

## [1.1.0](https://github.com/mobile-next/mobilenext-cli/releases/tag/v1.1.0) (2026-12-17)
* Feat: `--snapshot` on the `device io` actions prints the screen once the action is done, in the same command: `mobilenext device io tap @e5 --snapshot`. It prints as `device snapshot` does, and with `--json` the screen is in the `snapshot` field ([#15](https://github.com/mobile-next/mobilenext-cli/pull/15))
* Feat: `device allocate` says how long a device usually takes to start: 30 seconds on Android and 100 seconds on iOS ([#15](https://github.com/mobile-next/mobilenext-cli/pull/15))

## [1.0.1](https://github.com/mobile-next/mobilenext-cli/releases/tag/v1.0.1) (2026-12-17)
* Chore: Removed `--jq`. Use `--json`, the default when stdout is not a terminal, and parse it ([#14](https://github.com/mobile-next/mobilenext-cli/pull/14))
* Chore: `$MOBILENEXT_DEVICE` and `$MOBILENEXT_SANDBOX` are gone. Commands still act on your only device or sandbox; with two or more, pass `--device` or `--sandbox` ([#14](https://github.com/mobile-next/mobilenext-cli/pull/14))

## [1.0.0](https://github.com/mobile-next/mobilenext-cli/releases/tag/v1.0.0) (2026-12-16)
* Feat: an install script for Windows: `irm https://mobilenext.ai/install.ps1 | iex` ([#9](https://github.com/mobile-next/mobilenext-cli/pull/9))
* Feat: the install script for macOS and Linux has a short address too: `curl -fsSL https://mobilenext.ai/install.sh | sh`
* Feat: `auth login` and `auth status` name the organization, with its id in brackets. The JSON has `user.organizationName` ([#12](https://github.com/mobile-next/mobilenext-cli/pull/12))
* Feat: `mobilenext help exit-codes` lists the exit codes, which `mobilenext --help` no longer does ([#11](https://github.com/mobile-next/mobilenext-cli/pull/11))

## [0.10.0](https://github.com/mobile-next/mobilenext-cli/releases/tag/v0.10.0) (2026-12-16)
* Feat: `mobilenext upgrade` installs the latest release, and once a day a command says when there is one. `MOBILENEXT_NO_UPDATE_CHECK=1` turns that off ([#8](https://github.com/mobile-next/mobilenext-cli/pull/8))
* Feat: an install script for macOS and Linux ([#7](https://github.com/mobile-next/mobilenext-cli/pull/7)), and a Homebrew tap: `brew install mobile-next/tap/mobilenext`
* Feat: releases have a `checksums.txt` ([#7](https://github.com/mobile-next/mobilenext-cli/pull/7))

## [0.9.0](https://github.com/mobile-next/mobilenext-cli/releases/tag/v0.9.0) (2026-12-15)
* Fix: `auth logout` revokes the token on the server, so no copy of it works any more. Its JSON has a new field, `revoked` ([#5](https://github.com/mobile-next/mobilenext-cli/pull/5))

## [0.2.0](https://github.com/mobile-next/mobilenext-cli/releases/tag/v0.2.0) (2026-12-15)
* Breaking: the JSON of `sandbox list`, `get` and `allocate` has new field names: `sessionId` is now `session` (`null` instead of `""` for none), `allocatedBy` is `userEmail`, and `allocatedAt` is `createdAt` ([#4](https://github.com/mobile-next/mobilenext-cli/pull/4))
* Feat: the sandbox JSON also has `user` and `userName`, and `sandbox get` and `allocate` show the user ([#4](https://github.com/mobile-next/mobilenext-cli/pull/4))

## [0.1.0](https://github.com/mobile-next/mobilenext-cli/releases/tag/v0.1.0) (2026-12-15)
* Feat: first version of `mobilenext`, with the `auth`, `app`, `file`, `session`, `device`, `artifact`, `billing` and `docs` commands ([#1](https://github.com/mobile-next/mobilenext-cli/pull/1))
* Feat: `sandbox` commands to allocate a Mac in the cloud, run commands on it and copy files in and out ([#3](https://github.com/mobile-next/mobilenext-cli/pull/3))
* Feat: zips for Linux, macOS and Windows, each on amd64 and arm64 ([#2](https://github.com/mobile-next/mobilenext-cli/pull/2))
