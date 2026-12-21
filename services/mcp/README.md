# MCP server

This is a Model Context Protocol (MCP) server that lets AI clients
(Claude Code, Claude Desktop and other MCP clients) work with a
Velociraptor deployment through a small set of tools.

## How it works

Like the LSP server (`services/lsp`), the MCP server consists of two
components:

1. The `velociraptor mcp` command, which runs locally next to the AI
   client and talks to it using the MCP protocol over stdin/stdout.
   (It can also serve MCP over HTTPS with `--listen`, which is
   deprecated: see [Serving over HTTPS](#serving-over-https).)
2. The Velociraptor API server.

The server can also serve MCP itself, over mutual TLS, with each
agent's calls made as its own Velociraptor user
([Serving from the Velociraptor server](#serving-from-the-velociraptor-server)).

Every tool call runs as VQL: each tool calls VQL plugins and
functions, such as `clients()`, `collect_client()` or `hunt()`, the
same ones artifacts, notebooks and pyvelociraptor use.
`velociraptor mcp` sends that VQL to the API's query endpoint, as the
API user in the API client config; when the server serves MCP itself,
the VQL runs in the server as the agent's own user. Either way each
plugin and function checks that user's permissions and writes its
audit records, so what a model can do is exactly what its user can
do. A watchdog (shared with the LSP server,
`grpc_client.WatchedAPIClient`) reconnects `velociraptor mcp` when the
API server stops answering.

Unlike the LSP server, `velociraptor mcp` will not run with a server
config as the superuser: it requires an API client config, so that
everything a model does is attributed to, and limited by, a named API
user.

## Tools

| Tier | Enabled by | Tools | Permissions needed |
|---|---|---|---|
| read | always | `find_clients`, `get_client`, `list_artifacts`, `get_artifact`, `list_collections`, `get_collection`, `get_results`, `list_hunts`, `get_hunt`, `get_hunt_flows`, `get_hunt_results`, `validate_vql`, `get_policy` | `read_results` |
| collect | `--enable collect` | `collect_artifact`, `cancel_collection` | `read_results` plus `collect_client` |
| hunt | `--enable hunt` | `create_hunt`, `start_hunt`, `stop_hunt` | `read_results` plus `collect_client`, and `start_hunt` to start hunts |
| query | `--enable query` | `run_vql` | `any_query` and `read_results` only (the `api` role), on its own user |
| server | `--enable server` | `collect_server_artifact` | `read_results` plus `collect_server` and each artifact's required permissions, on its own user |

`velociraptor mcp` also needs `any_query` for every tier, since it
sends every tool's VQL to the API's query endpoint: give its API user
the `api` role, which has `any_query` and `read_results`. When the
server serves MCP itself, the `reader` role is enough for the read
tier, and `run_vql` alone needs `any_query`.

A call works only if both allow it: the MCP's settings (its tiers,
confirmations and limits, from the flags of `velociraptor mcp` or the
server config's `MCP` section) and the user's permissions, which the
Velociraptor server checks on every call. `get_policy` shows both
halves, so the model, or the person reading along, can see why a tool
is missing or a call was refused: which tiers are on, whether forcing
a collection and starting a hunt ask the user, whether the query tier
may run as a user that can collect, the limits on pages, replies and
collections, and the user's roles and permissions as the server
gives them. If the server can't be asked, it still gives the MCP's
own settings, with a note saying so.

`collect_artifact` and `create_hunt` take client artifacts only: a
`client_event` artifact is a monitoring query that would run until the
collection's timeout, and `server` and `server_event` artifacts work on
the server's own data (its clients, hunts and users), which a client
doesn't have.

`collect_server_artifact` runs a `server` artifact on the server, with
its parameters, as a stored collection with client ID `server`, as the
GUI's Server Artifacts screen does. The model follows it with
`get_collection` and reads its rows with `get_results`, both with
`client_id` `server`. The server checks `collect_server` and the
artifact's own required permissions. Some server artifacts change the
server, such as `Server.Utils.DeleteClient` or
`Server.Utils.DeleteFlow` (most of those only act when a parameter
such as `ReallyDoIt` is set), so the tool is marked destructive and
the server tier should have its own API user with only the permissions
it needs.

`collect_artifact` refuses an artifact meant for another OS than the
client. If the model sets `force`, the user is asked to confirm through
the AI client (MCP elicitation); a client that cannot ask, or a user
who declines, means no collection. `--force_without_confirmation` skips
the question, for unattended agents only.

A collection is `queued` until its client picks it up (an offline
client's collections stay queued, and the reply says when the client
was last seen), then `running`, and ends `finished` or `error`.
`unresponsive` means the client took the collection but has sent no
update for over 5 minutes.

`create_hunt` always creates a paused hunt, tagged `mcp`, which only
needs `collect_client`: Velociraptor separates proposing a hunt from
starting it. A hunt can collect several artifacts, each with its own
parameters. An artifact meant for one OS only targets clients running
that OS, so a hunt's OS specific artifacts must all be for the same OS;
`Generic.` artifacts can go with any of them. `start_hunt` needs the `start_hunt` permission and asks the
user to confirm, saying how many clients the hunt will reach; a client
that cannot ask, or a user who declines, means the hunt stays paused.
`--start_hunt_without_confirmation` skips the question, for unattended
agents only.

`validate_vql` checks VQL with `vql_check()` without running it.
`run_vql` runs VQL on the server like a notebook cell: it validates
the query first and refuses one with errors, then returns at most
`--page_rows` rows and stops the query there. The server stops a query
a few seconds before `--call_timeout`, so a slow query returns the
rows it had with a note rather than failing as if the server were
down. The rows aren't stored, so there is no next page; the model is
told to narrow the query instead. The query runs with the API user's
own permissions, so with only the built-in `api` role (`any_query`
and `read_results`) it can read and process data on the server but
not run programs, write files, collect from clients or start hunts.

Give the query tier its own API user, which means its own `velociraptor
mcp`: one process runs as one API user, whatever tiers it enables. VQL
has its own `collect_client()` and `hunt()` functions, so a user that
has `any_query` together with `collect_client` or `start_hunt` can
collect and start hunts through `run_vql`, without the confirmations,
OS check and limits of the collect, hunt and server tools. So
`velociraptor mcp` refuses to start with `--enable query` together with
`collect`, `hunt` or `server`.

With the query tier on, it also asks the server what its API user may
do, in its own org and in every other org it belongs to, since
`query(org_id=...)` can move a query there. That also catches a
query-only process run as a user that can collect, or two processes
sharing one API user. The rule is the built-in `api` role: the user
may have `any_query` and `read_results`, and nothing else. VQL can
reach almost every other permission one way or another: labeling a
client can put it into a running hunt, `artifact_set()` changes what
runs on clients, `query(runas=...)` runs as another user, and the
admin permissions grant the rest. So every other permission is
refused, the ones Velociraptor adds later among them, and so are the
built-in `analyst`, `investigator` and `administrator` roles. If the
server can't be reached at start, `velociraptor mcp` starts anyway,
and `run_vql` asks before its first query and runs none until the
server answers. If the server answers but can't say what the user may
do, in some org or at all, it starts with a warning that says why,
and `run_vql` refuses until it can. It asks again every 5 minutes, so a permission granted
to the user later is seen then.

`--allow_query_with_collect` allows both anyway; `velociraptor mcp` then
prints a warning on every start and records it in the `--log` file.

`find_clients`, `list_collections`, `list_hunts`, `get_results`,
`get_hunt_flows` and `get_hunt_results` page with `start_row`. While
there is more, a reply gives `next_start_row`; the total comes on the
last page, since most of the VQL plugins behind these tools don't
count ahead.

Collections and hunts a model starts are limited by `--collect_max_rows`,
`--collect_max_upload`, `--collect_timeout` and `--collect_cpu_limit`.
Every reply is kept under `--reply_bytes` so results do not flood the
model's context.

## Getting started

### 1. Create an API user

Give each person (or automated agent) their own API user, with only
the permissions it needs. `velociraptor mcp` runs every tool as VQL
through the API's query endpoint, as pyvelociraptor does, so the user
needs the `api` role (`any_query` and `read_results`). Each VQL plugin
and function still checks its own permission, so without the grants
below the user can read but not collect. On the server:

```bash
velociraptor --config server.config.yaml config api_client \
    --name mcp-alice --role api mcp-alice.api.yaml

# Only to allow collections and paused hunts:
velociraptor --config server.config.yaml acl grant mcp-alice \
    '{"collect_client": true}' --merge

# Only to allow starting hunts as well:
velociraptor --config server.config.yaml acl grant mcp-alice \
    '{"start_hunt": true}' --merge

# For the query tier, when the user above has grants: a separate API
# user with only the api role:
velociraptor --config server.config.yaml config api_client \
    --name mcp-alice-query --role api mcp-alice-query.api.yaml
```

`acl show mcp-alice` should list `any_query` and `read_results`, plus
`collect_client` for the collect and hunt tiers and `start_hunt` to
start hunts, and nothing else. The query tier's user should list only
`any_query` and `read_results`, the `api` role. Do not use the
`investigator` or `administrator` roles: they allow far more.
`investigator` can start hunts, label clients and edit notebooks;
`administrator` can also change artifacts and server settings. A user
without `any_query`, such as one with only the `reader` role, gets
an error from every tool.

The `.api.yaml` file holds a private key. Treat it like a password:
mode 0600, never in git, chat or shared drives.

The MCP's confirmations and limits only bind an agent that can't
reach the key or the API some other way. An agent that can run shell
commands as you can read a 0600 file as you. To keep the key out of
its reach, run `velociraptor mcp` on another host: over SSH (set the
client's command to `ssh mcp-host velociraptor --api_config ... mcp
...`; a `command=` entry in that host's `authorized_keys` pins the
SSH key to that one command, tiers included), or let the server serve
MCP itself (see
[Serving from the Velociraptor server](#serving-from-the-velociraptor-server)),
where no API key leaves the server. Either way, whatever lets the
agent reach the MCP (the SSH key, or the client certificate) needs
the same care: an agent that can use it directly can answer its own
confirmations.

### One person or many agents

| Setup | API users | MCP entries |
|---|---|---|
| One person, watching each call | one with `api` plus the grants above; a second with only `api` for the query tier | one per API user |
| The same, with subagents to keep large results out of the conversation | the same | the same, shared |
| Agents with different trust, or nobody watching each call | one per role, for example `api` for triage and analysis, `api` plus `collect_client` for a responder | one per API user; give each subagent only its own entries |

Tiers are fixed by `--enable` in the client's config, never by a tool
argument, so an agent can't choose its own. When agents share an API
user, only the AI client's tool lists keep them apart; separate API
users let Velociraptor enforce it.

### 2. Make sure the API is reachable

`velociraptor mcp` runs next to the AI client and connects to the
server's API, which listens on `127.0.0.1:8001` by default. `config
api_client` writes that address into the key file, so:

* **AI client on the server host:** nothing to change.
* **AI client on another machine** (an analyst's laptop): expose the
  API in `server.config.yaml`, restart the server, and create the key
  after that change so it carries the right address:

  ```yaml
  API:
    hostname: vr.example.com   # the name or IP the laptop connects to
    bind_address: 0.0.0.0
    bind_port: 8001
  ```

  Connections need a certificate signed by the server's CA, but still
  allow port 8001 only from trusted networks. Check the key with
  `grep api_connection_string mcp-alice.api.yaml`: it should show
  `vr.example.com:8001`, not `127.0.0.1:8001`.

### 3. Connect the AI client

The AI client starts `velociraptor mcp` itself when a session begins;
you never run it by hand. Use absolute paths, the same Velociraptor
version as the server, and leave out `--enable collect` for a
read-only user.

Claude Code:

```bash
claude mcp add velociraptor --scope user -- /path/to/velociraptor \
    --api_config /path/to/mcp-alice.api.yaml mcp \
    --enable collect --log /path/to/mcp-calls.log
```

Claude Desktop and other MCP clients: add a local (stdio) server to the
client's configuration, then restart the client completely.

```json
{
  "mcpServers": {
    "velociraptor": {
      "command": "/path/to/velociraptor",
      "args": ["--api_config", "/path/to/mcp-alice.api.yaml",
               "mcp", "--enable", "collect",
               "--log", "/path/to/mcp-calls.log"]
    }
  }
}
```

On Windows, double the backslashes in JSON paths
(`"C:\\Tools\\velociraptor.exe"`).

In the client, let the read tools run without asking, and keep the
collect, hunt and `run_vql` tools on ask every time.

### 4. Check it works

Ask the model "Which Velociraptor clients can you see?". It should call
`find_clients`, and the call should appear in the `--log` file.

| Symptom | Likely cause | Fix |
|---|---|---|
| Every call fails with a connection error | The key points at `127.0.0.1:8001` from another machine, or the port is blocked | Step 2 |
| The client shows the server as failed at start | A relative path, a binary without `mcp`, or a file that is not an API client config | Run the configured command by hand |
| `PermissionDenied ... COLLECT_CLIENT` | `--enable collect` without the `collect_client` permission | Grant it, or drop `--enable collect` |
| `PermissionDenied ... COLLECT_SERVER` | `--enable server` without the `collect_server` permission | Grant it, or drop `--enable server` |
| `--enable query with collect ...` at start | The query tier enabled together with `collect`, `hunt` or `server` | Run `query` as its own `velociraptor mcp` with its own API user, or pass `--allow_query_with_collect` |
| `--enable query: API user ... has more than the api role` at start, or `run_vql is refused` | The query tier's API user has a permission besides `any_query` and `read_results`, in some org | Give the query tier its own API user with only the `api` role, or pass `--allow_query_with_collect` |
| A tool is missing, or a call is refused and it's unclear why | A tier is off, or the API user lacks a permission | Ask the model to call `get_policy` |
| "no answer from the Velociraptor server" | The server was busy or unreachable for `--call_timeout` | Check the server; the watchdog reconnects on its own |

## Serving over HTTPS

`--listen` is deprecated and will be removed in a later release. To
serve MCP over the network, use
[Serving from the Velociraptor server](#serving-from-the-velociraptor-server)
instead: each agent has its own certificate and works as its own
user.

With `--listen`, `velociraptor mcp` serves MCP over HTTP (the MCP
streamable HTTP transport, at `/mcp`) instead of stdin/stdout. You
start it yourself on a host that holds the `.api.yaml`; the AI client
connects to it and holds only a bearer token. Without `--listen`
nothing changes.

Everything else works as over stdio: the API user, `--enable` and the
limits are fixed when the process starts, and confirmations still go
to the person through the AI client. Everyone with the token uses the
MCP as that one API user, so for different users or tiers run one
process each, on its own port with its own token.

On the MCP host:

```bash
(umask 077; openssl rand -hex 32 > mcp-alice.token)  # private from the start
chmod 600 mcp.key
velociraptor --api_config mcp-alice.api.yaml mcp --enable collect \
    --listen 0.0.0.0:8443 --token_file mcp-alice.token \
    --tls_cert mcp.crt --tls_key mcp.key --log mcp-calls.log
```

In Claude Code, with the token in an environment variable. The
single quotes keep the token out of Claude Code's config: it stores
`${VELO_MCP_TOKEN}` and reads the variable when it connects.

```bash
claude mcp add --transport http velociraptor \
    https://mcp-host.example.com:8443/mcp \
    --header 'Authorization: Bearer ${VELO_MCP_TOKEN}'
```

* **The token** is required. Requests without it, or with another,
  get 401 and a line in the `--log` file. It refuses to start if the
  token holds fewer than 32 characters, fewer than 8 different ones,
  or anything but printable ASCII, or, on Linux and macOS, if the
  token file or the TLS key can be read by other users (on Windows,
  check the files' permissions yourself, and note that `>` in Windows
  PowerShell 5.1 writes UTF-16: use `| Set-Content -Encoding ascii`
  instead). To change the token,
  change the file and restart.
* **The token is a credential.** HTTPS keeps the API key off the AI
  client's machine, and limits such as `--collect_max_rows` still
  apply to anyone with the token. But an agent that can read the
  token, for example from an environment variable or a config file
  while it runs shell commands as you, can call the MCP itself and
  answer its own confirmations. For confirmations to bind an agent,
  keep the token out of its reach too.
* **TLS** is required unless the address is a loopback address, since
  every request carries the token. Use a certificate the AI client
  trusts. To let something else handle TLS, listen on `127.0.0.1`
  behind a reverse proxy on the same host, or reach it through an SSH
  tunnel (`ssh -L 8443:127.0.0.1:8443 mcp-host`).
* **Web pages are refused,** as the MCP spec requires: requests with
  an `Origin` header, or a `Sec-Fetch-Site` header other than `none`,
  get 403, token or not, so a malicious page can't use your browser
  to reach the MCP. This guards against web pages only: any other
  program can leave these headers out, and what stops it is the token
  (and TLS).
* **A client in a browser or webview** sends an `Origin` header. List
  its origin with `--allowed_origins https://app.example.com` (exact
  origins, comma separated; `*`, `null`, and `http://` other than
  `localhost` are refused). Requests from
  a listed origin get CORS headers so the browser lets the client read
  the replies, and they still need the token.
* **Sessions** that see no request for `--session_timeout` are closed;
  the AI client starts a new one.
* **Clients:** any MCP client that can send an `Authorization` header,
  such as Claude Code; one that sends an `Origin` header needs
  `--allowed_origins`. Clients that only connect with OAuth, such as
  claude.ai connectors, are not supported.

## Serving from the Velociraptor server

The server can serve MCP itself, on a port of its own, instead of a
separate `velociraptor mcp` process. Agents connect with a client
certificate from the Velociraptor CA, the same kind the gRPC API
uses, and each certificate names a Velociraptor user:

* **Calls run as the agent's own user.** Every tool call runs as VQL
  in the server as the user the certificate names, so each VQL plugin
  and function checks that user's permissions and writes its audit
  records under that user's name, as in a notebook. `run_vql` also
  needs `any_query`, as the API's query endpoint does. There is no API
  key file outside the server.
* **The user needs the `mcp` permission** in the org it calls. No
  built-in role includes it, `administrator` included: grant it on
  purpose. It is checked on every request, so taking it away cuts off
  sessions already open ([when changes apply](#when-changes-apply)).
* **The certificate must be the one issued to its user** by `config
  api_client`. It is checked against the Velociraptor CA and the
  fingerprint pinned to the user. Unlike the gRPC API, a user with no
  pinned certificate, such as one made in the GUI, is refused: every
  client config carries a certificate from the same CA. For the same
  reason the service doesn't start if
  `Security.disable_api_certificate_pinning` is set. The server's own
  identities and locked users are refused too.
* **Tiers and limits** come from the `MCP` section of the server
  config and apply to everyone; each user's own permissions limit what
  the tiers can do.

### 1. Turn the service on

In `server.config.yaml`, then restart the server:

```yaml
MCP:
  bind_address: 0.0.0.0    # or 127.0.0.1 for agents on the server host
  bind_port: 8443          # required; can't share the frontend or GUI port
  enable: [collect]        # tiers beyond read: collect, hunt, server, query
```

The service presents the frontend's certificate
(`Frontend.tls_certificate_filename`) if one is set, and otherwise one
from the Velociraptor CA for `Frontend.hostname`: agents must connect
by that name. `GUI.allowed_cidr`, if set, applies to the service too,
by the connection's own address; a forwarded-for header is never
trusted, since no proxy can sit in front of mutual TLS. The server's
log shows `Launched MCP service on https://...`. With several
frontends, only the master serves MCP.

### 2. Issue a certificate to each agent

```bash
velociraptor --config server.config.yaml config api_client \
    --name agent-alice --role reader agent-alice.api.yaml
velociraptor --config server.config.yaml acl grant agent-alice \
    '{"mcp": true}' --merge
```

Add `collect_client`, `start_hunt` or `collect_server` as in
[Create an API user](#1-create-an-api-user) for the tiers you enable.
For the query tier, the user must hold only the `api` role, plus
`mcp`, unless `allow_query_with_collect` is set.

To grant the permission in another org, use the org's user settings
in the GUI, or VQL on the server:

```sql
SELECT user_grant(user='agent-alice', orgs=['O1234'],
                  roles=['reader'], policy=dict(mcp=TRUE))
FROM scope()
```

Give the roles in `roles`, not inside `policy`: a one-item list
inside a `dict()` reaches `user_grant()` as a string, and the roles
are dropped without an error.

The AI client needs the certificate, its key and the CA certificate as
PEM files. Take them out of the `.api.yaml`, and keep the key as
private as the file it came from:

```bash
for k in ca_certificate client_cert client_private_key; do
  (umask 077; awk -v k="$k" '$0 ~ "^"k": " {f=1; next}
      /^[^ ]/ {f=0} f {sub(/^ +/, ""); print}' \
      agent-alice.api.yaml > "agent-alice.$k.pem")
done
```

To cut an agent off, take away its `mcp` permission. To replace its
certificate, issue a new one with `config api_client`: the new
fingerprint is pinned and the old certificate stops working.

#### When changes apply

The server keeps users and permissions in memory. A change made
through the server (the GUI, VQL on the server, or the API) applies to
the next request. A change made with the `velociraptor` command line
against a running server's data, such as `acl grant` or `config
api_client`, applies when the server next reloads them: within
`Defaults.acl_lru_timeout_sec`, 300 seconds by default. Until then a
re-issued certificate is refused and the old one still works. The
gRPC API behaves the same way.

### 3. Connect Claude Code

Claude Code reads the client certificate from environment variables,
which must be set when it starts:

```bash
export CLAUDE_CODE_CLIENT_CERT=/path/to/agent-alice.client_cert.pem
export CLAUDE_CODE_CLIENT_KEY=/path/to/agent-alice.client_private_key.pem
# Only if the service's certificate is from the Velociraptor CA:
export NODE_EXTRA_CA_CERTS=/path/to/agent-alice.ca_certificate.pem

claude mcp add --transport http velociraptor https://vr.example.com:8443/mcp
```

`NODE_EXTRA_CA_CERTS` makes Claude Code trust the Velociraptor CA for
every connection it makes, not just this one: anyone with the CA's key
could then impersonate any site to it. Where you can, give the
frontend a certificate from a public CA
(`Frontend.tls_certificate_filename`) and leave it out.

`/mcp` serves the root org; `/mcp/O1234` serves org `O1234`. Add one
entry for each org the agent works in. `claude mcp list` shows
`Connected`, or the reason for a refusal.

Clients that can't present a client certificate, such as claude.ai
and Claude Desktop connectors, can't connect.

### Configuration

| Field | Default | Meaning |
|---|---|---|
| `bind_address` | all addresses | Address to listen on |
| `bind_port` | none | Port to listen on; the service is off unless it is set |
| `enable` | none | Tiers beyond read: `collect`, `hunt`, `query`, `server` |
| `allow_query_with_collect` | off | As `--allow_query_with_collect` |
| `force_without_confirmation` | off | As `--force_without_confirmation` |
| `start_hunt_without_confirmation` | off | As `--start_hunt_without_confirmation` |
| `collect_max_rows` | 10000 | As `--collect_max_rows` |
| `collect_max_upload_bytes` | 104857600 | As `--collect_max_upload` |
| `collect_timeout` | 600 | As `--collect_timeout` |
| `collect_cpu_limit` | 50 | As `--collect_cpu_limit` |
| `call_timeout` | 60 | As `--call_timeout` |
| `session_timeout` | 3600 | As `--session_timeout` |

### Refusals

A refused MCP request gets a JSON-RPC error with the reason, which
Claude Code shows as `-32001: ...`. An HTTP 401 or 403 would instead
send it to sign in with OAuth.

| Message | Cause | Fix |
|---|---|---|
| A TLS handshake error, and one in the server's log | No client certificate, or one from another CA | Step 3; check the environment variables were set before Claude Code started |
| A certificate name or trust error | The URL's host isn't `Frontend.hostname`, or `NODE_EXTRA_CA_CERTS` is missing | Connect by `Frontend.hostname`, or set `Frontend.tls_certificate_filename` |
| `the client certificate is not the one issued to its user` | A replaced certificate, one not issued by `config api_client`, or a user with no certificate from it, such as one made in the GUI | Issue one with `config api_client` |
| `user ... does not have the MCP permission in org ...` | No `mcp` in that org, or no such org | Step 2 |
| `user ... is locked` | The user's record is locked | Unlock the user |
| `PermissionDenied ...` in a tool's result | The user lacks the permission for that call | Grant it, or leave the tier out |

## Flags

| Flag | Default | Meaning |
|---|---|---|
| `--enable` | none | Tiers to enable besides read: `collect`, `hunt`, `query`, `server` |
| `--log` | none | Write one JSON line per tool call to this file |
| `--collect_max_rows` | 10000 | Row limit for each collection a model starts, and for each client in a hunt |
| `--collect_max_upload` | 104857600 | Upload byte limit for each collection |
| `--collect_timeout` | 600 | Seconds before a collection is stopped |
| `--collect_cpu_limit` | 50 | Endpoint CPU limit, in percent |
| `--reply_bytes` | 24576 | Largest reply sent to the model |
| `--page_rows` | 200 | Most rows in one page of results |
| `--call_timeout` | 60 | Seconds before a tool call with no answer from the server fails |
| `--force_without_confirmation` | off | Let `force` run without asking the user; unattended agents only |
| `--start_hunt_without_confirmation` | off | Let `start_hunt` run without asking the user; unattended agents only |
| `--listen` | none | Deprecated. Serve MCP over HTTP on this `host:port` instead of stdin/stdout |
| `--token_file` | none | With `--listen`: file holding the bearer token callers must send |
| `--tls_cert`, `--tls_key` | none | With `--listen`: TLS certificate and key (PEM); required unless the address is loopback |
| `--session_timeout` | 3600 | With `--listen`: seconds before an idle session is closed |
| `--allowed_origins` | none | With `--listen`: web origins whose requests are accepted (with CORS), for a client in a browser or webview; they still need the token |
| `--allow_query_with_collect` | off | Allow `--enable query` together with `collect`, `hunt` or `server`, or with an API user that has more than the `api` role, which lets `run_vql` collect without those tools' confirmations |

## Logging

`--log` writes one JSON line per tool call: the API user, the tool,
its arguments, how long it took, the reply size and any error. When
the server refused part of a call that otherwise worked, such as a
`collect_client()` or `label()` inside a `run_vql` query, the line also
lists those refusals under `denied`. Over HTTP each line also has the
`session` and the caller's `remote` address, and requests refused
for a missing or wrong token, or for coming from a browser, are logged
as `rejected request`: up to 10 a minute, with the rest counted in a
`rejected requests not logged` line.
Collections and hunts are also in the server's audit log
(`Server.Audit.Logs`) under the API user's name.

When the server serves MCP, tool calls and rejected requests go to the
frontend's log, with the user and org on each line, and refused
certificates and permissions are also written to the audit log: up to
10 a minute, with the rest counted in a line in the frontend's log.

## Tests

`go test ./services/mcp/` runs the tools against a fake VQL backend,
over the MCP protocol through an in-memory transport and over HTTP,
and in process against a test server's real VQL plugins and
functions (`local_test.go`). The tool list is a
golden fixture (`fixtures/TestToolList.golden`): update it with
`-update` when a tool changes on purpose.

`go test ./api/ -run TestMCPService` starts the server's MCP service
over mutual TLS and checks certificates, the `mcp` permission, locked
users, sessions and orgs.

`bin/mcp_test.go` runs the real binary against a running server when
`VELOCIRAPTOR_API_CONFIG` names an API client config.
