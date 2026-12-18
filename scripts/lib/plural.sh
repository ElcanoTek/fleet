# shellcheck shell=bash
# scripts/lib/plural.sh — words that agree with a count, so a script prints
# "1 commit" and "2 commits", never "1 commits" or a hedged "commit(s)"
# (QA #2102).
#
# Sourced, not executed. The shell twin of internal/plural: plural is its
# Count, plural_word its Word. scripts/check_hedged_plurals_test.go fails on a
# "(s)" hedge in a tracked shell script, Python file, Makefile or workflow.

# plural N ONE [OTHER] — N followed by the noun that agrees with it: ONE when
# N is 1, OTHER otherwise (ONE with an "s" added when OTHER is left out).
#   plural 1 commit             → 1 commit
#   plural 3 "dead link"        → 3 dead links
#   plural 0 entry entries      → 0 entries
plural() {
  printf '%s %s' "$1" "$(plural_word "$1" "$2" "${3:-${2}s}")"
}

# plural_word N ONE OTHER — ONE when N is 1, OTHER otherwise: the verb or
# noun elsewhere in a sentence that agrees with a count ("looks" / "look").
plural_word() {
  if [[ "$1" == 1 ]]; then
    printf '%s' "$2"
  else
    printf '%s' "$3"
  fi
}
