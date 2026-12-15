# shellcheck shell=bash
# scripts/lib/pgprovision.sh — the local Postgres role + database bootstrap
# provisions, without ever printing its password.
#
# Sourced (not executed), by bootstrap.sh and upgrade-from-release.sh.
#
# On an installed box the password is the live one, read back out of the env
# file's DSN, so neither the --dry-run plan nor a failed real run may show it:
# the plan is built with a placeholder, and psql's errors (which can quote the
# failing statement, "LINE 1: ALTER ROLE ... PASSWORD '...'") are shown with
# the password replaced by the same placeholder.

# Never traced, whoever sources this: `set -x` would print the password these functions take.
{ set +x; } 2>/dev/null

# fleet_split_dsn_password_vars (fleet_pg_dsn) lives in idle.sh, the parser
# `fleet update` already reads DSNs with.
if ! declare -F fleet_split_dsn_password_vars >/dev/null; then
  # shellcheck source=idle.sh
  . "${BASH_SOURCE[0]%/*}/idle.sh"
fi

# What the plan and a redacted psql error show in place of the password.
FLEET_DB_PW_PLACEHOLDER='<db password>'

# fleet_role_db_sql USER PASSWORD DB — the SQL that provisions one role and
# database: CREATE ROLE if missing, ALTER it to PASSWORD, CREATE DATABASE if
# missing. Called with the real password to provision, and with a placeholder
# for the plan.
#
# It checks what it quotes itself rather than trusting every caller to: the
# names go unquoted into the SQL, so each must be a lower-case plain
# identifier, and a single quote in PASSWORD would end its literal early
# (and psql's error would then quote the rest of the password as a token
# the redaction cannot recognise). Either refuses with status 1 and no SQL.
fleet_role_db_sql() {
  local LC_ALL=C ident='^[a-z_][a-z0-9_]*$'
  if [[ ! "$1" =~ $ident || ! "$3" =~ $ident ]]; then
    printf '%s\n' "fleet_role_db_sql: the role and database must be lower-case plain identifiers ([a-z_][a-z0-9_]*)" >&2
    return 1
  fi
  if [[ "$2" == *"'"* ]]; then
    printf '%s\n' "fleet_role_db_sql: the password contains a single quote, which its SQL literal cannot carry" >&2
    return 1
  fi
  cat <<SQL
SELECT 'CREATE ROLE ${1} LOGIN PASSWORD ''${2}'''
 WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname='${1}')\gexec
ALTER ROLE ${1} WITH LOGIN PASSWORD '${2}';
SELECT 'CREATE DATABASE ${3} OWNER ${1}'
 WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname='${3}')\gexec
SQL
}

# fleet_dsn_role_db DSN — print "ROLE DATABASE" from a postgres:// URL DSN
# whose user and database are lower-case plain identifiers (safe to quote
# into SQL); return 1 for anything else.
#
# #2055 review round 6: pgx (like libpq) lets a query parameter override the
# URL's role and database, the last occurrence winning, and reads no "#"
# fragment (it is part of the name). A DSN with a user, dbname, database or
# service query parameter, or a "#", is refused rather than read two ways;
# the userinfo ends at the first "@" before any "/", as in pgx.
fleet_dsn_role_db() {
  local LC_ALL=C re='^postgres(ql)?://([a-z_][a-z0-9_]*)(:[^@/]*)?@[^/?#@]*/([a-z_][a-z0-9_]*)(\?[^#]*)?$' q p k
  [[ "$1" =~ $re ]] || return 1
  local role="${BASH_REMATCH[2]}" db="${BASH_REMATCH[4]}"
  q="${BASH_REMATCH[5]#\?}"
  local -a pairs=()
  [[ -n "$q" ]] && IFS='&' read -r -a pairs <<< "$q"
  for p in "${pairs[@]}"; do
    k="${p%%=*}"
    printf -v k '%b' "${k//%/\\x}"
    case "$k" in user|dbname|database|service) return 1 ;; esac
  done
  printf '%s %s\n' "$role" "$db"
}

# fleet_dsn_is_local_default DSN — true when a postgres:// URL DSN names the
# local cluster bootstrap provisions: loopback or the default socket, port
# 5432 (or none), no host/port query override.
#
# Parsed, not globbed: the authority's port must be absent or exactly 5432,
# and so must every port query parameter once percent-decoded (5432 only —
# not 54321, not 5432x); any host or hostaddr query parameter refuses.
fleet_dsn_is_local_default() {
  local LC_ALL=C dsn="$1" rest auth hostport host port query p k v
  case "$dsn" in
    postgres://*|postgresql://*) rest="${dsn#*://}" ;;
    *) return 1 ;;
  esac
  # pgx reads no "#" fragment, and ends the userinfo at the FIRST "@": a
  # "#", a second "@" or a host list is not a DSN this answers for.
  [[ "$rest" != *"#"* ]] || return 1
  query=""
  [[ "$rest" == *"?"* ]] && query="${rest#*\?}"
  rest="${rest%%\?*}"
  [[ "$rest" == */* ]] || return 1
  auth="${rest%%/*}"
  hostport="${auth#*@}"
  [[ "$hostport" != *[@,]* ]] || return 1
  if [[ "$hostport" == \[* ]]; then
    host="${hostport%%\]*}]"
    port=""
    [[ "$hostport" == *\]:* ]] && port="${hostport##*\]:}"
    [[ "$hostport" == "$host" || "$hostport" == "$host:$port" ]] || return 1
  else
    host="${hostport%%:*}"
    port=""
    [[ "$hostport" == *:* ]] && port="${hostport#*:}"
  fi
  case "$host" in ""|127.0.0.1|localhost|"[::1]") ;; *) return 1 ;; esac
  [[ -z "$port" || "$port" == "5432" ]] || return 1
  local -a pairs=()
  [[ -n "$query" ]] && IFS='&' read -r -a pairs <<< "$query"
  for p in "${pairs[@]}"; do
    k="${p%%=*}"
    v=""
    [[ "$p" == *=* ]] && v="${p#*=}"
    v="${v//+/ }"
    printf -v v '%b' "${v//%/\\x}"
    case "$k" in
      host|hostaddr) return 1 ;;
      port) [[ "$v" == "5432" ]] || return 1 ;;
    esac
  done
  return 0
}

# fleet_external_db_sql ROLE DATABASE — the superuser SQL external mode runs
# with FLEET_DB_SUPERUSER_URL: create the database when missing, and grant
# the role CONNECT + CREATE on it, so it can create the chat, core and sched
# schemas even in a database the superuser owns. Names come from
# fleet_dsn_role_db, and are checked again here, where they are quoted.
fleet_external_db_sql() {
  local LC_ALL=C ident='^[a-z_][a-z0-9_]*$'
  if [[ ! "$1" =~ $ident || ! "$2" =~ $ident ]]; then
    printf '%s\n' "fleet_external_db_sql: the role and database must be lower-case plain identifiers ([a-z_][a-z0-9_]*)" >&2
    return 1
  fi
  cat <<SQL
SELECT 'CREATE DATABASE "${2}"'
 WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname='${2}')\gexec
GRANT CONNECT, CREATE ON DATABASE "${2}" TO "${1}";
SQL
}

# fleet_db_store_readiness DSN — can fleet's stores run in the database DSN
# names, as DSN's role? Returns
#   0  yes: each of the schemas chat, core and sched either does not exist and the
#      role has CREATE on the database (the store creates it on first
#      start), or exists and is OWNED by the role, as is every table,
#      sequence and view in it — the migrations ALTER and the stores write
#      them, which nothing short of ownership guarantees;
#   1  no: CREATE on the database is missing for a schema that does not exist;
#   2  no: the database's public schema holds a fleet store
#      (public.schema_migrations) — a database of the removed two-database
#      layout, which the stores refuse to run next to;
#   3  the check could not run (psql failed);
#   4  no: an existing store schema, or something in it, is owned by another
#      role; what was found (up to five "x is owned by y") is printed.
fleet_db_store_readiness() {
  local out legacy create owned sep=$'\x1f'
  out="$(fleet_pg_dsn psql "$1" -X -v ON_ERROR_STOP=1 -tAq -F "$sep" -c "SELECT
      EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace pn ON pn.oid = c.relnamespace
              WHERE pn.nspname = 'public' AND c.relname = 'schema_migrations' AND c.relkind IN ('r', 'p')),
      bool_and(n.oid IS NOT NULL OR has_database_privilege(current_database(), 'CREATE')),
      coalesce((SELECT string_agg(x, '; ') FROM (
        SELECT x FROM (
          SELECT format('schema %s is owned by %s', n2.nspname, pg_get_userbyid(n2.nspowner)) AS x
            FROM pg_catalog.pg_namespace n2
           WHERE n2.nspname IN ('chat', 'core', 'sched') AND pg_get_userbyid(n2.nspowner) <> current_user
          UNION ALL
          SELECT format('%s.%s is owned by %s', n3.nspname, c.relname, pg_get_userbyid(c.relowner))
            FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n3 ON n3.oid = c.relnamespace
           WHERE n3.nspname IN ('chat', 'core', 'sched') AND c.relkind IN ('r', 'p', 'S', 'v', 'm')
             AND pg_get_userbyid(c.relowner) <> current_user
        ) f ORDER BY x COLLATE \"C\" LIMIT 5) l), '')
    FROM (VALUES ('chat'), ('core'), ('sched')) AS s(name)
    LEFT JOIN pg_catalog.pg_namespace n ON n.nspname = s.name" 2>/dev/null)" || return 3
  IFS="$sep" read -r legacy create owned <<< "$out"
  [[ "$legacy" == "t" ]] && return 2
  if [[ -n "$owned" ]]; then
    printf '%s\n' "$owned"
    return 4
  fi
  case "$create" in
    t) return 0 ;;
    f) return 1 ;;
    *) return 3 ;;
  esac
}


# fleet_redact_db_password < TEXT — TEXT with every occurrence of the
# password in FLEET_REDACT_DB_PW replaced by FLEET_DB_PW_PLACEHOLDER. The
# password comes from the environment, never argv, and is matched literally,
# byte for byte (index/substr under LC_ALL=C, never a regex, so no character
# is special). A password with a line break cannot be matched line by line,
# so then nothing is shown but a notice.
fleet_redact_db_password() {
  if [[ "${FLEET_REDACT_DB_PW:-}" == *$'\n'* ]]; then
    printf '%s\n' "(psql's error output withheld: the database password contains a line break)"
    return 0
  fi
  LC_ALL=C awk -v ph="$FLEET_DB_PW_PLACEHOLDER" '
    function literal(s, find, rep,    out, i) {
      if (find == "") return s
      out = ""
      while ((i = index(s, find)) > 0) {
        out = out substr(s, 1, i - 1) rep
        s = substr(s, i + length(find))
      }
      return out s
    }
    BEGIN { pw = ENVIRON["FLEET_REDACT_DB_PW"] }
    { print literal($0, pw, ph) }
  '
}

# fleet_psql_provision PASSWORD < SQL — run the SQL as the postgres user,
# stopping at the first error, and return psql's status. Its stdout is
# discarded. Its stderr is captured in memory, never in a file (a temp file
# would outlive a SIGTERM or SIGKILL, which skip an EXIT trap), and on failure
# is shown on stderr through fleet_redact_db_password. VERBOSITY=terse
# already keeps libpq from quoting the statement; the redaction is what
# guarantees it.
fleet_psql_provision() {
  local err rc=0
  err="$(runuser -u postgres -- psql -v ON_ERROR_STOP=1 -v VERBOSITY=terse 2>&1 >/dev/null)" || rc=$?
  if (( rc != 0 )); then
    printf '%s\n' "$err" | FLEET_REDACT_DB_PW="$1" fleet_redact_db_password >&2 || true
  fi
  return "$rc"
}

# fleet_pg_dsn TOOL DSN [ARGS...] — run a libpq client (psql, pg_dump,
# pg_isready) against DSN without its password on the command line, and
# return the client's status. Its stdout and stdin pass straight through.
#
# A command line is world-readable (/proc/PID/cmdline, ps) for as long as the
# process runs, so the DSN the client gets is the one with its password
# stripped (fleet_split_dsn_password_vars: a URL's userinfo password and every
# ?password= parameter, or a key=value password token), and the password
# goes to the client alone as PGPASSWORD, in its environment, which only its
# owner and root can read. No temp file: a PGPASSFILE would outlive a SIGTERM
# or SIGKILL, which skip an EXIT trap. A DSN carrying no password leaves the
# client's environment as the caller's (its PGPASSWORD or ~/.pgpass apply,
# as before).
#
# The client's stderr is captured in memory and shown on stderr through
# fleet_redact_db_password once it exits, so a password that reaches an
# error message anyway is shown as the placeholder.
#
# A DSN the parser cannot read without guessing (an sslpassword, or a
# malformed key=value string) is refused with status 2 and never run, rather
# than passed on the command line whole.
fleet_pg_dsn() {
  local tool="$1" dsn="$2" REPLY_PASS="" REPLY_REDACTED="" err rc=0
  shift 2
  fleet_split_dsn_password_vars "$dsn"
  if [[ -z "$REPLY_REDACTED" ]]; then
    printf '%s\n' "${tool}: refusing a connection string that cannot be split from its password (an sslpassword, or a malformed key=value DSN); use a postgres:// URL" >&2
    return 2
  fi
  {
    if [[ -n "$REPLY_PASS" ]]; then
      err="$(PGPASSWORD="$REPLY_PASS" "$tool" -d "$REPLY_REDACTED" "$@" 2>&1 >&3 3>&-)" || rc=$?
    else
      err="$("$tool" -d "$REPLY_REDACTED" "$@" 2>&1 >&3 3>&-)" || rc=$?
    fi
  } 3>&1
  if [[ -n "$err" ]]; then
    printf '%s\n' "$err" | FLEET_REDACT_DB_PW="$REPLY_PASS" fleet_redact_db_password >&2 || true
  fi
  return "$rc"
}
