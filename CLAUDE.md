# Slack MCP Server

Go-based MCP server for Slack workspace interaction using session tokens (xoxc/xoxd). No OAuth, no bot permissions, no admin approval.

## Build

```bash
make build              # Build for current platform
make build-all-platforms # Cross-compile (darwin/linux/windows x amd64/arm64)
make test               # Run tests
make format             # Format code
make tidy               # Tidy go modules
make clean              # Remove build artifacts
make npm-publish NPM_TOKEN=... # Publish to npm
```

## Architecture

- `cmd/slack-mcp/` — Entry point, transport selection (stdio/sse), setup command
- `pkg/server/` — MCP server, tool registration
- `pkg/provider/` — Slack API client, two-phase channel caching
- `pkg/features/` — Tool implementations
- `pkg/text/` — Text processing utilities
- `npm/` — npm wrapper packages (platform binary resolver)

## Tools

| Tool | Kind | What it does |
|------|------|-------------|
| `inbox` | noun | What needs you: `view='new'` (since your last dismiss), `'unreads'`, `'mentions'` |
| `messages` | noun | Conversation content: `target=` reads in full, `+around=` context, `+since=` time window, `query=` raw Slack search syntax (passed as written) plus resolved filters `in`, `from`, `after`, `before`, `has` (link, pin, :emoji:), `thread`; `scheduled=true` lists your pending scheduled messages, soonest first, and never your unsent composer drafts (ADR-016) |
| `estate` | noun | Workspace shape and relationships: `view='about'\|'families'\|'person'\|'initiatives'\|'convergence'\|'people'\|'channels'`; `about`/`person` take `render='graph'` to also write a static HTML graph page (not in `batch`) |
| `batch` | executor | Run a held plan of reads in one call: `commands=[{tool, params}...]`; playbooks via `save=`/`run=`/`list=`/`delete=` |
| `say` | verb | Contribute content (Slack-visible): a message (a thread reply can also go to the channel with `broadcast=true`), files from the exchange directory (`files=['report.pdf']`, bare names, at most 10, shared as one message with `text` as the comment), or an emoji reaction; `at=` schedules a message for Slack to send later (2 minutes to 120 days; a time with no offset is read in your Slack profile zone and refused if this machine's zone disagrees) and `cancel=<handle>` withdraws one (ADR-016); scanned for secrets and gated before anything is sent or scheduled, with the send time part of what an approval covers (ADR-013) |
| `dismiss` | verb | Mark inbox items handled — private watermark, invisible to Slack |
| `mark-read` | verb | Fire read receipts — the one visibly-public read signal; refused at a quarantined destination, and never opens a DM |
| `auth` | verb | Interactive token setup (localhost only) |
| `download` | verb | Download a shared file into the exchange directory (`filename=` is a bare name, not a path; a taken name is saved as `name (n).ext` and the result says so) |
| `put` | verb | Write a new file into the exchange directory for `say files=` to attach, for clients whose file tools cannot reach the server's filesystem: `name=` (bare name) and exactly one of `content=` (text) or `base64=` (standard alphabet, padding optional); at most 5 MiB; never overwrites (a taken name is saved as `name (n).ext`), never reads, lists, or deletes (ADR-012) |
| `unlock` | verb | Open a local page (127.0.0.1, one-shot link, sent to the browser only) where the operator reviews and clears quarantines and the strike lock; the tool clears nothing, returns no link, and never reports what was cleared; refused on remote and SSE (ADR-013, #132) |

Verb encodes effect, noun encodes domain, parameter encodes scope (ADR-009); the batch executor encodes composition, never effect, and admits only the read nouns (ADR-010). Every noun echoes its effective parameters and pages every capped list.

## Environment

Required: `SLACK_MCP_XOXC_TOKEN`, `SLACK_MCP_XOXD_TOKEN` (or config file at `~/.config/slack-mcp/config.json`)
Optional: `SLACK_MCP_HOST`, `SLACK_MCP_PORT`, `SLACK_MCP_SSE_API_KEY`, `SLACK_MCP_LOG_FILE` (stdio log path, `/dev/null` discards; a symlink is refused; client env only, `.env` may not set it), `SLACK_MCP_DEPLOYMENT` (experimental, untested over SSH; `local`\|`remote`; default `local`, `remote` must be declared in the MCP client config, never detected), `SLACK_MCP_IDLE_TIMEOUT` (remote stdio only, default `2h`; `0`/`off` disables; set on a local or SSE server, it refuses to start), `SLACK_MCP_EXCHANGE_DIR` (absolute path to an existing 0700 directory you own; default `$XDG_DATA_HOME/slack-mcp/exchange`, created 0700; client config only, never `.env`; refused if it is `$HOME`, a dot-directory under it, the config or data directory, or Desktop/Documents/Downloads — ADR-012), `SLACK_MCP_IDENTITY` (`human`\|`agent`, default `human`: whose account this is, which sets the `say` description, the server instructions, write results, and the block notice — ADR-014), `SLACK_MCP_SAFETY` (`strict`\|`soft`, default `strict`: how hard a block escalates and whether a file moved between conversations is gated — ADR-014). Both client config only, never `.env`; an unknown value refuses to start.
Log: stdio logs to `$XDG_STATE_HOME/slack-mcp/slack-mcp.log` (default `~/.local/state/slack-mcp/`; dir `0700`, file `0600`, an existing file is tightened), SSE to stderr. Log sites name fields and never print a token, cookie, or whole response; the sink also redacts token- and cookie-shaped values. There is no debug switch.
`.env`: read only from `$XDG_CONFIG_HOME/slack-mcp/.env` (default `~/.config/slack-mcp/.env`, beside `config.json`), by the server and the CLI subcommands alike; a `.env` in the working directory is never opened, only noted in the log (ADR-014, amended 2026-12-07). It may set only `SLACK_MCP_PERSONALITY` and `SLACK_MCP_NO_BROWSER` (never overriding the environment). Every other setting comes from the MCP client config; any other key in `.env` that the environment does not already set refuses startup, naming the key.
SSE auth: when `SLACK_MCP_SSE_API_KEY` is set, every SSE/message request needs `Authorization: Bearer <key>` (else 401). A non-loopback `SLACK_MCP_HOST` without a key of at least 16 characters refuses to start.
Binding to loopback is not the same as local-only: set the key whenever a tunnel or reverse proxy fronts the port, and terminate TLS at the proxy since the key travels in a header.

## Key Design Decisions

- Session tokens over OAuth — no workspace permissions needed
- Stealth reads — only `mark-read` triggers read receipts
- Outbound safety (ADR-013/014) — every `say` runs the strike lock, ADR-012's local checks, the destination's quarantine, the secret scanner, and the approval gate, in that order, before any content reaches Slack or any DM is opened (`pkg/features/safety_gate.go` over `pkg/safety` and `pkg/scanner`). The operator answers from the CLI: `slack-mcp quarantine list|clear`, `slack-mcp approve [id]`, `slack-mcp deny id`, `slack-mcp trust add|list|remove`; quarantines and the strike lock also clear on the `unlock` page (`pkg/unlock`, served by `pkg/setup`'s loopback `LocalServer`)
- Channel names over IDs — never expose internal IDs to AI
- Two-phase caching — fast startup with member channels, background load all
- Channel-name misses ask Slack's quick switcher once (ADR-015) — a unique exact name resolves through `conversations.info` and is cached; anything else returns candidates by `#name`; never a sweep source (`pkg/provider/switcher.go`)
- Setup command uses embedded web server (go:embed) — tokens never leave localhost
