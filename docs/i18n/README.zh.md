# fleet

<div align="center">

[English](../../README.md) | [Español](./README.es.md) | [Português](./README.pt.md) | [Deutsch](./README.de.md) | [Français](./README.fr.md) | [Italiano](./README.it.md) | [Nederlands](./README.nl.md) | [Polski](./README.pl.md) | [Türkçe](./README.tr.md) | [Русский](./README.ru.md) | [Українська](./README.uk.md) | [हिन्दी](./README.hi.md) | [বাংলা](./README.bn.md) | **中文** | [日本語](./README.ja.md) | [한국어](./README.ko.md) | [العربية](./README.ar.md) | [עברית](./README.he.md)

</div>

**自主运行的通用智能体集群——任意模型、沙箱隔离、预算可控、直连自有数据。**

fleet 让整个部门都能安心采用 AI 智能体：本地执行全程沙箱隔离，每一轮对话均按预算计量，所有凭据均保存在服务端，且每一套行之有效的配置都经过版本控制，明天即可复现——供下一位同事使用，或按计划自动运行。采用 MIT 许可证，部署在您自己的基础设施上：您的算力、您的数据、您的业务经验。生产资料完全掌握在您自己手中。

## 实际效果

一套体系，四种交互界面：**在对话中梳理方案、设置按计划自动巡检的巡检任务（Patrols）、运行无界面的后台任务，以及在终端中操控同一个 fleet。** 以下自动生成的截图均基于确定性测试数据渲染自已发布的 Web 应用与终端客户端（[生成方式](../generating-demo-gif.md)）。

**对话——深入讨论并规划工作** _（自动截图）_

![Fleet 对话界面——包含负责人与收入测算的六周客户启动计划](../screenshots/web/chat.png)

**巡检（Patrols）——按计划自动跟进的对话** _（自动截图）_

![Fleet 巡检——在对话中按工作日计划自动检查交易进度与支出的定期巡检](../screenshots/web/patrols.png)

**后台任务——无需对话，无界面自动运行** _（自动截图）_

![Fleet 后台任务——智能体槽位、任务计数、休眠定时器与定时运行](../screenshots/web/orchestrator.png)

**终端对话（`fleet chat`）——在命令行中操控同一个 fleet** _（自动截图）_

![Fleet 终端对话——在 TUI 中呈现定时任务失败排查](../screenshots/tui/chat.png)

更多内容：[查看全部自动截图](../screenshots/)。

## 目录

- [实际效果](#实际效果) · [为什么选择 fleet](#为什么选择-fleet) · [开箱即用](#开箱即用) · [为信任而生](#为信任而生受控可审计的委托) · [架构概览](#架构概览) · [开放标准](#开放标准)
- [客户端配置包](#客户端配置包可迁移的智能体资产) · [开发](#开发) · [部署](#部署) · [运维 fleet](#运维-fleet) · [文档](#文档)
- [由 Elcano 打造](#由-elcano-打造商业支持) · [参与贡献](#参与贡献) · [致谢](#致谢) · [许可证](#许可证)

## 为什么选择 fleet

如果您的团队反复使用相同的智能体配方——相同的提示词、相同的集成工具、相同的安全护栏——fleet 就是将它们标准化的理想平台。

- **任意模型。** fleet 运行自研的原生智能体循环，允许您**为每项任务选择最合适的模型**，而不必绑定单一供应商。您可以**在模型层**逐任务决定谁能看到您的数据，并且随时更改选择。

- **默认沙箱隔离。** 模型生成的本地执行操作——bash、Python 和文件 I/O——均在沙箱中运行：默认使用无根（rootless）Podman，或使用临时 Kubernetes Pod。**不存在绕过沙箱的捷径。** MCP 调用是经过明确记录的宿主机侧代理例外，由独立的代理子进程执行，因此其凭据绝不会进入沙箱或模型上下文（[ADR-0040](../adr/0040-child-owned-remote-mcp-runtime.md)）。

- **两级隔离，一行配置。** 设置 `sandbox.runtime: kata`（或 `libkrun`），每个沙箱容器就会升级为**专用的 KVM 微虚拟机（microVM）**（每一轮对话 / 每次定时运行 / 每个持久化 REPL 会话独立分配）——突破隔离如今需要利用虚拟机管理程序（hypervisor）级别的 CVE，而非普通的容器逃逸；启动时默认执行故障关闭（fail-closed）预检。[`docs/SANDBOX-RUNTIMES.md`](../SANDBOX-RUNTIMES.md)。

- **成本可控。** 单轮成本与 token **上限**、迭代次数上限以及超时限制——全部强制执行，而非仅作参考。失控的循环最多只消耗一个封顶轮次的费用，而不会产生无底洞式的账单。

- **直连自有数据。** fleet 原生支持 [MCP](#开放标准)：提供按部署环境管理的连接器目录，支持宿主机侧代理的多账号凭据、按任务选择工具，以及按用户隔离的托管 MCP 连接。

- **配置即资产，打包复用。** 角色设定（Persona）、操作手册（Playbook）、技能（Skill）、连接器、品牌样式与模型默认配置都保存在版本化的**客户端配置包**中（见下文）——一次标准化，处处复用。

- **MIT 许可且全程可观测。** 每一轮执行都会输出结构化的观测事件——每一次工具调用、返回结果、token 用量与成本——让您始终清楚智能体做了什么、花了多少钱。

## 开箱即用

fleet 第一天就能投入使用——您原本需要自行拼装的平台组件都已内置、经过测试，并由同一核心统一治理：

- **两级信任分类的 MCP 连接器库。** 您配置包自带的连接器作为固定的宿主机侧代理操作运行（而非模型编写的沙箱代码）；此外，内置的精选目录涵盖**数百个经过验证的第三方托管 MCP 服务器**（GitHub、Google、Notion、Slack、Stripe、X、OpenRouter、Hugging Face、AWS 等），一键 OAuth 即可接入——每个连接器均明确标注 *Bundled*（内置）或 *Third-party*（第三方），让用户清楚知晓授权范围（[`docs/MCP-CATALOG.md`](../MCP-CATALOG.md)）。对于“只需调用某个 REST 接口”的场景，内联 `http_tools` 无需启动 MCP 子进程即可胜任。
- **真正的调度器，而非 cron 封装。** 具备防饥饿机制的优先级队列、仅针对瞬态错误的退避重试、SLA 追踪、死信队列与重放、单任务沙箱配额、结构化 JSON 输出（`output_schema`）、实时 SSE 运行流、批量导入/导出以及待运行任务视图。完整配置项与默认值见：[`docs/FEATURE-NOTES.md`](../FEATURE-NOTES.md)。
- **融入自有生态的自动化接口。** 提供带类型的 API 密钥与符合 OpenAPI 规范的 HTTP API，便于从 CI、cron、机器人或其他任务中提交并消费受控的智能体作业（[`docs/BUILDING-ON-FLEET.md`](../BUILDING-ON-FLEET.md)）；支持入站 HMAC Webhook 与邮件触发器来启动工作；任务完成后可通过签名 Webhook、邮件或浏览器推送发送通知。
- **值得信赖的记忆系统。** 带类型与来源追踪的用户记忆，写入需经审批，支持置顶/退役生命周期以及人工确认的覆盖更新（[`docs/MEMORY.md`](../MEMORY.md)）。
- **团队协作界面。** 支持带有共享指令、精选连接器与共享记忆的项目/空间、团队 RBAC 权限控制、只读分享链接、对话分支以及对话标签。
- **智能体质量门禁。** 可选的运行结束验证器（当配置了备用模型或验证模型时自动启用，[`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md)），会在定时运行记为成功之前对照任务目标复核结果；支持单次运行错误分析与可选的 PII 脱敏。
- **三种工作方式，外加终端客户端。** **对话**（*边聊边做*）、**巡检（Patrols）**（通过引导式 Patrol Launchpad 或 `chat_patrol` 创建的*按计划自动跟进的对话*）、**后台任务**（*无需对话的后台运行*），以及功能完整的终端客户端（`fleet chat`）——全部作为同一套受控 API 之上的轻量视图。
- **内置 18 种界面语言，全面支持 RTL。** Web UI 原生提供 18 种语言本地化——英语、西班牙语、葡萄牙语、德语、法语、意大利语、荷兰语、波兰语、土耳其语、俄语、乌克兰语、印地语、孟加拉语、简体中文、日语、韩语、阿拉伯语和希伯来语——并为阿拉伯语和希伯来语提供开箱即用的完整从右向左（RTL）布局支持。

## 为信任而生：受控、可审计的委托

智能体落地的难点早已不再是技术，真正的障碍在于人：*它真的能干好吗？我能信任它吗？我愿意把控制权交给它吗？* fleet 用工程手段而非口头承诺赢得每一个“愿意”：沙箱、预算、审批与审计凭据。

**它能稳定复现地完成工作吗？** 整套智能体配置——提示词、角色设定、操作手册、技能、连接器、模型默认设置——都是一个**版本化的配置包**（普通 git 仓库），因此今天跑通的方案，明天就能为下一位同事或按计划再次运行。每一轮执行都会实时流式输出结构化的**观测事件**（每次工具调用、结果、token、成本），让您基于完整执行轨迹评判工作，而不只看最终答案。

**我可以把这项任务托付给它吗？** 真正会触发的硬性限制——成本上限、token 上限、迭代上限、超时控制——加上持久化的逐轮审计日志。fleet 端到端掌控执行过程：不存在只能旁观的“自执行智能体”，日志记录的就是实际发生的一切。

**把控制权交给它，我放心吗？** 智能体本身没有任何直接权限：每一次模型生成的本地工具调用都必须在宿主机策略约束下经由沙箱执行（可选 KVM microVM），凭据始终留在宿主机侧，敏感操作会弹出**默认拒绝的允许/拒绝审批卡片**，支持按会话范围设定规则（按工具或参数模式匹配）、带列表参数收窄的分组审批，以及显式由人工切换的单对话**自动审批（Auto-approve，`⚡`）**开关（绝不跨工作区生效，也绝不允许模型自行提权；向外发送第三方邮件、仅限处理程序审批的操作以及 `critical_tool_no_session_approval` 类工具仍须显式弹窗确认）。**巡检（Patrols）**（`chat_patrol`——通过 Patrol Launchpad 或对话内 Patrol 栏设置的定期或一次性定时对话）会保留原对话的上下文记录、工作区文件、Python 状态与连接器，预先批准仅发往对话所有者的摘要邮件，并将未获批准的敏感操作挂起在 24 小时有效的审批卡片上，一旦获批即自动恢复该轮巡检（[`docs/CHAT-PATROLS.md`](../CHAT-PATROLS.md)、[`docs/CONVERSATION-AUTO-APPROVE.md`](../CONVERSATION-AUTO-APPROVE.md)）。无界面后台任务保持故障关闭（fail-closed）策略——默认断网隔离，并配有运行结束验证器（[`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md)）。跨进程 MCP 地址空间边界已对配置包 MCP 服务器、内联 HTTP 工具及单次运行的托管 MCP 客户端全面生效。显式的远程 MCP OAuth/连接器 HTTP 端点保留在父进程控制面代码中（[ADR-0040](../adr/0040-child-owned-remote-mcp-runtime.md)）。有一点需要注意：配置包自带的宿主机侧 MCP 服务器按设计*会*接收代理分发的凭据，因此请将配置包的写入权限等同于生产环境权限来管理（[`SECURITY.md`](../../SECURITY.md)）。

## 架构概览

单个 `fleet` 进程同时承载**交互式实时对话**（通过 SSE 流式传输）和用于定期后台智能体任务的**调度引擎**——两者由**同一个**统一的智能体运行时（`internal/agentcore`）驱动，并在**同一个**沙箱中执行工具调用：默认使用本机无根 Podman，或在设置 `FLEET_SANDBOX_BACKEND=kubernetes` 时使用临时 Pod（[ADR-0049](../adr/0049-kubernetes-backend-split-control-plane.md)）。

## 开放标准

fleet 构建在开放协议之上：

- **[MCP](https://modelcontextprotocol.io)** —— 连接器目录（stdio + HTTP），以及面向托管 MCP 服务器的按用户 OAuth 认证（[ADR-0009](../adr/0009-per-user-remote-mcp-oauth.md)）。
- **[Agent Skills](https://github.com/anthropics/skills)** 与 **[Agent Plugins](https://agent-plugins.org)** —— 从配置包的 `skills/` 和 `plugins/` 目录加载封装好的能力模块（[`docs/AGENT-PLUGINS.md`](../AGENT-PLUGINS.md)）。
- **[A2A](https://a2a-protocol.org)** —— 将 fleet 作为智能体被外部调用，或将任务委托给远程 A2A 智能体。默认关闭（`FLEET_A2A_ENABLED`）（[`docs/A2A.md`](../A2A.md)）。
- **[ACP](https://agentclientprotocol.com)** —— `fleet acp` 让 ACP 客户端（Zed、JetBrains、Neovim、Emacs）能够驱动受控的 fleet 对话轮次；也可通过独立适配器 [`fleet-buzz-bridge`](https://github.com/ElcanoTek/fleet-buzz-bridge)（不属于 fleet 本身）接入 Buzz（[`docs/ACP.md`](../ACP.md)）。
- **OpenAPI 3.1** —— 编排器 HTTP API（[`docs/openapi.yaml`](../openapi.yaml)）由路由器与路由目录自动生成，Web 应用的类型定义亦由此生成；CI 会在发生漂移时拦截失败（[`docs/HTTP-CONTRACTS.md`](../HTTP-CONTRACTS.md)）。对话相关路由文档见 [`docs/INPUT-QUEUE.md`](../INPUT-QUEUE.md)。

## 客户端配置包：可迁移的智能体资产

fleet 本身**不包含**任何特定于客户的内容。所有定义智能体行为的要素都存放在您自主拥有的**客户端配置包**中——一个普通的 git 仓库或本地目录（`FLEET_CLIENT_CONFIG_DIR`），而非锁死在 fleet 的数据库或二进制文件里：

- **`manifest.yaml`** —— 品牌样式、模型默认值、MCP 目录、工具策略、沙箱配置段
- **`system_prompts/`**、**`personas/`**、**`protocols/`** —— 基础提示词、智能体角色配置、操作手册
- **`skills/`** 与 **`plugins/`** —— [Agent Skills 与 Agent Plugins](#开放标准)
- **`mcp/`** —— 您的自定义 MCP 连接器（附带 `requirements.txt`）
- **`sandbox/Containerfile`** —— 工具调用运行时所用的精确容器镜像定义

这些文件凝聚了您业务实际运转的方式，因此完全掌控其所有权至关重要。依托版本控制与开放协议，您的配置可随身迁移——按团队分叉定制、跨组织共享，或直接指向另一个兼容 MCP 的平台。规范说明见：[`config/default/README.md`](../../config/default/README.md)。

三种上手方式：**裸跑启动**（使用仓库内置的通用配置包——适合初次体验）、**分叉公开模板**（单机部署可用 [`example-config`](https://github.com/ElcanoTek/example-config)，集群部署可用 [`example-kubernetes-config`](https://github.com/ElcanoTek/example-kubernetes-config)——两者为并列关系，非父子继承），或**指向您自己的私有仓库**（服务器需配置只读细粒度 PAT 以克隆仓库）。通过 `bootstrap --client-config <git-url[#sha-or-tag]|path>` 即可完成初始化；**在生产环境中请务必锁定 ref（提交哈希或标签）**——配置包会在宿主机侧以服务身份运行（[`SECURITY.md`](../../SECURITY.md)），因此配置包的每次变更都应是运维人员有意为之的操作，而非静默拉取。

## 开发

```
make build      # 编译检查 ./... 并生成 ./fleet
make test       # 带标签的 Go 测试套件
make lint       # golangci-lint、ruff、数据库迁移与工作流/shell 静态检查
make ci-local   # 在本地运行快速 PR 门禁检查（Go + Web）
```

有关完整的构建与测试流程（依赖 Postgres 的 Go 测试套件、Web 应用、Playwright 端到端测试）以及目录结构说明，请参阅 [`AGENTS.md`](../../AGENTS.md)；从克隆仓库到完成首轮对话的指引请见 [`ONBOARDING.md`](../../ONBOARDING.md)。

### 本地运行单个任务（`fleet task run`）

`fleet task run` 可在本地将**单个任务 YAML** 运行至完成——无需启动服务器，无需数据库——且经过与生产调度器**完全相同的受控运行时**（包含沙箱与凭据代理）。它是调试入口，而非另一套独立执行路径。

```
fleet task run --log out.json path/to/task.yaml               # 通过受控运行时执行单个任务
scripts/run_workflow_live.sh docs/examples/local-task.yaml    # 或：构建沙箱镜像、隔离工作区并实时跟踪日志
```

任务模式定义请参阅 [`docs/examples/local-task.yaml`](../examples/local-task.yaml)（定时任务创建结构的精简镜像）。

## 部署

fleet 以**单个** `fleet` 进程运行在**单台纵向扩展的主机**上：同一进程既提供 Web UI（编译进二进制文件的 React SPA）及其 `/api/*` 路由，又在进程内直接调用对话与编排器后端（[ADR-0091](../adr/0091-go-serves-the-browser-tier.md)）；Caddy 位于前端负责 TLS 终止，并将公开的 `/v1` API（以及 `/api-info`、A2A 智能体卡片、`/triggers/*` 和 `/webhooks/*`）直接路由至这些后端。单主机架构是有意为之——崩溃恢复采用单所有者数据库租约，工作并发上限采用进程内信号量，因此 fleet 通过升级更高配置的主机来扩展，而非增加副本数。

在全新的 Fedora 主机上，只需一行命令——它会将 `main` 分支克隆到 `/opt/fleet/src` 并运行交互式引导程序（系统服务、Web UI + TLS 域名、OpenRouter 密钥、SSO 密钥、管理员账号）：

```sh
curl -fsSL https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh | sudo bash
```

如需无人值守安装，可直接透传 bootstrap 参数：

```sh
curl -fsSL https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh | sudo bash -s -- \
  --postgres=local --enable-web --domain fleet.example.com \
  --client-config https://github.com/ElcanoTek/example-config.git
```

在自动化脚本中使用时，建议先下载脚本再执行，这样下载失败会让步骤报错（管道直接输入 `bash` 在空下载时会返回退出码 0），并将标准输入重定向自 `/dev/null`，避免分配 TTY 的执行器卡在交互提示上：

```sh
curl -fsSLo /tmp/fleet-install.sh https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh \
  && sudo bash /tmp/fleet-install.sh --postgres=local --enable-service --client-config <bundle> </dev/null
```

之后即可使用 `fleet status`、`sudo fleet doctor` 和 `sudo fleet update` 进行日常维护（代码检出目录和已安装的二进制文件归 root 所有）。设计说明见：[`docs/INSTALLER.md`](../INSTALLER.md)。

**→ 完整部署指南** —— 主机规格选型、一键式 Web + Caddy/TLS 栈、环境变量文件以及所有配置选项：**[`docs/DEPLOYMENT.md`](../DEPLOYMENT.md)**。

**使用 Kubernetes？** fleet 同样提供一等公民级别的集群部署路径（[ADR-0049](../adr/0049-kubernetes-backend-split-control-plane.md)）：通过 Helm Chart（`deploy/helm/fleet`）部署单副本控制面，并借助 `FLEET_SANDBOX_BACKEND=kubernetes` 将智能体沙箱作为**临时 Pod** 运行——相同的运行循环、相同的安全模型，只需切换一个后端选项。详见 **[`docs/DEPLOYMENT-KUBERNETES.md`](../DEPLOYMENT-KUBERNETES.md)**。

## 运维 fleet

运维生命周期遵循 **bootstrap → update → status**，聚焦单台主机。服务端通过 `fleet serve` 启动；其余所有子命令均为幂等的运维 CLI（均由 `fleet` 子命令封装 `scripts/` 下的 shell 脚本）。每个服务在启动时都会自动执行数据库迁移。

| 子命令 | 作用 |
|---|---|
| `fleet bootstrap` | 初始化主机（Postgres、已签名的发布二进制文件、systemd、可选 Web + TLS）——无需 Go 或 Node 环境 |
| `fleet update` | 安装最新签名版本：校验签名、原子替换、重启、健康检查门禁、失败自动回滚 |
| `fleet release rollback` | 恢复上一个二进制版本（`fleet.prev`）、重启并执行健康检查 |
| `fleet status` / `fleet diagnose` | 快速健康报告 / 脱敏后的支持诊断包 |
| `fleet doctor` | 诊断**并修复**主机级配置漂移（软件包、podman 前置依赖、systemd 单元漂移；同时在 设置 → 管理员 → 系统检查 中以只读方式呈现） |
| `fleet restart` · `stop` · `logs` | 服务生命周期管理 |
| `fleet chat [--email you@org]` | 智能体终端 TUI 客户端（在主机上自动读取令牌） |
| `fleet backup` / `fleet restore` | 灾难恢复（[`docs/BACKUP_RESTORE.md`](../BACKUP_RESTORE.md)） |
| `fleet timers install` | 在现有主机上安装并启用每日备份/维护 systemd 定时器（[`docs/TIMERS.md`](../TIMERS.md)） |
| `fleet version` | 构建标识——基于日期的版本号 + 提交修订号，例如 `2026.09.04.2 (a1b2c3d4e5f6)`（[`docs/VERSIONING.md`](../VERSIONING.md)） |

**→ 完整运维手册** —— 环境变量文件、客户端配置包检出目录、每个子命令的详细用法、进程日志及备份/恢复：**[`docs/OPERATORS.md`](../OPERATORS.md)**。

## 文档

深入的参考资料存放在 [`docs/`](../) 中，以保持本 README 简洁易读、聚焦概览而非冗长手册：

| 文档 | 涵盖内容 |
|---|---|
| [`docs/DEPLOYMENT.md`](../DEPLOYMENT.md) | 完整部署指南——主机规格选型、一键式 Web + Caddy/TLS 栈、各类配置选项 |
| [`docs/VERSIONING.md`](../VERSIONING.md) | 发布机制：基于日期的版本号（`vYYYY.MM.DD.N`），每次 `main` 分支绿灯推送后自动打标，无需人工填写版本 |
| [`docs/DEPLOYMENT-KUBERNETES.md`](../DEPLOYMENT-KUBERNETES.md) | 一等公民 Kubernetes 路径——Helm Chart、`kubernetes` 沙箱后端（智能体沙箱作为临时 Pod）、kind 演练与生产检查清单 |
| [`docs/OPERATORS.md`](../OPERATORS.md) | 运维手册——环境变量文件、客户端配置包检出、所有生命周期子命令 |
| [`docs/CONFIGURATION.md`](../CONFIGURATION.md) | 全部环境变量——类型、默认值、是否敏感——由配置注册表自动生成；`fleet config explain` 可查看当前主机的生效值 |
| [`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md) | 智能体运行时机制——单轮沙箱、配额上限、上下文压缩、验证器、产物管理 |
| [`docs/SANDBOX-RUNTIMES.md`](../SANDBOX-RUNTIMES.md) | 沙箱 OCI 运行时——`runc` / Kata / libkrun 隔离层级 |
| [`docs/BACKUP_RESTORE.md`](../BACKUP_RESTORE.md) | 灾难恢复——双存储的备份与恢复 |
| [`docs/WEBHOOK-SIGNING.md`](../WEBHOOK-SIGNING.md) · [`docs/TESTING.md`](../TESTING.md) | Webhook HMAC 签名 · 测试套件与伪 LLM 测试接缝 |
| [`docs/SCANNING.md`](../SCANNING.md) | 安全扫描技术栈——各扫描器职责范围，以及实际阻断合并的规则 |
| [`docs/BUILDING-ON-FLEET.md`](../BUILDING-ON-FLEET.md) | 将 HTTP API 用作自动化底座——密钥管理、触发作业、消费结构化输出 |
| [`docs/MCP-CATALOG.md`](../MCP-CATALOG.md) | 连接器目录——内置（bundled）与第三方（third-party）信任分类 |
| [`docs/README.md`](../README.md) | 完整文档索引——按问题检索每一篇设计说明、运维手册与 ADR |
| [`docs/adr/`](../adr/) | 架构决策记录（ADR）——各项不可妥协原则背后的*原因* |
| [`SECURITY.md`](../../SECURITY.md) · [`CONTRIBUTING.md`](../../CONTRIBUTING.md) | 报告安全漏洞 · 贡献者工作流与 CI 门禁 |

## 由 Elcano 打造（商业支持）

fleet 由 **ElcanoTek** 打造。本仓库中的所有内容即为完整的 MIT 开源平台——不存在藏私的“企业版”。**Elcano 商业合作**为您带来的是打造这套平台的原班团队，直接深入您的技术栈并肩作战：

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../img/open-source-vs-elcano-dark.svg">
  <img alt="本仓库中的全部内容即为完整的开源 fleet 平台；Elcano 商业合作在此基础上提供定制 MCP 连接器、数据集成、附加能力、前线部署工程支持、生产级工作流与运维保障" src="../img/open-source-vs-elcano-light.svg">
</picture>

- **前线部署工程支持。** Elcano 工程师嵌入您的团队，将成员在对话中已跑通的工作流打磨至生产就绪：定时调度、监控告警、预算管控与结果校验一应俱全。
- **定制 MCP 连接器与数据集成。** 为您业务真正依托的系统打造专属连接器——由团队构建、接入凭据代理，并针对您的部署环境持续维护。
- **附加能力模块。** Elcano 在本仓库之外构建并运维的智能体与服务——邮件原生智能体、监控分析工具及其他领域专属组件，统一打包进您的客户端配置包。
- **部署、支持与代运维。** 在您的基础设施上搭建并守护 fleet 集群稳定运行——版本升级、沙箱镜像更新与模型切换均在上线前通过评测门禁把关。

商业合作不会削弱开源仓库：客户专属逻辑沉淀在各自的客户端配置包中，而平台层面的每一项改进都会在这里公开落地。

[elcanotek.com](https://elcanotek.com) ·
[hello@elcanotek.com](mailto:hello@elcanotek.com)

## 参与贡献

欢迎参与贡献——请参阅 [`CONTRIBUTING.md`](../../CONTRIBUTING.md) 了解构建/测试流程、分支/PR 规范与 CI 门禁。同时请阅读 [`CODE_OF_CONDUCT.md`](../../CODE_OF_CONDUCT.md)。如需私下报告安全问题，请参阅 [`SECURITY.md`](../../SECURITY.md)。

## 致谢

fleet 站在众多优秀开源项目与开放标准的肩膀之上。谨向其背后的团队与社区致以诚挚谢意：

- **[Podman](https://github.com/containers/podman)** —— 无根、无守护进程容器——默认沙箱后端，承载每一次模型生成的 `bash`、`run_python` 及文件 I/O 调用。
- **[Kata Containers](https://katacontainers.io)** 与 **[libkrun](https://github.com/containers/libkrun)** —— 支撑 fleet 可选虚拟机管理程序隔离层的 OCI 运行时：只需设置 `sandbox.runtime`，每个沙箱容器即变为拥有独立客户机内核的专用 KVM microVM，且无缝复用原有 Podman 调用方式。
- **[Fedora](https://fedoraproject.org)** —— `fedora-minimal` 是默认沙箱的基础镜像，我们认为它是这一场景下最安全的基础镜像：体积极简（攻击面更小），背靠所有发行版中响应最迅速的 CVE 修复管线之一，整个 Python 数据栈均以**已签名的 Fedora RPM 包**安装，而非运行时执行 `pip`——一条经过审计的供应链，而非成千上万个 PyPI 压缩包。fleet 跟踪滚动标签，确保每次主机重建都能获取最新安全补丁，并辅以 Grype 扫描验证这一承诺。
- **[Model Context Protocol](https://modelcontextprotocol.io)**、**[Agent Skills](https://github.com/anthropics/skills)** 与 **[Agent Plugins](https://agent-plugins.org)** —— 工具集成、封装能力及可迁移配置包的开放标准。fleet 通过凭据代理目录原生支持 MCP（stdio + HTTP），并直接从客户端配置包加载技能与插件。
- **[A2A](https://a2a-protocol.org)** 与 **[ACP](https://agentclientprotocol.com)** —— 开放的智能体间通信与智能体-客户端协议规范，让 fleet 能够与其他智能体及人们日常使用的客户端无缝协作。
- **[Charmbracelet](https://github.com/charmbracelet)** —— fleet 端到端深度依托 Charm 技术栈：**[Fantasy](https://github.com/charmbracelet/fantasy)** 是多模型供应商智能体运行循环底层的 Go 框架；`fleet chat` 终端客户端基于 **[Bubble Tea](https://github.com/charmbracelet/bubbletea)**、**[Bubbles](https://github.com/charmbracelet/bubbles)**、**[Lip Gloss](https://github.com/charmbracelet/lipgloss)** 与 **[Glamour](https://github.com/charmbracelet/glamour)** 构建；README 中的 TUI 演示由 **[vhs](https://github.com/charmbracelet/vhs)** 录制，静态截图由 **[freeze](https://github.com/charmbracelet/freeze)** 渲染。
- **[OpenRouter](https://openrouter.ai)** —— 统一、供应商无关的模型路由服务，为 fleet “任意模型、按任务选型”的理念提供底层支撑。

## 许可证

fleet 基于 [MIT 许可证](../../LICENSE) 发布。

Web UI 内置了来自 **Flag 设计系统** 的文件——Copyright (c) 2026 ElcanoTek, Inc.——采用 MIT 许可，其文件清单与哈希值记录在 [`flag.lock`](../../flag.lock) 中；完整许可文本随附于 [`web/src/app/FLAG-LICENSE`](../../web/src/app/FLAG-LICENSE)。其字体各自保留原有许可协议（Nebula Sans：SIL OFL 1.1；Hack：MIT + Bitstream Vera），并随字体文件一同存放于 `web/src/app/fonts/`。

图标：Flag 的 `core-icons.svg` 中的部分字形参考自 Lucide（https://lucide.dev），采用 ISC 许可证——完整声明保留在内置雪碧图文件（`web/public/icons/core-icons.svg`）顶部。
