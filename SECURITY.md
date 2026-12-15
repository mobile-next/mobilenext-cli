# Security Policy

## Supported versions

Security fixes go into the latest release. Please update to it before reporting a problem.

## Reporting a vulnerability

Please **do not** open a public issue, pull request or discussion for a vulnerability.

Report it privately on GitHub:
[Report a vulnerability](https://github.com/mobile-next/mobilenext-cli/security/advisories/new).
If you cannot use GitHub, write to support@mobilenext.ai.

Please include:

- the version (`mobilenext --version`) and your operating system
- the steps or commands that reproduce it
- what an attacker could do with it

Never include a working token, or data that belongs to someone else. We will keep you informed
in the report, and credit you in the advisory if you want.

Vulnerabilities in the Mobile Next cloud service, rather than in this command line, can be
reported the same way.

## Using the CLI safely

- `mobilenext auth login` keeps your token in the operating system's keyring. With
  `--insecure-storage` it is kept in a plain text file that only your user can read.
- `mobilenext auth token` prints the token. Keep its output out of logs and shared terminals.
- In CI, set `MOBILENEXT_TOKEN` from your CI system's secret store. Never commit it.
- Screenshots, device logs and downloaded artifacts can hold private data. Check them before
  you share them.
