# PromDraft

[![CI](https://github.com/OpsKiln/promdraft/actions/workflows/ci.yml/badge.svg)](https://github.com/OpsKiln/promdraft/actions/workflows/ci.yml)

**Draft, review and publish Prometheus config safely.**

PromDraft is a small web UI for `prometheus.yml` and its rule files. Your files stay the source of truth: PromDraft edits them in place, keeps your comments, and needs no agent, operator or external database.

> [!NOTE]
> PromDraft is an independent project. It is not affiliated with or endorsed by the Prometheus project or the CNCF. It is new software: try it on a copy of your configuration first.

```mermaid
flowchart LR
  Draft --> Validate --> Diff --> Publish --> Reload
  Reload -- refused --> Rollback
```

## What it does

- **Scrape jobs.** One table for each job, with one row per target and one column per label. Filter, add, edit and remove targets without YAML.
- **Alert and recording rules.** Add, edit and remove rules with a form.
- **Another limit for some services or machines.** *Customize for…* splits an alert in two: the services you choose get their own limit, and all others keep the current rule. You can limit the choice to one environment or zone, such as only `prd`. No series is checked twice or left out.
- **Metrics while you write.** Search the metrics of your Prometheus, see the current values, and see how many series are past the limit before you save.
- **YAML editor.** Every setting that has no form is still there, for all managed files.
- **Checks with the Prometheus code.** The draft goes through the same parser that Prometheus uses, with warnings for risky changes.
- **Review.** A line diff and a plain list of what changes. Removing many targets or rules needs an extra confirmation.
- **Publish with rollback.** PromDraft writes the files, reloads Prometheus and puts the old files back when Prometheus refuses them.
- **History.** Compare and restore every published version.
- **Users.** Viewer, editor and admin roles, and an audit log.

## Quick start

You need Docker with Compose. This starts Prometheus and PromDraft on one machine with an example configuration:

```sh
git clone https://github.com/OpsKiln/promdraft.git
cd promdraft
sudo chown -R 65534:65534 examples/prometheus   # Linux: the container user must be able to write here
docker compose up --detach --build
docker compose logs promdraft | grep setup_token
```

Open <http://localhost:9099>, paste the setup token and create the first admin.

To use your own configuration, copy `.env.example` to `.env` and change the paths. Mount the **whole directory**, not only `prometheus.yml`.

### Without Docker

You need Go 1.26 and Bun 1.3.

```sh
cd web && bun install --frozen-lockfile && bun run build && cd ..
go build -trimpath -o promdraft .
PROMDRAFT_CONFIG_FILE=/etc/prometheus/prometheus.yml PROMDRAFT_DATA_DIR=/var/lib/promdraft ./promdraft
```

The first build takes a while, because it contains every service discovery of Prometheus. For development, `-tags minimal` leaves most of them out and builds much faster. Do not use that build for a configuration with cloud service discovery, because it refuses those sections.

### Prometheus settings

Start Prometheus with `--web.enable-lifecycle`, so that PromDraft can reload it. This flag also lets everybody who reaches the Prometheus port reload or stop it, so do not expose that port.

## Path of prometheus.yml

`PROMDRAFT_CONFIG_FILE` is the path of the main file **as PromDraft sees it**. The file can have any name. PromDraft manages this file and the `.yml`, `.yaml` and `.json` files that it names in `rule_files`, `scrape_config_files` and `file_sd_configs`, as long as they are in the same directory or below it.

Do both programs see the directory under different paths? Then set `PROMDRAFT_PROMETHEUS_CONFIG_DIR` to the directory **as Prometheus sees it**:

```sh
# On the host: /srv/monitoring/prometheus.yml. In the Prometheus container: /etc/prometheus/prometheus.yml
PROMDRAFT_CONFIG_FILE=/srv/monitoring/prometheus.yml
PROMDRAFT_PROMETHEUS_CONFIG_DIR=/etc/prometheus
```

The Overview page shows the path that PromDraft edits and the path that Prometheus has loaded. It warns when they do not match.

The path comes only from the environment. It cannot be changed in the web UI, so a stolen account cannot point PromDraft at other files.

## Map host names

There are two different cases, because two programs look up names:

| Name | Who looks it up | Where to map it |
|---|---|---|
| The Prometheus server in `PROMDRAFT_PROMETHEUS_URL` | PromDraft | `PROMDRAFT_HOSTS` |
| Scrape targets | Prometheus | The machine or container of Prometheus |

`PROMDRAFT_HOSTS` works like `/etc/hosts`. HTTPS certificates are still checked against the name:

```sh
PROMDRAFT_PROMETHEUS_URL=https://prometheus.example.internal
PROMDRAFT_HOSTS="prometheus.example.internal=192.0.2.10, other.example.internal=192.0.2.11"
```

For scrape targets, use `extra_hosts` in `compose.yaml` (there is an example line), `hostAliases` in Kubernetes, or `/etc/hosts` when Prometheus runs directly on a machine.

## Settings

| Variable | Default | Meaning |
|---|---|---|
| `PROMDRAFT_CONFIG_FILE` | `/etc/prometheus/prometheus.yml` | Main file, as PromDraft sees it |
| `PROMDRAFT_PROMETHEUS_CONFIG_DIR` | | Its directory, as Prometheus sees it, when different |
| `PROMDRAFT_PROMETHEUS_URL` | `http://127.0.0.1:9090` | Prometheus to reload and query |
| `PROMDRAFT_PROMETHEUS_USERNAME` | | Basic auth user |
| `PROMDRAFT_PROMETHEUS_PASSWORD_FILE` | | File with the basic auth password |
| `PROMDRAFT_PROMETHEUS_TOKEN_FILE` | | File with a bearer token |
| `PROMDRAFT_HOSTS` | | Fixed addresses: `name=address, name=address` |
| `PROMDRAFT_LISTEN` | `127.0.0.1:9099` (image: `:9099`) | Address of the web UI |
| `PROMDRAFT_DATA_DIR` | `data` (image: `/data`) | Users, drafts and history |
| `PROMDRAFT_TLS_CERT_FILE`, `PROMDRAFT_TLS_KEY_FILE` | | Serve HTTPS directly |
| `PROMDRAFT_TRUSTED_PROXIES` | | Addresses or networks of your TLS proxy |
| `PROMDRAFT_ALLOW_HTTP` | `false` | Allow sign-in over plain HTTP from other computers. For a test network only |
| `PROMDRAFT_EXPERIMENTAL_PROMQL` | `false` | Accept experimental PromQL functions |

### HTTPS

On `localhost`, plain HTTP is fine. From another computer, PromDraft refuses passwords without HTTPS. Either set the two TLS files, or put a proxy such as nginx or Caddy in front that sends `Host`, `X-Forwarded-For` and `X-Forwarded-Proto`, and add its address to `PROMDRAFT_TRUSTED_PROXIES`.

### Roles

| | Viewer | Editor | Admin |
|---|---|---|---|
| See the configuration, the diff and the history | ✓ | ✓ | ✓ |
| Change the draft, query metrics | — | ✓ | ✓ |
| Publish, manage users, read the audit log | — | — | ✓ |

### Forgotten password

Type the new password on standard input. The user must change it at the next sign-in.

```sh
docker compose exec -T promdraft /promdraft reset-password USERNAME < new-password.txt
```

## Security

- Secrets in the configuration are shown as `<redacted:…>` and stay unchanged when you edit around them.
- PromDraft only opens files that your configuration names, inside its directory.
- The data directory contains the published versions **with** their secrets, so that a rollback works. Protect it and its backups like the configuration itself.

Read [SECURITY.md](SECURITY.md) for the full model and for how to report a vulnerability.

## Limits

- Rule files outside the directory of `prometheus.yml` are listed as not managed. A main file that is a symbolic link to another directory does not open.
- Kubernetes ConfigMap mounts are read-only, so PromDraft cannot publish to them. Use a shared volume.
- One PromDraft manages one Prometheus configuration.
- Some mistakes only show when Prometheus loads the file. PromDraft then rolls back and shows the reason.
- The metric preview shows current values, not a graph over time.
- When you remove a customized rule, the original rule does not get those services back by itself. The dialog reminds you.
- When a form removes a rule or job, a comment above it can stay in the file.

## Development

```sh
go test -tags minimal ./...
cd web && bun run check && bun run build
```

The server is Go (`internal/`), the UI is React and TypeScript (`web/`), and the data is SQLite. The result is one binary.

## License

[Apache License 2.0](LICENSE)
