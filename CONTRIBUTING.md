# Contributing to mobilenext-cli

Thanks for your interest in contributing! This document covers the basics for getting set up and
submitting changes.

## Code of Conduct

This project adheres to the [Contributor Covenant](CODE_OF_CONDUCT.md). By participating, you
agree to keep the community welcoming and respectful.

## Reporting bugs and requesting features

- Search [existing issues](https://github.com/mobile-next/mobilenext-cli/issues) before opening a
  new one.
- Open one issue per bug or feature request.
- For bugs, include the output of `mobilenext --version`, your OS, the exact command, what it
  printed and what you expected. Remove tokens and other private data first.
- For larger features, please open an issue to discuss the design before sending a pull request.

## Reporting security issues

Please **do not** file public GitHub issues for security vulnerabilities. See
[SECURITY.md](SECURITY.md) for how to report them privately.

## Development setup

You need `make`, a C compiler for the race detector, and Go, in the version that
[go.mod](go.mod) names or newer.

```sh
git clone https://github.com/mobile-next/mobilenext-cli.git
cd mobilenext-cli
make build        # ./mobilenext
make check        # tidy, lint, test, build
make fmt          # format the code
make vulncheck    # scan for known vulnerabilities
make help         # the rest
```

`make lint` and `make vulncheck` install their pinned tools into `GOPATH/bin` on first use.

The tests run against a fake API. They need no account and use no paid device minutes. Commands
you run by hand against the real service do: release devices and sandboxes when you are done.

## Submitting changes

- Branch off `main` and open a pull request when ready.
- Keep pull requests focused: one concern per pull request.
- Add or update tests for what you change.
- Run `make check` before pushing. CI runs it too, along with `make vulncheck` and the tests on
  macOS and Windows.
- Sign your commits. See GitHub's guide to
  [signing commits](https://docs.github.com/en/authentication/managing-commit-signature-verification/signing-commits).
- Scripts depend on command names, JSON fields, error codes and exit codes. Say so clearly in the
  pull request when you change one.

## License

By contributing, you agree that your contributions will be licensed under the
[Apache License 2.0](LICENSE).
