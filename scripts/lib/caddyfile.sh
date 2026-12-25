# scripts/lib/caddyfile.sh — the ONE renderer of the fleet-managed Caddyfile.
#
# Sourced (not executed) by bootstrap.sh, update.sh and doctor.sh. It exists
# because the TLS front's layout used to live in three places — deploy/Caddyfile
# (the annotated reference), a printf in bootstrap.sh, and the operators' heads
# — and they drifted: the printf only knew the web tier, so every documented
# public API URL (/v1/…, /api-info, the A2A agent card, /triggers/…, /webhooks/…)
# reached the web tier instead of the Go backend and 404'd there. One renderer here,
# with deploy/Caddyfile kept byte-for-byte in lockstep by a test
# (internal/admincli TestCaddyfileRendererMatchesDeployReference), means a
# routing fix ships to every path at once and doctor/update can DETECT a box
# whose installed Caddyfile predates it.
#
# Contract (see docs/DEPLOYMENT.md "TLS" + ADR-0053):
#   * Everything defaults to the fleet web listener (:3000, FLEET_WEB_ADDR;
#     the binary serves the browser tier itself since ADR-0091) — the
#     browser's only entrypoint.
#   * The public HTTP API — the orchestrator's versioned /v1 surface plus the
#     unversioned-forever paths it fixes (/api-info, the A2A agent card, /a2a,
#     the /triggers/… inbound task triggers) — goes to the orchestrator
#     listener with the retired identity headers stripped
#     (X-Orchestrator-Server-Token / X-User-Email / X-User-Session-Epoch) as
#     defence in depth: since ADR-0108 no fleet listener honours them. API-key
#     (X-API-Key) auth is the public contract; nothing else is.
#   * The chat listener's signed inbound webhooks (/webhooks/…, GitHub/Slack
#     HMAC-authenticated) go to the chat listener, likewise stripped.
#
# Every function is pure shell (no caddy binary needed) so doctor's --check and
# the Go tests can run it anywhere — except caddyfile_is_package_default, which
# asks the package manager (rpm/dpkg) and sha256sum/md5sum, and answers "no"
# wherever they are absent.

# shellcheck shell=bash

# The marker bootstrap has always written as line 1. An existing Caddyfile
# WITHOUT it belongs to someone else (a legacy chat/moc install, a hand-written
# config) and is never overwritten without --force-caddy — with one exception,
# the caddy package's own untouched default (caddyfile_is_package_default),
# which bootstrap replaces with a copy kept beside it. Keep the text stable:
# it is how every already-provisioned box is recognised as fleet-managed.
CADDY_MARKER="# Managed by fleet (scripts/bootstrap.sh) — re-runs overwrite this file."

# The upstream defaults mirror the Go process (config.Load defaults Addr to
# 127.0.0.1:8080; orchestratorAddr() to 127.0.0.1:8000; FLEET_WEB_ADDR to
# 127.0.0.1:3000). Callers pass the env-file values when they differ.
CADDY_DEFAULT_WEB_ADDR="127.0.0.1:3000"
CADDY_DEFAULT_CHAT_ADDR="127.0.0.1:8080"
CADDY_DEFAULT_ORCH_ADDR="127.0.0.1:8000"

# The FLEET_TRUSTED_PROXIES value the fleet-managed front needs. Caddy dials
# every backend over loopback, so without it both Go listeners see 127.0.0.1
# as every client: per-client rate limits collapse into one shared bucket and
# FLEET_IP_ALLOWLIST/DENYLIST judge Caddy instead of the caller. Set, the
# backends read X-Forwarded-For — but only from these peers, walking the chain
# right-to-left past them (internal/httpmw), so a client that reaches a
# listener directly still cannot pick its own address. bootstrap writes it
# with the Caddyfile; doctor and update add it to a box whose fleet-managed
# Caddyfile predates that — all three only while both Go upstreams are
# loopback (caddy_upstreams_loopback). A value the operator set is never
# replaced.
CADDY_TRUSTED_PROXIES="127.0.0.1,::1"

# caddy_addr_is_loopback ADDR — true when the host of a host:port listener
# address ([v6]:port accepted) is 127.0.0.1, ::1 or localhost.
caddy_addr_is_loopback() {
  local a="$1" h
  case "$a" in
    \[*\]:*) h="${a%%]*}"; h="${h#[}" ;;
    *:*)     h="${a%:*}" ;;
    *)       h="$a" ;;
  esac
  [[ "$h" == "127.0.0.1" || "$h" == "::1" || "$h" == "localhost" ]]
}

# caddy_upstreams_loopback [CHAT_ADDR] [ORCH_ADDR] — true when both Go
# upstreams the fleet-managed Caddyfile proxies to are loopback, resolving
# empty arguments to the same defaults render_fleet_caddyfile uses (callers
# pass the env-file values verbatim, as they do to the renderer). Only then
# does Caddy connect from 127.0.0.1/::1, so only then is CADDY_TRUSTED_PROXIES
# the right value: with a listener moved to an interface address Caddy dials
# it from that interface, and the operator must name that address instead —
# nothing writes a guess.
caddy_upstreams_loopback() {
  local chat="${1:-$CADDY_DEFAULT_CHAT_ADDR}" orch="${2:-$CADDY_DEFAULT_ORCH_ADDR}"
  caddy_addr_is_loopback "$chat" && caddy_addr_is_loopback "$orch"
}

# caddy_trusted_proxies_state ENV_FILE — how ENV_FILE's FLEET_TRUSTED_PROXIES
# relates to CADDY_TRUSTED_PROXIES. Prints one word:
#   unset — no FLEET_TRUSTED_PROXIES= line at all (the gap to repair)
#   ok    — the same address set (order, spaces and quotes ignored)
#   other — anything else, including an explicit empty value: the
#           operator's choice, reported but never rewritten
# Read without sourcing the file (it holds secrets); last assignment wins, as
# systemd's EnvironmentFile= applies it. A missing or unreadable file is
# "unset" — callers decide whether there is a file to write.
caddy_trusted_proxies_state() {
  local f="$1" line val have want
  line="$(grep -E '^FLEET_TRUSTED_PROXIES=' "$f" 2>/dev/null | tail -n1 || true)"
  if [[ -z "$line" ]]; then
    printf 'unset\n'; return 0
  fi
  val="${line#FLEET_TRUSTED_PROXIES=}"
  val="$(printf '%s' "$val" | sed -e 's/^["'\'']//' -e 's/["'\'']$//')"
  have="$(printf '%s' "$val" | tr ',' '\n' | sed 's/[[:space:]]//g' | grep -v '^$' | sort -u | paste -sd, - || true)"
  want="$(printf '%s' "$CADDY_TRUSTED_PROXIES" | tr ',' '\n' | sort -u | paste -sd, -)"
  if [[ -n "$have" && "$have" == "$want" ]]; then
    printf 'ok\n'
  else
    printf 'other\n'
  fi
}

# caddyfile_is_managed [FILE] — true when FILE carries the fleet marker.
caddyfile_is_managed() {
  local f="${1:-/etc/caddy/Caddyfile}"
  [[ -s "$f" ]] && grep -qF "$CADDY_MARKER" "$f"
}

# caddyfile_is_package_default [FILE] — true when FILE is byte-for-byte the
# Caddyfile the OS's caddy package (by that name) installs (the stock `http:// { root *
# /usr/share/caddy; file_server }` welcome page) AND none of its `import`
# lines match a file, so replacing it drops no operator site. Fedora's
# package ships one, so on a fresh box `dnf install caddy` (which bootstrap
# runs) drops a file bootstrap then refused to overwrite as "someone else's
# config" (#1657). The package manager knows the digest it installed (rpm
# records one per file; dpkg records conffile md5s), so an unmodified default is
# recognised by that digest and nothing else — a file with even one operator
# edit still counts as foreign. Every edge fails toward "foreign" (the refusal):
# a path two packages own takes the first (head -n1); two installed versions of
# the package dump two rows and the first wins, so an upgraded-but-untouched
# file may read as foreign until the old version is removed; a digest of any
# length other than sha256's or md5's is not compared. Tests exercise the
# rpm and dpkg branches with stub binaries on PATH, never through an
# environment hook — this predicate decides whether root overwrites a file.
caddyfile_is_package_default() {
  local f="${1:-/etc/caddy/Caddyfile}" canon="/etc/caddy/Caddyfile" pkg="" digest=""
  [[ -s "$f" ]] || return 1
  # rpm's exit status is read directly, not through `| head`: for a file it
  # does not own, rpm prints "file … is not owned by any package" to stdout
  # and exits 1, and without pipefail head's 0 would take that sentence as
  # a package name and skip the dpkg branch on a Debian box with rpm installed.
  if command -v rpm >/dev/null 2>&1 && pkg="$(rpm -qf --qf '%{NAME}\n' "$canon" 2>/dev/null)" && pkg="${pkg%%$'\n'*}" && [[ -n "$pkg" ]]; then
    digest="$(rpm -q --dump "$pkg" 2>/dev/null | awk -v p="$canon" '$1==p {print $4; exit}')"
  elif command -v dpkg-query >/dev/null 2>&1 && pkg="$(dpkg -S "$canon" 2>/dev/null | head -n1 | cut -d: -f1)" && [[ -n "$pkg" ]]; then
    digest="$(dpkg-query -W -f='${Conffiles}\n' "$pkg" 2>/dev/null | awk -v p="$canon" '$1==p {print $2; exit}')"
  fi
  [[ -n "$digest" ]] || return 1
  # Only the caddy package's own file qualifies. A site-specific config
  # package that owns /etc/caddy/Caddyfile also has a recorded digest, and
  # its untouched file is exactly the operator config this guard protects.
  [[ "$pkg" == "caddy" ]] || return 1
  local have
  case "${#digest}" in
    64) have="$(sha256sum "$f" | awk '{print $1}')" ;;
    32) have="$(md5sum "$f" | awk '{print $1}')" ;;
    *)  return 1 ;;
  esac
  [[ "$have" == "$digest" ]] || return 1
  # Untouched is not the same as serving nothing: Fedora's stock file ends in
  # `import Caddyfile.d/*.caddyfile`, and its own comment tells operators to
  # add sites as drop-ins there rather than edit the Caddyfile. fleet's
  # rendered file has no import, so replacing a default whose imports match
  # any file would silently take those sites down. Any import that resolves
  # to at least one file therefore makes the default foreign (the refusal,
  # with --force-caddy and its backup as the way through).
  # A relative import resolves against the importing file's directory, as
  # caddy resolves it (/etc/caddy for the real file).
  local dir line target
  dir="$(dirname "$f")"
  while IFS= read -r line; do
    target="${line#"${line%%[![:space:]]*}"}"
    target="${target#import}"
    target="${target#"${target%%[![:space:]]*}"}"
    target="${target%%[[:space:]]*}"
    [[ -n "$target" ]] || continue
    [[ "$target" == /* ]] || target="$dir/$target"
    if compgen -G "$target" >/dev/null 2>&1; then
      return 1
    fi
  done < <(grep -E '^[[:space:]]*import[[:space:]]+' "$f" 2>/dev/null || true)
  return 0
}

# caddyfile_is_foreign [FILE] — true when FILE exists, is non-empty, carries no
# fleet marker and is not the caddy package's untouched default: someone else's
# config, which bootstrap must not overwrite.
caddyfile_is_foreign() {
  local f="${1:-/etc/caddy/Caddyfile}"
  [[ -s "$f" ]] && ! grep -qF "$CADDY_MARKER" "$f" && ! caddyfile_is_package_default "$f"
}

# caddyfile_domain [FILE] — the site address of the fleet-managed block: the
# first top-level "<host> {" line that is not the bare global-options "{".
# Empty when none (a truncated or hand-emptied file).
caddyfile_domain() {
  local f="${1:-/etc/caddy/Caddyfile}"
  [[ -r "$f" ]] || return 0
  grep -E '^[^[:space:]#{][^[:space:]]*[[:space:]]*\{[[:space:]]*$' "$f" 2>/dev/null \
    | head -n1 | sed -E 's/[[:space:]]*\{[[:space:]]*$//' || true
}

# caddy_acme_email_valid VALUE — true when VALUE is shaped like an email
# address: local@domain, one @, a dot inside the domain, no whitespace. Not RFC
# 5322; it exists to stop a stray value ("email 8080") that Let's Encrypt
# answers with invalidContact, which fails every issuance AND renewal until the
# certificate expires. No contact at all is fine for ACME.
caddy_acme_email_valid() {
  [[ "$1" =~ ^[^[:space:]@]+@[^[:space:]@.]+(\.[^[:space:]@.]+)+$ ]]
}

# caddyfile_acme_email_raw [FILE] — the first `email` option's value exactly as
# written, valid or not, or empty. For reporting; re-renders use
# caddyfile_acme_email.
caddyfile_acme_email_raw() {
  local f="${1:-/etc/caddy/Caddyfile}"
  [[ -r "$f" ]] || return 0
  grep -E '^[[:space:]]*email[[:space:]]+' "$f" 2>/dev/null | head -n1 | awk '{print $2}' || true
}

# caddyfile_acme_email [FILE] — the `email` global option bootstrap writes from
# FLEET_ACME_EMAIL, or empty. Read back so a re-render keeps the operator's
# Let's Encrypt contact rather than silently dropping it. A value that is not
# an email address reads as empty, so a re-render drops it instead of copying
# it forward.
caddyfile_acme_email() {
  local email
  email="$(caddyfile_acme_email_raw "$@")"
  if caddy_acme_email_valid "$email"; then
    printf '%s\n' "$email"
  fi
}

# caddyfile_public_site [FILE] — "HOST PORT" of the first site block when Caddy
# gets a publicly trusted certificate for it, else empty: a plain-HTTP, bare
# port, IP or wildcard address, a name Caddy signs with its own CA (.localhost,
# .local, .internal, .home.arpa), and a file that selects the internal issuer
# all have no public certificate to watch.
caddyfile_public_site() {
  local f="${1:-/etc/caddy/Caddyfile}" site port=443
  [[ -r "$f" ]] || return 0
  if grep -qE '^[[:space:]]*(tls[[:space:]]+internal|issuer[[:space:]]+internal|local_certs)([[:space:]]|$)' "$f"; then
    return 0
  fi
  site="$(caddyfile_domain "$f")"
  [[ "$site" != http://* ]] || return 0
  site="${site#https://}"
  site="${site%%/*}"
  if [[ "$site" == *:* ]]; then
    port="${site##*:}"
    site="${site%:*}"
  fi
  site="${site,,}"
  [[ "$port" =~ ^[0-9]+$ && "$port" != "80" ]] || return 0
  [[ "$site" =~ ^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z][a-z0-9-]*$ ]] || return 0
  case "$site" in
    *.localhost|*.local|*.internal|*.home.arpa) return 0 ;;
  esac
  printf '%s %s\n' "$site" "$port"
}

# caddyfile_functional_body [FILE] — the file (or stdin when FILE is "-" or
# omitted) with comments and blank lines stripped, so a reworded header is
# never mistaken for drift. Same rule update.sh/doctor.sh apply to unit files.
caddyfile_functional_body() {
  local f="${1:--}"
  if [[ "$f" == "-" ]]; then
    grep -vE '^[[:space:]]*(#|$)' || true
  else
    grep -vE '^[[:space:]]*(#|$)' "$f" 2>/dev/null || true
  fi
}

# caddyfile_routes_api [FILE] — a cheap structural probe for the one regression
# this library was written to end: does FILE send the API to the orchestrator
# at all? True when a /v1 matcher and an orchestrator-port upstream are both
# present. Used for the ADVISORY on a foreign (operator-owned) Caddyfile, where
# a functional diff against our layout would be meaningless.
caddyfile_routes_api() {
  local f="${1:-/etc/caddy/Caddyfile}" orch="${2:-$CADDY_DEFAULT_ORCH_ADDR}"
  [[ -r "$f" ]] || return 1
  grep -qE '(^|[[:space:]])/v1(/\*)?([[:space:]]|$)' "$f" && grep -qF "$orch" "$f"
}

# caddy_web_upstream FLEET_WEB_ADDR — the address Caddy dials for the web
# listener, from the value fleet binds (ADR-0091): empty or "off"/"none"/
# "disabled"/"0" yields "" (the renderer's 127.0.0.1:3000 default); a
# wildcard bind (0.0.0.0:P, [::]:P, :P) is dialled on loopback; anything else
# is used as-is. Without it a migrated non-default bind (fleet-web.env's
# FLEET_WEB_HOST/PORT, now FLEET_WEB_ADDR) left Caddy proxying to :3000.
caddy_web_upstream() {
  local a="${1:-}"
  case "${a,,}" in
    ""|off|none|disabled|0) return 0 ;;
    0.0.0.0:*|"[::]:"*|:*) printf '127.0.0.1:%s' "${a##*:}" ;;
    *) printf '%s' "$a" ;;
  esac
}

# render_fleet_caddyfile DOMAIN [ACME_EMAIL] [CHAT_ADDR] [ORCH_ADDR] [WEB_ADDR]
# Print the complete fleet-managed Caddyfile (marker first) to stdout. An
# ACME_EMAIL that is not an email address is left out, with a warning. Keep the
# body in lockstep with deploy/Caddyfile — the test compares their functional
# bodies, so a change here without the matching reference edit fails CI.
render_fleet_caddyfile() {
  local domain="$1" email="${2:-}"
  local chat="${3:-$CADDY_DEFAULT_CHAT_ADDR}" orch="${4:-$CADDY_DEFAULT_ORCH_ADDR}" web="${5:-$CADDY_DEFAULT_WEB_ADDR}"
  [[ -n "$domain" ]] || { echo "render_fleet_caddyfile: DOMAIN is required" >&2; return 1; }
  chat="${chat:-$CADDY_DEFAULT_CHAT_ADDR}"; orch="${orch:-$CADDY_DEFAULT_ORCH_ADDR}"; web="${web:-$CADDY_DEFAULT_WEB_ADDR}"

  if [[ -n "$email" ]] && ! caddy_acme_email_valid "$email"; then
    echo "render_fleet_caddyfile: ignoring ACME email '${email}': not an email address" >&2
    email=""
  fi

  printf '%s\n' "$CADDY_MARKER"
  # Global options. HTTP/1.1 and HTTP/2 only: Caddy otherwise advertises
  # HTTP/3 (Alt-Svc h3) on UDP 443, which bootstrap's firewall (the https
  # service: TCP 443) never opens, so every browser tries QUIC, times out and
  # falls back on each fresh visit.
  printf '{\n'
  if [[ -n "$email" ]]; then
    printf '\temail %s\n' "$email"
  fi
  printf '\tservers {\n\t\tprotocols h1 h2\n\t}\n}\n\n'
  cat <<EOF
${domain} {
	encode zstd gzip

	# Security headers for the web pages, mirroring exactly what the
	# Go backends already set on their own responses (cmd/fleet/tls.go
	# securityHeadersMiddleware) so the whole origin carries one policy.
	# \`header\` replaces existing values, so proxied API responses that already
	# carry these are not duplicated.
	header {
		Strict-Transport-Security "max-age=63072000; includeSubDomains"
		X-Content-Type-Options "nosniff"
		X-Frame-Options "DENY"
	}

	# The public HTTP API → the orchestrator listener. /v1 is the versioned
	# surface (docs/api-versioning.md, docs/openapi.yaml); the bare paths are
	# the ones fleet fixes as unversioned-forever: version discovery, the A2A
	# agent card + JSON-RPC endpoint, and the inbound task triggers (webhook +
	# email). Nothing else on the orchestrator is exposed — its legacy bare
	# paths (/tasks, /keys, …) stay loopback-only behind the web tier's /api/*.
	#
	# The header_up deletions are defence in depth since ADR-0108: no fleet
	# listener reads an identity header or honours the retired service token
	# (identity rides the request context; a request still presenting the
	# token gets 401), so nothing behind them depends on the strip. They are
	# kept so the rendered layout, and every box's installed copy, stay
	# unchanged; removing them is harmless too. The public auth paths are
	# X-API-Key and the webhook signatures (ADR-0053, superseded by ADR-0108).
	@fleet_api path /v1 /v1/* /api-info /.well-known/agent-card.json /a2a /a2a/* /triggers/*
	handle @fleet_api {
		reverse_proxy ${orch} {
			header_up -X-Orchestrator-Server-Token
			header_up -X-User-Email
			header_up -X-User-Session-Epoch
			# SSE task streams (/v1/tasks/{id}/stream, A2A streaming): no
			# response buffering, generous read timeout.
			flush_interval -1
			transport http {
				read_timeout 30m
			}
		}
	}

	# Signed inbound chat webhooks (docs/WEBHOOKS.md: GitHub/Slack HMAC) →
	# the chat listener. The same (now defence-in-depth) strip as above.
	@fleet_chat_webhooks path /webhooks/*
	handle @fleet_chat_webhooks {
		reverse_proxy ${chat} {
			header_up -X-Chat-Server-Token
			header_up -X-User-Email
			header_up -X-User-Session-Epoch
		}
	}

	# Everything else → the fleet web listener (FLEET_WEB_ADDR, ADR-0091): the
	# SPA's pages and assets, and its /api/* routes (which call the backends
	# in-process).
	handle {
		reverse_proxy ${web} {
			# SSE: stream tokens straight through, no response buffering, and a
			# generous read timeout so long agent turns don't get cut off.
			flush_interval -1
			transport http {
				read_timeout 30m
			}
		}
	}
}
EOF
}
