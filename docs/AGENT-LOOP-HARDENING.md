# Agent loop recovery

The disclosure bridge keeps the advertised roster fixed. Search shows required
names and types on the first three matches. A missing argument returns the
target's schema within 4 KiB, dropping optional properties and then descriptions
as needed. An unusually large required list may still need tool_describe.

An exact native name uses the registered, wrapped tool. Nested tool_call is
refused. A unique underscore-delimited suffix can identify a deferred tool.
Critical, email and approval-gated targets require the exact name. Ambiguous
suffixes never dispatch. Discovery and corrections live in results, outside
the cached prompt prefix.

The run tracks matching failures per logical tool, ignoring volatile values.
The third adds guidance and the sixth blocks further attempts until another
tool succeeds or a new run begins. A different failure starts a new streak.
The bridge counts only its own corrections when no inner tool ran. Staging,
polls and timed rate limits do not accrue failures. Four identical calls in
twelve also trip the loop guard, alongside the existing consecutive and async
poll limits. Already admitted parallel calls can finish.

MCP results have a 64 KiB ceiling and a 12,000 estimated token budget, including
the envelope. ASCII letters and spaces cost a quarter token each, other bytes
one token each. This is a conservative estimate, independent of provider.
CSV and TSV with a header and JSON object arrays show row count, columns
(first object's keys for JSON), and two rows at each end. To bound parser
memory, inputs over 8 MiB, rows over 16 KiB, malformed tables and tables with
fewer than four rows use the regular head and tail preview. Existing artifact
staging, binary suppression and recovery rules still apply. The default
view_file page shares the 64 KiB budget including room for paging and metadata.
