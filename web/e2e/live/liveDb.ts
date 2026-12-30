import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import path from "node:path";

// The run's own database, for what a spec cannot see or do through the app:
// checking the row a flow must leave behind, and making a schedule due now
// instead of waiting for its slot. scripts/e2e-boot-server.sh writes the DSN.

const DSN_FILE = path.join(process.env.E2E_RUN_DIR ?? path.join(__dirname, "../../../.e2e-run"), "db.dsn");

/** Runs one statement and returns its rows, each a list of column texts.
 *  `params` are psql variables, quoted by psql: write :'name' in the SQL. */
export function dbRows(sql: string, params: Record<string, string> = {}): string[][] {
  const vars = Object.entries(params).flatMap(([k, v]) => ["-v", `${k}=${v}`]);
  // The SQL goes in on stdin: psql does not expand variables in -c.
  const out = execFileSync("psql", [readFileSync(DSN_FILE, "utf8"), "-v", "ON_ERROR_STOP=1", ...vars, "-qAt", "-F", "\t"], {
    input: sql,
    encoding: "utf8",
  });
  return out.split("\n").filter(Boolean).map((line) => line.split("\t"));
}
