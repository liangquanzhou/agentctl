# agentctl

多 AI 编程 Agent 的统一管控平面。agentctl 将 MCP Server、Rules、Hooks、Commands、显式托管文件、Ignore、Skills 集中管理，然后按各 Agent 的原生配置格式分发到 Claude Code、Gemini CLI、Codex 等工具。像 `terraform apply` 一样管理你的 AI 工具链。

[English](README.md)

## 安装

```bash
brew tap liangquanzhou/tap
brew install agentctl
```

或从源码构建：

```bash
git clone https://github.com/liangquanzhou/agentctl.git
cd agentctl
make install   # 安装到 ~/.local/bin/
```

## 快速开始

```bash
# 校验配置
agentctl validate

# 预览变更（dry-run）
agentctl mcp plan

# 一键应用所有配置
agentctl apply

# 查看系统状态
agentctl status
```

## 命令一览

| 命令 | 说明 |
|------|------|
| `init` | 交互式初始化 — 检测已装 agent，生成配置 |
| `apply` | 一键应用所有子系统 |
| `status` | 查看所有子系统状态 |
| `validate` | 校验配置文件 |
| `doctor` | 健康检查（secrets、依赖等） |
| `rollback` | 回滚上次 apply |
| `mcp list\|add\|rm\|plan\|apply\|status\|check` | MCP Server 管理与运行时握手检查 |
| `skills add\|search\|remove\|sync\|list\|status\|pull` | Skills 管理（GitHub 下载 + 分发） |
| `subagents list\|status\|sync\|apply` | Subagents 子代理管理（定义解析 + 跨 Agent 格式转译与分发） |
| `rules\|hooks\|commands\|files\|ignore` | 按类型管理内容 |
| `drift` | 检测 MCP 配置漂移 |
| `reconcile` | 修复 MCP 漂移 |
| `runs` | 查看 apply 历史 |

## 支持的 Agent

| Agent | 配置格式 | MCP 配置路径 |
|-------|---------|-------------|
| **Claude Code** | JSON | `~/.claude.json` |
| **Claude Desktop** | JSON | `~/Library/Application Support/Claude/claude_desktop_config.json` |
| **Claude Cowork 3P** | JSON | `~/Library/Application Support/Claude-3p/claude_desktop_config.json` |
| **Codex** | TOML | `~/.codex/config.toml` |
| **Gemini CLI** | JSON | `~/.gemini/settings.json` |
| **Antigravity** | JSON | `~/.gemini/antigravity/mcp_config.json` |
| **OpenCode** | JSON (嵌套，v2 `mcp.servers`) | `~/.config/opencode/opencode.json` |
| **OpenClaw** | JSON (嵌套) | `~/.openclaw/openclaw.json` |

可通过 `~/.config/agentctl/agents/` 下的 TOML 文件添加自定义 Agent。

## 能力矩阵

| Agent | MCP | Rules | Hooks | Commands | Ignore | Skills | Subagents |
|-------|:---:|:-----:|:-----:|:--------:|:------:|:------:|:---------:|
| **Claude Code** | ✅ | ✅ | ✅ events | ✅ | ✅ | ✅ | ✅ .md |
| **Claude Desktop** | ✅ | ❌ ⁸ | ❌ ⁸ | ❌ ⁸ | ❌ ⁸ | ✅ ⁹ | ❌ |
| **Claude Cowork 3P** | ✅ | ❌ ⁸ | ❌ ⁸ | ❌ ⁸ | ❌ ⁸ | ✅ ⁹ | ❌ |
| **Codex** | ✅ | ✅ | ✅ notify | ❌ ² | ❌ ³ | ✅ | ✅ .toml |
| **Gemini CLI** | ✅ | ✅ | ✅ events | ✅ .toml | ❌ ⁴ | ✅ | ❌ |
| **Antigravity** | ✅ | ✅ 共享 | ✅ 共享 | ❌ ² | ❌ ⁴ | ✅ | ✅ .md |
| **OpenCode** | ✅ | ✅ | ❌ ¹ | ✅ | ❌ ⁵ | ✅ | ❌ |
| **OpenClaw** | ✅ | ❌ ⁶ | ❌ ⁶ | ❌ ⁶ | ❌ ⁶ | ✅ | ❌ |

> **注释：**
> 1. OpenCode 通过 JS/TS plugin 系统实现 hooks，非声明式 JSON，agentctl 暂不适配
> 2. 该 Agent 原生不支持 custom commands 概念（Gemini CLI 已支持，通过 `format = "toml"` 自动转换 `.md` → `.toml`）
> 3. Codex 的 `.codexignore` 仍处于实验阶段，[行为不稳定](https://github.com/openai/codex/issues/6530)
> 4. Gemini CLI 的 `.geminiignore` 仅支持项目级，[全局支持尚未确认](https://github.com/google-gemini/gemini-cli/issues/4925)
> 5. OpenCode 复用 `.gitignore`，无独立 ignore 文件
> 6. OpenClaw 目前仅支持 MCP 和 Skills；rules、hooks、commands、ignore 尚未调研
> 8. Desktop/Cowork 内容能力走 Claude plugin 系统，不是 agentctl 的 rules/hooks/commands/ignore 目标
> 9. Cowork 3P skills 会写入 Claude Desktop 本地 skills-plugin 缓存，路径为 `~/Library/Application Support/Claude-3p/local-agent-mode-sessions/skills-plugin/<org>/<account>/skills`
>
> "共享"指 Antigravity 与 Gemini CLI 共用配置文件（`~/.gemini/GEMINI.md`、`~/.gemini/settings.json`），自动继承 rules 和 hooks。

## 配置结构

默认配置目录：`~/.config/agentctl/`

```
~/.config/agentctl/
├── mcp/              # MCP Server 注册表 + profiles
├── rules/            # Rule 模板（CLAUDE.md 等）
├── hooks/            # Hook 配置
├── commands/         # 自定义命令
├── files/            # 显式 source→target 文件映射
├── ignore/           # Ignore 规则
├── skills/           # Skill 源文件 + sources.json（私有源注册）
├── subagents/        # Subagent 子代理定义（.md 源文件 + config.json 模型映射）
└── secrets/          # 加密密钥（age）
```

### 原生远程 MCP

`mcp/servers.json` 可直接声明 Streamable HTTP server；`bearerTokenEnvRef`
在注册表中只保存环境变量名。大多数 agent 的目标配置仍引用环境变量：

```json
{
  "transport": "streamable_http",
  "url": "https://mcp.example.com/mcp",
  "headers": { "X-Tenant": "example" },
  "bearerTokenEnvRef": "MCP_TOKEN",
  "healthcheck": { "type": "mcp_http", "timeout_sec": 10 }
}
```

带 Bearer 的 `http://` 仅允许 loopback，其他地址必须使用 HTTPS。
`agentctl mcp check` 会执行 `initialize → notifications/initialized → tools/list`。
Antigravity 目前不能引用 header 环境变量，因此 agentctl 只在 apply 时解析 secret，
把 literal Authorization header 写入权限为 0600 的最终配置；plan 输出会将其脱敏。

### 托管文件

`files/config.json` 声明逐文件复制规则。`source` 相对 `files/` 目录解析，
`target` 必须是绝对路径（或 `~/...`）且位于当前用户 home 下；内容 SHA-256 或权限 mode 不一致都会报告漂移。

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

对应命令为 `agentctl files plan`、`agentctl files apply` 和 `agentctl files status`。

### 禁用 Agent

在 agent 的 TOML override 里设 `enabled = false`，即可将其整体移出管控：

```toml
# ~/.config/agentctl/agents/example-agent.toml
[agent]
name = "example-agent"
enabled = false

[mcp]
path = "~/.example-agent/mcp.json"
```

禁用后所有分发面（MCP apply、rules/hooks/commands/ignore、skills sync）都会跳过该 agent，但它仍出现在 `agentctl agents list`（Enabled 列为 no），其在 profiles/rules 配置里的残留条目也不会触发校验报错。语义上禁用 = **暂停分发**，不会删除已写入的 target 文件和 desired-state 配置；需要彻底下线请手动清理。

### 按 Agent 过滤 Skills

`skills/config.json` 控制每个 agent 收到哪些 skills：`["*"]`（或不列出该 agent）= 全量分发；显式列表 = 只发这些；`[]` = 一个不发（适合已下线的 agent，下次 sync 会清掉已分发副本）。

### 私有 Skill 源

在 `skills/sources.json` 中注册私有 git 源（GitLab、自建 git 等）：

```json
{
  "registries": {
    "team": {
      "url": "git@gitlab.example.com:team/agent-skills.git",
      "description": "团队共享 skills"
    }
  }
}
```

```bash
agentctl skills search "关键词" --source team   # 搜索私有源
agentctl skills search "" --source all           # 列出所有私有源中的 skill
agentctl skills add git@gitlab.example.com:team/agent-skills.git --all  # 安装
```

## 工作原理

agentctl 从集中配置读取声明式定义，转换并写入各 Agent 的原生配置文件。工作流遵循 **plan → apply → verify** 循环：

1. **Plan** — `agentctl mcp plan` 预览变更，不做任何修改
2. **Apply** — `agentctl apply` 写入各 Agent 的目标配置文件
3. **Verify** — `agentctl status` 检测源配置与目标之间的漂移
4. **Rollback** — `agentctl rollback` 回滚到上一次状态

## 路线图

- [x] `agentctl init` — 交互式初始化，检测已安装 agent 并生成初始配置
- [x] `agentctl skills add` — 从 GitHub 下载 skill 并分发到所有 agent
- [ ] OpenCode hooks 适配 — 生成 JS/TS plugin 文件以适配 OpenCode 的插件系统
- [ ] Gemini CLI 全局 ignore — 等待[上游支持](https://github.com/google-gemini/gemini-cli/issues/4925)

## License

MIT
