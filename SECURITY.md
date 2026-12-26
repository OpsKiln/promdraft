# Security

## Report a vulnerability

Please do not open a public issue. Use **Security → Report a vulnerability** in this repository, which starts a private report. Describe the version, the steps and the impact. Do not include real secrets or real configuration.

Only the latest version on `main` gets fixes for now.

## What PromDraft protects

PromDraft can change what your monitoring collects and which alerts fire, and it reads files that can contain passwords. These are the rules it follows.

**Files**
- All file access stays inside the directory of `prometheus.yml`. Neither `..` nor a symbolic link leads out of it.
- Only `.yml`, `.yaml` and `.json` files that the configuration names can be opened.
- The path and the Prometheus address come from the environment, never from the web UI.

**Secrets in the configuration**
- The browser gets a marker such as `<redacted:0123456789abcdef>` instead of a secret. This also applies to diffs, history and error messages.
- A marker only turns back into its secret under the same setting. When PromDraft cannot do that with certainty, it refuses the change.
- A file whose secrets cannot be hidden is not shown.

**Accounts**
- The first admin needs a one-time token from the server log.
- Passwords have at least 12 characters and are stored with Argon2id. Sign-in attempts are limited for each user and address.
- Sessions end after 12 hours, or after 2 hours without use. Only a hash of the session token is stored. The cookie is `HttpOnly` and `SameSite=Strict`, and `Secure` with HTTPS.
- Passwords over plain HTTP are refused, except on the same computer or with `PROMDRAFT_ALLOW_HTTP=true`.
- Requests from other sites are refused, and a strict Content Security Policy is set.

**Changes**
- Editors change the draft. Only admins publish.
- Every publish is validated, recorded and rolled back when Prometheus refuses it.
- When somebody else changed the draft or the file on disk, PromDraft stops instead of overwriting.

## What you must protect

- **The data directory.** It contains password hashes and the published versions, including their secrets in plain text.
- **The Prometheus port.** `--web.enable-lifecycle` has no password. Everybody who reaches the port can reload or stop Prometheus.
- **Editor accounts.** Editors can run queries against your Prometheus and so read all its metrics. The queries are read-only and limited in time, size and number.
- **Admin accounts.** An admin decides which addresses Prometheus contacts, and which files on its machine it uses as credentials. Give this role only to people who may already do that.
- **The network.** Use HTTPS, and do not put PromDraft on the public internet.
- **Trusted proxies.** Only list proxies that you control in `PROMDRAFT_TRUSTED_PROXIES`, because PromDraft believes the client address they send.
