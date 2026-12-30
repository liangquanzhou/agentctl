# agentctl

A unified control plane for managing multiple AI coding agents. agentctl keeps MCP servers, rules, hooks, commands, managed files, ignore patterns, and skills in one place, then distributes them to Claude Code, Gemini CLI, Codex, and more — each in its native config format. Think `terraform apply`, but for your AI toolchain.

[中文文档](README_zh.md)

## Installation

```bash
brew tap liangquanzhou/tap
brew install agentctl
```

Or build from source:

```bash
git clone https://github.com/liangquanzhou/agentctl.git
cd agentctl
make install   # installs to ~/.local/bin/
```

## Quick Start

```bash
# Validate your configuration
agentctl validate

# Preview what would change
agentctl mcp plan

# Apply all configurations (MCP + rules + hooks + commands + files + ignore + skills)
agentctl apply

# Check system status
agentctl status
```

## Commands

| Command | Description |
|---------|-------------|
| `init` | Interactive setup — detect agents, generate config |
| `apply` | Apply all subsystems at once |
| `status` | Show status of all subsystems |
| `validate` | Validate configuration files |
| `doctor` | Health check (secrets, dependencies) |
| `rollback` | Rollback last apply |
| `mcp list\|add\|rm\|plan\|apply\|status\|check` | MCP server management and runtime handshake checks |
| `skills add\|search\|remove\|sync\|list\|status\|pull` | Skills management (download from any git host + sync) |
| `subagents list\|status\|sync\|apply` | Subagent role management (parsing + cross-agent format conversion & sync) |
| `rules\|hooks\|commands\|files\|ignore` | Content management per type |
| `drift` | Check MCP configuration drift |
| `reconcile` | Fix MCP drift |
| `runs` | View apply history |

## Supported Agents

| Agent | Config Format | MCP Config Path |
|-------|--------------|-----------------|
| **Claude Code** | JSON | `~/.claude.json` |
| **Claude Desktop** | JSON | `~/Library/Application Support/Claude/claude_desktop_config.json` |
| **Claude Cowork 3P** | JSON | `~/Library/Application Support/Claude-3p/claude_desktop_config.json` |
| **Codex** | TOML | `~/.codex/config.toml` |
| **Gemini CLI** | JSON | `~/.gemini/settings.json` |
| **Antigravity** | JSON | `~/.gemini/antigravity/mcp_config.json` |
| **OpenCode** | JSON (nested, v2 `mcp.servers`) | `~/.config/opencode/opencode.json` |
| **OpenClaw** | JSON (nested) | `~/.openclaw/openclaw.json` |
| **SmartWork** | TOML | `~/.SmartWork/config.toml` |

Custom agents can be added via TOML overrides in `~/.config/agentctl/agents/`.

## Capability Matrix

| Agent | MCP | Rules | Hooks | Commands | Ignore | Skills | Subagents |
|-------|:---:|:-----:|:-----:|:--------:|:------:|:------:|:---------:|
| **Claude Code** | ✅ | ✅ | ✅ events | ✅ | ✅ | ✅ | ✅ .md |
| **Claude Desktop** | ✅ | ❌ ⁸ | ❌ ⁸ | ❌ ⁸ | ❌ ⁸ | ✅ ⁹ | ❌ |
| **Claude Cowork 3P** | ✅ | ❌ ⁸ | ❌ ⁸ | ❌ ⁸ | ❌ ⁸ | ✅ ⁹ | ❌ |
| **Codex** | ✅ | ✅ | ✅ notify | ❌ ² | ❌ ³ | ✅ | ✅ .toml |
| **Gemini CLI** | ✅ | ✅ | ✅ events | ✅ .toml | ❌ ⁴ | ✅ | ❌ |
| **Antigravity** | ✅ | ✅ shared | ✅ shared | ❌ ² | ❌ ⁴ | ✅ | ✅ .md |
| **OpenCode** | ✅ | ✅ | ❌ ¹ | ✅ | ❌ ⁵ | ✅ | ❌ |
| **OpenClaw** | ✅ | ❌ ⁶ | ❌ ⁶ | ❌ ⁶ | ❌ ⁶ | ✅ | ❌ |
| **SmartWork** | ✅ | ✅ | ✅ | ❌ ¹⁰ | ❌ ¹⁰ | ✅ | ❌ |

> **Notes:**
> 1. OpenCode uses a JS/TS plugin system for hooks, not declarative JSON — not yet supported by agentctl
> 2. Agent does not natively support custom commands (Gemini CLI now supported via `format = "toml"` auto-conversion from `.md` → `.toml`)
> 3. Codex `.codexignore` is experimental and [unreliable](https://github.com/openai/codex/issues/6530)
> 4. Gemini CLI `.geminiignore` is project-level only; [global support is unconfirmed](https://github.com/google-gemini/gemini-cli/issues/4925)
> 5. OpenCode reuses `.gitignore` and has no dedicated ignore file
> 6. OpenClaw currently supports MCP and Skills only; rules, hooks, commands, and ignore are not yet investigated
> 8. Desktop/Cowork content features are managed through Claude's plugin system, not agentctl rules/hooks/commands/ignore targets
> 9. Cowork 3P skills are deployed into Claude Desktop's local skills-plugin cache under `~/Library/Application Support/Claude-3p/local-agent-mode-sessions/skills-plugin/<org>/<account>/skills`
> 10. SmartWork commands and ignore support is not yet investigated
>
> "shared" means Antigravity shares Gemini CLI's config files (`~/.gemini/GEMINI.md`, `~/.gemini/settings.json`), so it inherits rules and hooks automatically.

## Configuration

Default config directory: `~/.config/agentctl/`

```
~/.config/agentctl/
├── mcp/              # MCP server registry + profiles
├── rules/            # Rule templates (CLAUDE.md, etc.)
├── hooks/            # Hook configurations
├── commands/         # Custom commands
├── files/            # Explicit source-to-target file mappings
├── ignore/           # Ignore patterns
├── skills/           # Skill source files + sources.json (private registries)
├── subagents/        # Subagent definitions (.md sources + config.json model mapping)
└── secrets/          # Encrypted secrets (age)
```

### Native Remote MCP

`mcp/servers.json` can declare a Streamable HTTP server directly.
`bearerTokenEnvRef` stores only an environment variable name in the registry.
Most agents receive a runtime environment reference rather than the token:

```json
{
  "transport": "streamable_http",
  "url": "https://mcp.example.com/mcp",
  "headers": { "X-Tenant": "example" },
  "bearerTokenEnvRef": "MCP_TOKEN",
  "healthcheck": { "type": "mcp_http", "timeout_sec": 10 }
}
```

Authenticated `http://` endpoints are limited to loopback; all other hosts must
use HTTPS. `agentctl mcp check` runs
`initialize → notifications/initialized → tools/list`. Antigravity cannot
currently reference header environment variables, so agentctl resolves the
secret only during apply and writes a literal Authorization header to its
permission-0600 target config. Plan output redacts that value.

### Managed Files

`files/config.json` declares individual files to copy. Each `source` is relative
to the `files/` directory; targets must be absolute (or `~/...`) and stay under
the user's home directory.
Both content SHA-256 and permission mode participate in drift detection.

```json
{
  "schema_version": "1",
  "files": {
    "example-launcher": {
      "source": "example-launcher",
      "target": "~/.local/bin/example-launcher",
      "mode": "0755"
    }
  }
}
```

Use `agentctl files plan`, `agentctl files apply`, and `agentctl files status`.

### Disabling an Agent

Set `enabled = false` in the agent's TOML override to take it out of management:

```toml
# ~/.config/agentctl/agents/example-agent.toml
[agent]
name = "example-agent"
enabled = false

[mcp]
path = "~/.example-agent/mcp.json"
```

A disabled agent is skipped by every distribution plane (MCP apply, rules /
hooks / commands / ignore, skills sync) but stays visible in
`agentctl agents list` with `Enabled: no`, and its leftover entries in
profiles/rules configs are tolerated by validation. Semantics: disabling
**pauses distribution** — it does not delete already-written target files or
the agent's desired-state entries. Clean those up manually for a full
decommission.

### Per-Agent Skill Filtering

`skills/config.json` controls which skills each agent receives:

```json
{
  "agents": {
    "claude": { "skills": ["*"] },
    "claude-desktop": { "skills": ["cooper", "email"] },
    "gemini": { "skills": [] }
  }
}
```

- `["*"]` — or omitting the agent entirely — distributes all skills
- an explicit list distributes only those skills
- `[]` distributes nothing (useful for decommissioned agents; previously synced copies are pruned on the next sync)

### Private Skill Registries

Add private skill sources (GitLab, self-hosted git) to `skills/sources.json`:

```json
{
  "registries": {
    "team": {
      "url": "git@gitlab.example.com:team/agent-skills.git",
      "description": "Team shared skills"
    }
  }
}
```

```bash
agentctl skills search "query" --source team   # Search private registry
agentctl skills search "" --source all          # List all skills from all registries
agentctl skills add git@gitlab.example.com:team/agent-skills.git --all  # Install
```

## How It Works

agentctl reads a centralized configuration and distributes it to each AI agent's native config format. The workflow follows a **plan → apply → verify** cycle:

1. **Plan** — `agentctl mcp plan` previews changes without touching anything
2. **Apply** — `agentctl apply` writes configs to each agent's target files
3. **Verify** — `agentctl status` detects drift between source and targets
4. **Rollback** — `agentctl rollback` reverts to the previous state if needed

## Roadmap

- [x] `agentctl init` — interactive setup that detects installed agents and generates initial config
- [x] `agentctl skills add` — download skills from GitHub and distribute to all agents
- [ ] OpenCode hooks adapter — generate JS/TS plugin files for OpenCode's plugin system
- [ ] Gemini CLI global ignore — pending [upstream support](https://github.com/google-gemini/gemini-cli/issues/4925)

## License

MIT
