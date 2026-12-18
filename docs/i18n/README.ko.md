# fleet

<div align="center">

[English](../../README.md) | [Español](./README.es.md) | [Português](./README.pt.md) | [Deutsch](./README.de.md) | [Français](./README.fr.md) | [Italiano](./README.it.md) | [Nederlands](./README.nl.md) | [Polski](./README.pl.md) | [Türkçe](./README.tr.md) | [Русский](./README.ru.md) | [Українська](./README.uk.md) | [हिन्दी](./README.hi.md) | [বাংলা](./README.bn.md) | [中文](./README.zh.md) | [日本語](./README.ja.md) | **한국어** | [العربية](./README.ar.md) | [עברית](./README.he.md)

</div>

**직접 운영하는 범용 에이전트 플릿 — 원하는 모델로, 샌드박스 안에서, 예산 한도 내에서, 자체 데이터와 연결해 실행하세요.**

fleet은 부서 전체가 안심하고 AI 에이전트를 도입할 수 있는 방법입니다. 로컬 실행은 샌드박스로 격리되고, 모든 턴은 예산 기준으로 계량되며, 모든 자격 증명은 서버 측에 보관됩니다. 검증된 설정은 모두 버전 관리되어 내일도 그대로 다시 실행할 수 있습니다 — 다른 팀원을 위해서든, 정기 스케줄에 따라서든 말입니다. MIT 라이선스로 자체 인프라 위에서 운영합니다. 여러분의 컴퓨팅, 여러분의 데이터, 여러분의 노하우. 생산 수단을 온전히 직접 소유하세요.

## 실제 동작 화면

하나의 이야기, 네 가지 인터페이스: **Chat에서 대화하며 계획하고, 정해진 일정에 따라 점검하는 Patrols를 설정하고, 헤드리스 Background tasks를 실행하며, 터미널에서도 동일한 fleet을 제어할 수 있습니다.** 아래의 자동 생성 스크린샷은 배포되는 웹 앱과 터미널 클라이언트를 결정적 픽스처(fixture) 기반으로 렌더링한 것입니다([생성 방법](../generating-demo-gif.md)).

**Chat — 대화하며 작업을 구체화하고 계획** _(자동 스크린샷)_

![Fleet 채팅 UI — 담당자와 매출 계산이 포함된 6주 고객 킥오프 계획](../screenshots/web/chat.png)

**Patrols — 일정에 따라 주기적으로 점검하는 채팅** _(자동 스크린샷)_

![Fleet Patrols — 평일 일정에 따라 거래 진행 속도와 지출을 확인하는 채팅 내 정기 패트롤](../screenshots/web/patrols.png)

**Background tasks — 채팅 없이 헤드리스로 실행** _(자동 스크린샷)_

![Fleet 백그라운드 작업 — 에이전트 슬롯, 작업 수, 대기 타이머 및 예약 실행](../screenshots/web/orchestrator.png)

**터미널 채팅(`fleet chat`) — 셸에서 제어하는 동일한 fleet** _(자동 스크린샷)_

![Fleet 터미널 채팅 — TUI로 렌더링된 예약 작업 실패 트리아지](../screenshots/tui/chat.png)

더 보기: [전체 자동 스크린샷](../screenshots/).

## 목차

- [실제 동작 화면](#실제-동작-화면) · [왜 fleet인가](#왜-fleet인가) · [기본 탑재 기능](#기본-탑재-기능) · [신뢰를 위한 설계](#신뢰를-위한-설계-통제되고-감사-가능한-위임) · [아키텍처 한눈에 보기](#아키텍처-한눈에-보기) · [표준](#표준)
- [클라이언트 설정 번들](#클라이언트-설정-번들-이식-가능한-에이전트-ip) · [개발](#개발) · [배포](#배포) · [fleet 운영](#fleet-운영) · [문서](#문서)
- [Elcano 제작](#elcano-제작-상용-지원) · [기여하기](#기여하기) · [감사의 말](#감사의-말) · [라이선스](#라이선스)

## 왜 fleet인가

팀이 매번 같은 에이전트 레시피 — 같은 프롬프트, 같은 연결 도구, 같은 가드레일 — 를 반복해서 찾고 있다면, fleet은 이를 표준화할 수 있는 플랫폼입니다.

- **원하는 어떤 모델이든.** fleet은 자체 네이티브 에이전트 루프를 실행하며 단일 벤더에 종속되지 않고 **작업별로 가장 적합한 모델**을 선택할 수 있게 합니다. 누가 데이터를 볼 수 있는지 **모델 계층에서** 작업 단위로 결정하고, 내일이라도 언제든 바꿀 수 있습니다.

- **기본값부터 샌드박스 격리.** 모델이 작성한 로컬 실행 — bash, Python, 파일 I/O — 은 모두 샌드박스에서 실행됩니다(기본값: 루트리스 Podman, 또는 임시 Kubernetes Pod). **이를 우회하는 빠른 경로는 존재하지 않습니다.** MCP 호출은 문서화된 호스트 측 브로커 예외로서 전용 브로커 하위 프로세스에서 실행되므로, 자격 증명이 샌드박스나 모델 컨텍스트로 유입되지 않습니다([ADR-0040](../adr/0040-child-owned-remote-mcp-runtime.md)).

- **설정 한 줄로 선택하는 두 가지 격리 계층.** `sandbox.runtime: kata`(또는 `libkrun`)를 설정하면 모든 샌드박스 컨테이너가 **전용 KVM 마이크로 VM**으로 전환됩니다(턴 / 예약 실행 / 영구 REPL 대화당 하나). 이제 격리를 벗어나려면 컨테이너 탈출이 아니라 하이퍼바이저 CVE가 필요하며, 부팅 시 실패 시 차단(fail-closed) 사전 점검이 수행됩니다. [`docs/SANDBOX-RUNTIMES.md`](../SANDBOX-RUNTIMES.md).

- **예측 가능한 비용 통제.** 턴당 비용 및 토큰 **상한**, 반복 횟수 상한, 타임아웃이 권고가 아닌 강제 규칙으로 적용됩니다. 폭주하는 루프가 발생해도 끝없는 청구서가 아니라 상한이 정해진 한 턴 비용으로 멈춥니다.

- **자체 데이터와의 연결.** fleet은 [MCP](#표준)를 지원합니다. 배포 단위의 커넥터 카탈로그, 호스트 측에서 중개되는 멀티 계정 자격 증명, 작업별 도구 선택, 사용자별 호스티드 MCP 연결을 제공합니다.

- **패키징된 에이전트 설정.** 페르소나, 플레이북, 스킬, 커넥터, 브랜딩, 기본 모델 설정이 버전 관리되는 **클라이언트 설정 번들**(아래 참조)에 담깁니다 — 한 번 표준화하면 어디서나 재사용할 수 있습니다.

- **MIT 라이선스와 완벽한 관측성.** 모든 턴에 대해 구조화된 옵저버 이벤트(각 도구 호출, 결과, 토큰 수, 비용)를 기록하므로 에이전트가 무엇을 했고 얼마를 썼는지 언제나 명확히 알 수 있습니다.

## 기본 탑재 기능

fleet은 도입 첫날부터 바로 사용할 수 있습니다. 직접 조립해야 할 플랫폼 구성 요소들이 이미 내장되어 검증되었으며 동일한 코어 정책으로 통제됩니다.

- **두 가지 신뢰 등급을 갖춘 MCP 커넥터 라이브러리.** 번들 자체의 커넥터는 모델이 작성한 샌드박스 코드가 아니라 고정된 호스트 측 브로커 작업으로 실행됩니다. 또한 **수백 개의 검증된 벤더 호스팅 MCP 서버**(GitHub, Google, Notion, Slack, Stripe, X, OpenRouter, Hugging Face, AWS 등)로 구성된 큐레이션 디렉터리를 한 번의 OAuth 클릭으로 연결할 수 있으며, 각 커넥터에 *Bundled*와 *Third-party* 배지가 명확히 표시되어 사용자가 권한 범위를 분명히 알 수 있습니다([`docs/MCP-CATALOG.md`](../MCP-CATALOG.md)). 단순히 REST 엔드포인트만 호출하면 되는 경우에는 MCP 하위 프로세스 없이 인라인 `http_tools`로 처리할 수 있습니다.
- **단순 cron 래퍼가 아닌 본격적인 스케줄러.** 기아 방지(anti-starvation) 기능이 있는 우선순위 큐, 일시적 오류에 한정한 백오프 재시도, SLA 추적, 데드레터 + 재실행, 작업별 샌드박스 제한, 구조화된 JSON 출력(`output_schema`), 실시간 SSE 실행 스트림, 배치/가져오기/내보내기, 예정 실행(Upcoming-runs) 보기를 제공합니다. 모든 설정 항목과 기본값: [`docs/FEATURE-NOTES.md`](../FEATURE-NOTES.md).
- **자체 생태계를 위한 자동화 인터페이스.** 타입이 지정된 API 키와 OpenAPI 명세 기반 HTTP API로 CI, cron, 봇 또는 다른 작업에서 통제된 에이전트 작업을 등록하고 결과를 소비할 수 있습니다([`docs/BUILDING-ON-FLEET.md`](../BUILDING-ON-FLEET.md)). 인바운드 HMAC 웹훅과 이메일 트리거로 작업을 시작하고, 완료 시 서명된 웹훅·이메일·브라우저 푸시 알림을 전송합니다.
- **신뢰할 수 있는 메모리.** 타입과 출처(provenance)가 기록되는 사용자 메모리로, 승인 기반 쓰기, 고정/은퇴 수명 주기, 사람의 확인을 거친 대체(supersession)를 지원합니다([`docs/MEMORY.md`](../MEMORY.md)).
- **팀 협업 기능.** 공유 지침 + 큐레이션된 커넥터 + 공유 메모리를 갖춘 프로젝트/스페이스, 팀 RBAC, 읽기 전용 공유 링크, 대화 분기(branching), 대화 라벨을 제공합니다.
- **에이전트 품질 게이트.** 예약 실행을 성공으로 처리하기 전에 작업 요구사항과 대조해 결과를 재검증하는 선택적 종료 검증기(폴백 또는 검증기 모델이 설정된 경우 활성화, [`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md)), 실행별 오류 분석, 선택적 PII 마스킹을 지원합니다.
- **세 가지 작업 방식과 터미널 클라이언트.** **Chat**(*대화하며 진행*), **Patrols**(안내형 Patrol Launchpad 또는 `chat_patrol`을 통한 *일정 기반 정기 점검 채팅*), **Background tasks**(*채팅 없는 백그라운드 실행*), 그리고 완전한 터미널 클라이언트(`fleet chat`) — 모두 동일한 통제 API 위의 얇은 뷰입니다.
- **완벽한 RTL 지원을 포함한 18개 내장 인터페이스 언어.** 웹 UI는 영어, 스페인어, 포르투갈어, 독일어, 프랑스어, 이탈리아어, 네덜란드어, 폴란드어, 튀르키예어, 러시아어, 우크라이나어, 힌디어, 벵골어, 중국어(간체), 일본어, 한국어, 아랍어, 히브리어 등 18개 언어로 현지화되어 제공되며, 아랍어와 히브리어에 대해서는 기본으로 완전한 오른쪽에서 왼쪽(RTL) 레이아웃을 지원합니다.

## 신뢰를 위한 설계: 통제되고 감사 가능한 위임

에이전트 도입의 어려운 부분은 더 이상 기술이 아닙니다. 진짜 장벽은 사람에게 있습니다. *정말 제대로 작동하는가, 믿을 수 있는가, 제어권을 맡겨도 괜찮은가?* fleet은 약속이 아니라 엔지니어링으로 각 질문에 답합니다 — 샌드박스, 예산, 승인, 그리고 기록.

**재현 가능하게 일을 처리할 수 있는가?** 프롬프트, 페르소나, 플레이북, 스킬, 커넥터, 기본 모델 설정 등 에이전트 구성 전체가 **버전 관리되는 번들**(일반 git 저장소)이므로, 한 번 잘 작동한 설정은 다음 번에도, 다른 팀원에게도, 정기 일정에서도 동일하게 재현됩니다. 모든 턴은 구조화된 **옵저버 이벤트**(각 도구 호출, 결과, 토큰, 비용)를 스트리밍하므로 최종 답변만이 아니라 실행 추적(trace)을 보고 작업 품질을 판단할 수 있습니다.

**이 작업을 맡기고 신뢰할 수 있는가?** 비용 상한, 토큰 상한, 반복 상한, 타임아웃처럼 실제로 작동하는 제한과 영구 저장되는 턴별 감사 추적을 제공합니다. fleet은 실행을 처음부터 끝까지 직접 통제하며, 단지 관찰만 가능한 자체 실행 에이전트는 존재하지 않으므로 로그에는 실제로 실행된 내용이 그대로 기록됩니다.

**제어권을 위임해도 안심할 수 있는가?** 에이전트에는 직접적인 권한이 없습니다. 모델이 작성한 모든 로컬 도구 호출은 호스트 정책 하의 샌드박스(선택적으로 KVM 마이크로 VM)를 거치고, 자격 증명은 호스트 측에 유지됩니다. 민감한 작업은 **기본 거부(default-deny) 허용/거부 카드**를 띄우며, 범위가 지정된 세션 규칙(도구 또는 인자 패턴 기준), 목록 인자 축소를 지원하는 그룹 승인, 사람이 명시적으로 전환하는 대화별 **Auto-approve**(`⚡`) 스위치를 제공합니다(워크스페이스 전체 적용이나 모델에 의한 권한 승격은 불가하며, 외부 제3자 이메일 발송, 핸들러 전용 승인, `critical_tool_no_session_approval` 도구는 여전히 명시적 승인 카드가 필요합니다). **Patrols**(`chat_patrol` — Patrol Launchpad 또는 채팅 내 Patrol 바를 통해 반복 일정이나 일회성 타이머로 점검하는 채팅)는 대화 기록, 워크스페이스 파일, Python 상태, 커넥터를 그대로 유지하며, 대화 소유자에게만 발송되는 요약 이메일을 사전 승인하고, 미승인 민감 작업은 24시간 승인 카드에 보류해 두었다가 승인 즉시 패트롤 턴을 자동으로 재개합니다([`docs/CHAT-PATROLS.md`](../CHAT-PATROLS.md), [`docs/CONVERSATION-AUTO-APPROVE.md`](../CONVERSATION-AUTO-APPROVE.md)). 헤드리스 백그라운드 작업은 기본 네트워크 차단 및 종료 검증기를 갖춘 실패 시 차단(fail-closed) 방식을 유지합니다([`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md)). 프로세스 외 MCP 주소 공간 경계는 번들 MCP 서버, 인라인 HTTP 도구, 실행별 호스티드 MCP 클라이언트에 적용됩니다. 명시적 원격 MCP OAuth/커넥터 HTTP 엔드포인트는 부모 프로세스 측 제어 평면 코드에 유지됩니다([ADR-0040](../adr/0040-child-owned-remote-mcp-runtime.md)). 한 가지 유의할 점은 번들 자체의 호스트 측 MCP 서버는 설계상 중개된 자격 증명을 *수신*하므로, 번들 쓰기 권한은 프로덕션 접근 권한과 동일하게 취급해야 한다는 것입니다([`SECURITY.md`](../../SECURITY.md)).

## 아키텍처 한눈에 보기

단일 `fleet` 프로세스가 **대화형 실시간 채팅**(SSE 스트리밍)과 정기 백그라운드 에이전트 작업을 위한 **스케줄링 엔진**을 함께 실행합니다. 두 기능 모두 **하나의** 통합 에이전트 런타임(`internal/agentcore`)으로 구동되며, 도구 호출은 **동일한** 샌드박스에서 실행됩니다 — 기본값은 호스트의 루트리스 Podman이며, `FLEET_SANDBOX_BACKEND=kubernetes` 설정 시 임시 Pod로 실행됩니다([ADR-0049](../adr/0049-kubernetes-backend-split-control-plane.md)).

## 표준

fleet은 개방형 프로토콜 위에 구축되었습니다.

- **[MCP](https://modelcontextprotocol.io)** — 커넥터 카탈로그(stdio + HTTP) 및 호스티드 MCP 서버용 사용자별 OAuth([ADR-0009](../adr/0009-per-user-remote-mcp-oauth.md)).
- **[Agent Skills](https://github.com/anthropics/skills)** 및 **[Agent Plugins](https://agent-plugins.org)** — 번들의 `skills/`와 `plugins/`에서 로드되는 패키징된 기능([`docs/AGENT-PLUGINS.md`](../AGENT-PLUGINS.md)).
- **[A2A](https://a2a-protocol.org)** — fleet을 에이전트로 호출하거나 원격 A2A 에이전트에 위임합니다. 기본값은 비활성화(`FLEET_A2A_ENABLED`)입니다([`docs/A2A.md`](../A2A.md)).
- **[ACP](https://agentclientprotocol.com)** — `fleet acp`를 통해 ACP 클라이언트(Zed, JetBrains, Neovim, Emacs)에서 통제된 fleet 턴을 구동할 수 있으며, Buzz와는 fleet 외부의 별도 어댑터인 [`fleet-buzz-bridge`](https://github.com/ElcanoTek/fleet-buzz-bridge)를 통해 연동됩니다([`docs/ACP.md`](../ACP.md)).
- **OpenAPI 3.1** — 오케스트레이터 HTTP API([`docs/openapi.yaml`](../openapi.yaml))는 라우터와 라우트 카탈로그에서 자동 생성되며 웹 앱의 타입도 이로부터 생성됩니다. 불일치(drift)가 발생하면 CI가 실패합니다([`docs/HTTP-CONTRACTS.md`](../HTTP-CONTRACTS.md)). 채팅 라우트는 [`docs/INPUT-QUEUE.md`](../INPUT-QUEUE.md)에 문서화되어 있습니다.

## 클라이언트 설정 번들: 이식 가능한 에이전트 IP

fleet에는 고객별 콘텐츠가 **전혀 포함되어 있지 않습니다**. 에이전트의 동작을 정의하는 모든 요소는 fleet의 데이터베이스나 바이너리 내부가 아니라 여러분이 직접 소유하는 **클라이언트 설정 번들** — 일반 git 저장소 또는 디렉터리(`FLEET_CLIENT_CONFIG_DIR`) — 에 저장됩니다.

- **`manifest.yaml`** — 브랜딩, 기본 모델 설정, MCP 카탈로그, 도구 정책, 샌드박스 설정 블록
- **`system_prompts/`**, **`personas/`**, **`protocols/`** — 기본 프롬프트, 에이전트 프로필, 플레이북
- **`skills/`** 및 **`plugins/`** — [Agent Skills 및 Agent Plugins](#표준)
- **`mcp/`** — 자체 MCP 커넥터(+ `requirements.txt`)
- **`sandbox/Containerfile`** — 도구 호출이 실행되는 정확한 컨테이너 이미지 정의

이 파일들에는 실제 비즈니스가 작동하는 방식이 담겨 있으므로 완전한 소유권을 갖는 것이 중요합니다. 버전 관리되고 개방형 프로토콜을 따르므로 설정을 그대로 옮길 수 있습니다 — 팀별로 포크하거나, 조직 간에 공유하거나, 다른 MCP 지원 플랫폼에 연결하세요. 규격: [`config/default/README.md`](../../config/default/README.md).

시작하는 방법은 세 가지입니다. **기본 상태로 실행**(저장소 내장 범용 번들 — 첫 체험에 적합), **공개 템플릿 포크**(단일 호스트용 [`example-config`](https://github.com/ElcanoTek/example-config), 클러스터용 [`example-kubernetes-config`](https://github.com/ElcanoTek/example-kubernetes-config) — 상하 관계가 아닌 병렬 템플릿), 또는 **자체 비공개 저장소 연결**(클론을 위해 호스트에 읽기 전용 fine-grained PAT 필요). `bootstrap --client-config <git-url[#sha-or-tag]|path>`로 설정할 수 있습니다. **프로덕션에서는 반드시 ref(커밋 SHA 또는 태그)를 고정하세요** — 번들은 호스트 측에서 서비스 ID로 실행되므로([`SECURITY.md`](../../SECURITY.md)), 번들 변경은 조용한 자동 pull이 아니라 운영자의 의도적인 작업이어야 합니다.

## 개발

```
make build      # ./... 컴파일 검사 및 ./fleet 바이너리 생성
make test       # 태그 지정 Go 테스트 스위트
make lint       # golangci-lint, ruff, 마이그레이션 + 워크플로/셸 린트
make ci-local   # 로컬에서 빠른 PR 게이트(Go + Web) 실행
```

전체 빌드/테스트 워크플로(Postgres 기반 Go 테스트 스위트, 웹 앱, Playwright E2E 스위트)와 디렉터리 구조는 [`AGENTS.md`](../../AGENTS.md)를, 클론부터 첫 턴 실행까지의 안내는 [`ONBOARDING.md`](../../ONBOARDING.md)를 참조하세요.

### 로컬에서 단일 작업 실행 (`fleet task run`)

`fleet task run`은 서버나 데이터베이스 없이 로컬에서 **단일 작업 YAML**을 끝까지 실행합니다. 프로덕션 스케줄러가 사용하는 **동일한 통제 런타임**(샌드박스 및 자격 증명 중개 포함)을 거치는 디버그 진입점이며, 별도의 실행 경로가 아닙니다.

```
fleet task run --log out.json path/to/task.yaml               # 통제 런타임으로 단일 작업 실행
scripts/run_workflow_live.sh docs/examples/local-task.yaml    # 또는: 샌드박스 이미지 빌드, 워크스페이스 격리, 로그 추적
```

작업 스키마는 [`docs/examples/local-task.yaml`](../examples/local-task.yaml)(예약 작업 생성 형식의 경량 미러)을 참조하세요.

## 배포

fleet은 **단일 수직 확장(vertically-scaled) 호스트** 위에서 **하나의** `fleet` 프로세스로 실행됩니다. 동일한 프로세스가 바이너리에 컴파일된 React SPA 웹 UI와 `/api/*` 라우트를 서빙하며, 채팅 및 오케스트레이터 백엔드를 프로세스 내에서 직접 호출합니다([ADR-0091](../adr/0091-go-serves-the-browser-tier.md)). Caddy가 앞단에서 TLS를 종단하고 공개 `/v1` API(및 `/api-info`, A2A 에이전트 카드, `/triggers/*`, `/webhooks/*`)를 해당 백엔드로 직접 라우팅합니다. 단일 호스트 설계는 의도된 구조입니다 — 장애 복구는 단일 소유자 DB 리스(lease)를 사용하고 워커 상한은 프로세스별 세마포어로 제어되므로, 복제본을 늘리는 대신 더 큰 호스트로 스케일업합니다.

새로운 Fedora 호스트에서는 한 줄로 설치할 수 있습니다. `main`을 `/opt/fleet/src`에 클론하고 대화형 부트스트랩(서비스, 웹 UI + TLS 도메인, OpenRouter 키, SSO 키, 관리자)을 실행합니다.

```sh
curl -fsSL https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh | sudo bash
```

무인 설치 시에는 부트스트랩 플래그를 그대로 전달합니다.

```sh
curl -fsSL https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh | sudo bash -s -- \
  --postgres=local --enable-web --domain fleet.example.com \
  --client-config https://github.com/ElcanoTek/example-config.git
```

자동화 환경에서는 다운로드 실패 시 단계가 확실히 실패하도록(빈 다운로드를 `bash`로 파이프하면 종료 코드 0을 반환함) 먼저 파일로 내려받고, TTY를 할당하는 러너가 프롬프트 대기 상태에 빠지지 않도록 `/dev/null`을 표준 입력으로 연결하세요.

```sh
curl -fsSLo /tmp/fleet-install.sh https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh \
  && sudo bash /tmp/fleet-install.sh --postgres=local --enable-service --client-config <bundle> </dev/null
```

이후에는 `fleet status`, `sudo fleet doctor`, `sudo fleet update`로 관리합니다(체크아웃과 설치된 바이너리는 root 소유입니다). 설계 노트: [`docs/INSTALLER.md`](../INSTALLER.md).

**→ 전체 배포 가이드** — 호스트 사이징, 원커맨드 웹 + Caddy/TLS 스택, 환경 변수 파일 및 모든 옵션: **[`docs/DEPLOYMENT.md`](../DEPLOYMENT.md)**.

**Kubernetes 환경이신가요?** fleet은 일급(first-class) 클러스터 배포 경로도 제공합니다([ADR-0049](../adr/0049-kubernetes-backend-split-control-plane.md)). 단일 레플리카 제어 평면을 위한 Helm 차트(`deploy/helm/fleet`)와 `FLEET_SANDBOX_BACKEND=kubernetes`를 통해 에이전트 샌드박스를 **임시 Pod**로 실행하는 구성입니다 — 동일한 루프, 동일한 보안 모델, 백엔드 전환 한 줄이면 됩니다. 자세한 내용은 **[`docs/DEPLOYMENT-KUBERNETES.md`](../DEPLOYMENT-KUBERNETES.md)**를 참조하세요.

## fleet 운영

운영 수명 주기는 단일 호스트 기준 **bootstrap → update → status**입니다. 서버는 `fleet serve`로 실행되며, 나머지 모든 명령은 멱등(idempotent) 운영 CLI입니다(`scripts/` 아래의 셸 스크립트를 `fleet` 하위 명령으로 래핑). 각 서비스는 시작 시 자동으로 마이그레이션을 수행합니다.

| 명령 | 역할 |
|---|---|
| `fleet bootstrap` | 호스트 프로비저닝(Postgres, 서명된 릴리스 바이너리, systemd, 선택적 웹 + TLS) — Go나 Node 불필요 |
| `fleet update` | 최신 서명 릴리스 설치: 검증, 원자적 교체, 재시작, 헬스 게이트, 실패 시 자동 롤백 |
| `fleet release rollback` | 이전 바이너리(`fleet.prev`)로 복원, 재시작, 헬스 게이트 확인 |
| `fleet status` / `fleet diagnose` | 빠른 상태 보고서 / 민감 정보가 마스킹된 지원 번들 |
| `fleet doctor` | 호스트 수준 드리프트 진단 **및 복구**(패키지, podman 사전 요구사항, 유닛 드리프트; 설정 → 관리자 → 시스템 점검에서도 읽기 전용으로 확인 가능) |
| `fleet restart` · `stop` · `logs` | 서비스 수명 주기 제어 |
| `fleet chat [--email you@org]` | 에이전트용 터미널 TUI(호스트 내 토큰 자동 로드) |
| `fleet backup` / `fleet restore` | 재해 복구([`docs/BACKUP_RESTORE.md`](../BACKUP_RESTORE.md)) |
| `fleet timers install` | 기존 호스트에 일일 백업/유지보수 systemd 타이머 설치 및 활성화([`docs/TIMERS.md`](../TIMERS.md)) |
| `fleet version` | 빌드 식별자 — 날짜 기반 릴리스 + 리비전, 예: `2026.09.04.2 (a1b2c3d4e5f6)`([`docs/VERSIONING.md`](../VERSIONING.md)) |

**→ 전체 운영 런북** — 환경 변수 파일, 클라이언트 설정 체크아웃, 각 명령 상세, 프로세스 로그, 백업/복원: **[`docs/OPERATORS.md`](../OPERATORS.md)**.

## 문서

이 README가 매뉴얼이 아니라 안내서로 남을 수 있도록 심층 레퍼런스는 [`docs/`](../)에 정리되어 있습니다.

| 문서 | 다루는 내용 |
|---|---|
| [`docs/DEPLOYMENT.md`](../DEPLOYMENT.md) | 전체 배포 가이드 — 호스트 사이징, 원커맨드 웹 + Caddy/TLS 스택, 옵션 |
| [`docs/VERSIONING.md`](../VERSIONING.md) | 릴리스: 날짜 기반(`vYYYY.MM.DD.N`), `main`의 모든 그린 푸시마다 자동 태깅, 수동 버전 입력 불필요 |
| [`docs/DEPLOYMENT-KUBERNETES.md`](../DEPLOYMENT-KUBERNETES.md) | 일급 Kubernetes 경로 — Helm 차트, `kubernetes` 샌드박스 백엔드(임시 Pod 기반 에이전트 샌드박스), kind 실습 + 프로덕션 체크리스트 |
| [`docs/OPERATORS.md`](../OPERATORS.md) | 운영 런북 — 환경 변수 파일, 클라이언트 설정 체크아웃, 모든 수명 주기 명령 |
| [`docs/CONFIGURATION.md`](../CONFIGURATION.md) | 모든 환경 변수 — 타입, 기본값, 시크릿 여부 — 설정 레지스트리에서 자동 생성; `fleet config explain`으로 호스트 적용 값 확인 |
| [`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md) | 에이전트 런타임 메커니즘 — 턴별 샌드박스, 상한, 컴팩션, 검증기, 아티팩트 |
| [`docs/SANDBOX-RUNTIMES.md`](../SANDBOX-RUNTIMES.md) | 샌드박스 OCI 런타임 — `runc` / Kata / libkrun 격리 계층 |
| [`docs/BACKUP_RESTORE.md`](../BACKUP_RESTORE.md) | 재해 복구 — 양쪽 저장소의 백업 및 복원 |
| [`docs/WEBHOOK-SIGNING.md`](../WEBHOOK-SIGNING.md) · [`docs/TESTING.md`](../TESTING.md) | 웹훅 HMAC 서명 · 테스트 스위트 및 가짜 LLM 심(seam) |
| [`docs/SCANNING.md`](../SCANNING.md) | 보안 스캐닝 스택 — 각 스캐너의 역할과 실제로 병합을 차단하는 기준 |
| [`docs/BUILDING-ON-FLEET.md`](../BUILDING-ON-FLEET.md) | 자동화 기반으로서의 HTTP API — 키 관리, 작업 실행, 구조화 출력 소비 |
| [`docs/MCP-CATALOG.md`](../MCP-CATALOG.md) | 커넥터 카탈로그 — Bundled 대 Third-party 신뢰 등급 |
| [`docs/README.md`](../README.md) | 전체 문서 색인 — 질문별로 정리된 모든 설계 노트, 런북, ADR |
| [`docs/adr/`](../adr/) | 아키텍처 결정 기록(ADR) — 타협할 수 없는 불변 조건의 *이유* |
| [`SECURITY.md`](../../SECURITY.md) · [`CONTRIBUTING.md`](../../CONTRIBUTING.md) | 취약점 제보 · 기여 워크플로 및 CI 게이트 |

## Elcano 제작 (상용 지원)

fleet은 **ElcanoTek**이 만듭니다. 이 저장소에 있는 모든 것이 MIT 라이선스의 완전한 플랫폼이며, 별도로 숨겨 둔 엔터프라이즈 에디션은 없습니다. **Elcano 인게이지먼트**가 더하는 가치는 이 플랫폼을 직접 만든 팀이 여러분의 스택 안에서 함께 일하는 것입니다.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../img/open-source-vs-elcano-dark.svg">
  <img alt="이 저장소의 모든 내용이 완전한 오픈소스 fleet 플랫폼이며, Elcano 인게이지먼트는 맞춤형 MCP 커넥터, 데이터 통합, 애드온 기능, 전진 배치 엔지니어링, 프로덕션급 워크플로 및 지원을 추가로 제공합니다" src="../img/open-source-vs-elcano-light.svg">
</picture>

- **전진 배치 엔지니어링(Forward-deployed engineering).** Elcano 엔지니어가 고객 팀에 합류해 구성원들이 이미 채팅에서 실행 중인 워크플로를 프로덕션 수준으로 고도화합니다 — 스케줄링, 모니터링, 예산 통제, 검증까지 완비.
- **맞춤형 MCP 커넥터 및 데이터 통합.** 실제 업무가 이루어지는 시스템에 맞춘 전용 커넥터를 구축하고, 자격 증명 중개를 적용하며, 배포 환경에 맞춰 지속적으로 유지보수합니다.
- **애드온 기능.** 이 저장소 밖에서 Elcano가 구축하고 운영하는 에이전트와 서비스 — 이메일 네이티브 에이전트, 모니터링 및 분석 도구, 기타 도메인 특화 구성 요소를 클라이언트 설정 번들에 패키징해 제공합니다.
- **배포, 지원 및 운영.** 고객 인프라 위에 fleet을 구축하고 안정적으로 유지합니다 — 업그레이드, 샌드박스 이미지, 모델 변경은 모두 배포 전 평가(eval) 게이트를 통과합니다.

상용 인게이지먼트가 오픈소스 저장소를 축소하지 않습니다. 고객별 작업은 각 고객의 설정 번들에 담기고, 플랫폼 개선 사항은 이 저장소에 공개적으로 반영됩니다.

[elcanotek.com](https://elcanotek.com) ·
[hello@elcanotek.com](mailto:hello@elcanotek.com)

## 기여하기

기여를 환영합니다 — 빌드/테스트 워크플로, 브랜치/PR 규칙, CI 게이트는 [`CONTRIBUTING.md`](../../CONTRIBUTING.md)를 참조하세요. [`CODE_OF_CONDUCT.md`](../../CODE_OF_CONDUCT.md)도 함께 읽어 주세요. 보안 문제를 비공개로 제보하려면 [`SECURITY.md`](../../SECURITY.md)를 참조하세요.

## 감사의 말

fleet은 뛰어난 오픈소스 프로젝트와 개방형 표준의 어깨 위에 서 있습니다. 이를 만들어 온 팀과 커뮤니티에 감사드립니다.

- **[Podman](https://github.com/containers/podman)** — 루트리스, 데몬리스 컨테이너 — 모델이 작성한 모든 `bash`, `run_python`, 파일 I/O 호출이 실행되는 기본 샌드박스 백엔드입니다.
- **[Kata Containers](https://katacontainers.io)** 및 **[libkrun](https://github.com/containers/libkrun)** — fleet의 선택적 하이퍼바이저 격리 계층을 뒷받침하는 OCI 런타임입니다. `sandbox.runtime`만 설정하면 동일한 Podman 호출 그대로 모든 샌드박스 컨테이너가 자체 게스트 커널을 가진 전용 KVM 마이크로 VM이 됩니다.
- **[Fedora](https://fedoraproject.org)** — `fedora-minimal`은 기본 샌드박스의 베이스 이미지이며, 이 용도에 가장 안전한 베이스라고 생각합니다. 의도적으로 작게 유지된 이미지(더 작은 공격 표면), 모든 배포판 중 손꼽히는 빠른 CVE 대응 파이프라인, 그리고 런타임 `pip` 대신 **서명된 Fedora RPM**으로 설치되는 전체 Python 데이터 스택 — 수천 개의 PyPI tarball이 아닌 감사된 단일 공급망입니다. fleet은 롤링 태그를 추적하므로 호스트에서 재빌드할 때마다 최신 패치가 반영되며, Grype 스캔으로 이 약속을 검증합니다.
- **[Model Context Protocol](https://modelcontextprotocol.io)**, **[Agent Skills](https://github.com/anthropics/skills)**, **[Agent Plugins](https://agent-plugins.org)** — 도구, 패키징된 기능, 그리고 이를 담는 이식 가능한 번들을 위한 개방형 표준입니다. fleet은 자격 증명 중개 카탈로그를 통해 MCP(stdio + HTTP)를 지원하며 클라이언트 설정 번들에서 스킬과 플러그인을 직접 로드합니다.
- **[A2A](https://a2a-protocol.org)** 및 **[ACP](https://agentclientprotocol.com)** — fleet이 다른 에이전트 및 사람들이 이미 사용 중인 클라이언트와 소통하기 위해 채택한 개방형 에이전트 간(agent-to-agent) 및 에이전트-클라이언트(agent-client) 명세입니다.
- **[Charmbracelet](https://github.com/charmbracelet)** — fleet은 처음부터 끝까지 Charm 스택에 크게 의존하고 있습니다. **[Fantasy](https://github.com/charmbracelet/fantasy)**는 멀티 프로바이더 에이전트 실행 루프의 기반이 되는 Go 프레임워크이며, `fleet chat` 터미널 클라이언트는 **[Bubble Tea](https://github.com/charmbracelet/bubbletea)**, **[Bubbles](https://github.com/charmbracelet/bubbles)**, **[Lip Gloss](https://github.com/charmbracelet/lipgloss)**, **[Glamour](https://github.com/charmbracelet/glamour)**로 구축되었습니다. 또한 README의 TUI 데모는 **[vhs](https://github.com/charmbracelet/vhs)**로 녹화하고 정적 스크린샷은 **[freeze](https://github.com/charmbracelet/freeze)**로 렌더링합니다.
- **[OpenRouter](https://openrouter.ai)** — fleet의 "원하는 어떤 모델이든, 작업에 맞는 최적의 모델로" 설계를 뒷받침하는 통합·프로바이더 독립형 모델 라우팅입니다.

## 라이선스

fleet은 [MIT 라이선스](../../LICENSE) 하에 배포됩니다.

웹 UI는 **Flag 디자인 시스템**의 파일을 벤더링해 포함합니다 — Copyright (c) 2026 ElcanoTek, Inc. — MIT 라이선스이며, 파일 목록과 해시는 [`flag.lock`](../../flag.lock)에 기재되어 있고 라이선스 전문은 [`web/src/app/FLAG-LICENSE`](../../web/src/app/FLAG-LICENSE)로 함께 제공됩니다. 폰트는 각각의 라이선스(Nebula Sans: SIL OFL 1.1; Hack: MIT + Bitstream Vera)를 유지하며 `web/src/app/fonts/` 아래의 폰트 파일과 함께 배포됩니다.

아이콘: Flag의 `core-icons.svg`에 포함된 일부 글리프는 Lucide(https://lucide.dev, ISC 라이선스)를 참고해 제작되었으며, 전체 고지문은 벤더링된 스프라이트(`web/public/icons/core-icons.svg`) 상단에 유지되어 있습니다.
