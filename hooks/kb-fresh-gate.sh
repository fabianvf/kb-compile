#!/bin/bash
# Block `git commit` while the KB is stale for the source being committed.
#
# The gate this replaces asked a question it could not answer: "were any files
# under docs/kb/ staged?" Staging an unrelated typo fix in any article
# satisfied that, and changing a subsystem without touching its article did
# not trip it. It measured activity, not agreement.
#
# `kb fresh` asks the real question — does any KB-owned file differ from the
# content its article was last checked against — and names the articles to
# re-read. This hook just surfaces that answer at the moment it matters.
#
# It never runs `kb compiled`. A hook that records the judgement makes the
# check pass always and assert nothing.
#
# ORDER MATTERS HERE. Every check below runs AFTER the config test, so that a
# repo which does not use kb-compile is never denied anything, and a repo
# which does is never waved through. The previous order tested for the tools
# after using them, so a machine without `jq` took the "not a commit" exit and
# reported success — the same silent no-op the config-path bug produced, in a
# second spelling.
#
# WHICH REPOSITORY IS JUDGED is the commit's, not the session's. This used to
# `cd "$CLAUDE_PROJECT_DIR"` and judge whatever was there, so a commit made from
# a git worktree (`cd $WT && git commit`, `git -C $WT commit`) was refused for
# staleness in a different checkout - another session's uncommitted edits, or a
# main checkout 60 commits behind - while the worktree being committed was
# clean. The target is now read from the command: the last `cd` before the
# commit, or `git -C`, resolved against the shell's working directory from the
# payload. Anything the parser cannot read falls back to judging BOTH the
# project directory and the shell's directory, so an unparseable command is
# gated harder, never waved through.
#
# `git -C <dir> commit` is a commit. The old substring test only matched
# `git commit`, so that spelling skipped the gate entirely - which is how
# agents learned to get past the worktree bug above.

set -euo pipefail

INPUT=$(cat)

PROJECT="${CLAUDE_PROJECT_DIR:-$PWD}"

has_config() {
  [ -f "$1/.kb/config.yaml" ] || [ -f "$1/.kb/config.yml" ] || [ -f "$1/.kb/config.json" ]
}

deny() {
  # Built with jq when jq is what we have, by hand when it is what we lack.
  if command -v jq >/dev/null 2>&1; then
    jq -Rn --arg r "$1" '{
      hookSpecificOutput: {
        hookEventName: "PreToolUse",
        permissionDecision: "deny",
        permissionDecisionReason: $r
      }
    }'
  else
    # The only caller in this branch passes a fixed single-line ASCII string
    # with no quote, backslash or newline, so this needs no escaping.
    printf '{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"%s"}}\n' "$1"
  fi
  exit 0
}

if ! command -v jq >/dev/null 2>&1; then
  # jq reads the command out of the payload, so without it this hook cannot
  # tell a commit from any other Bash call, or which repository it targets.
  # Matching the raw payload is a cruder test, and it is only used to decide
  # whether to report the broken install - never to let a commit through.
  has_config "$PROJECT" || exit 0
  [[ $INPUT == *git*commit* ]] || exit 0
  deny "This repo uses kb-compile, but jq is not on PATH and the commit gate needs it to read the tool payload. Install jq, or remove the hook. A gate that cannot run is not a commit that is safe to make."
fi

COMMAND=$(printf '%s' "$INPUT" | jq -r '.tool_input.command // empty')
SHELL_CWD=$(printf '%s' "$INPUT" | jq -r '.cwd // empty')
[ -n "$SHELL_CWD" ] || SHELL_CWD=$PROJECT

# Cheap exit for the overwhelming majority of Bash calls.
[[ $COMMAND == *git*commit* ]] || exit 0

abspath() { # abspath <path> <relative-to>
  case "$1" in
    /*) printf '%s\n' "$1" ;;
    "~"|"~/"*) printf '%s\n' "$HOME${1#\~}" ;;
    *) printf '%s\n' "$2/$1" ;;
  esac
}

# Targets are collected as "dir<TAB>waived" lines. waived is 1 only when
# KB_COMPILE_OK=1 is written on that commit's own command line: the hatch has
# to sit next to the command it affects, as arch-gates requires of a bypass,
# and the hook's own environment never carries a prefix the agent typed.
TARGETS=""
add_target() { TARGETS+="$1"$'\t'"$2"$'\n'; }

# Split on the shell's list operators. Quotes are not respected here, so a
# separator inside a quoted commit message splits a segment in two; that can
# only produce an extra segment, and an extra segment can only add targets.
#
# Heredoc BODIES are skipped, up to their terminator. A commit message passed
# as `git commit -F - <<'EOF'` is prose: an apostrophe in it would read as an
# unbalanced quote, and the word "commit" beside it would send that line down
# the unparseable path. Parsing resumes after the terminator, so a commit
# chained after the heredoc is still seen.
SEGMENTS=""
heredoc_end=""
while IFS= read -r line; do
  if [ -n "$heredoc_end" ]; then
    stripped=${line#"${line%%[![:space:]]*}"}
    [ "$stripped" = "$heredoc_end" ] && heredoc_end=""
    continue
  fi
  if [[ $line =~ \<\<-?[[:space:]]*[\'\"]?([A-Za-z_][A-Za-z0-9_]*) ]]; then
    heredoc_end=${BASH_REMATCH[1]}
  fi
  line=${line//&&/$'\n'}
  line=${line//||/$'\n'}
  SEGMENTS+=$(printf '%s' "$line" | tr ';|&' '\n')$'\n'
done <<<"$COMMAND"
cur=$SHELL_CWD
while IFS= read -r seg; do
  [[ $seg == *[![:space:]]* ]] || continue
  # xargs does the quote handling; on unbalanced quotes it fails, and the
  # segment is unreadable.
  if ! toks=$(printf '%s' "$seg" | xargs -n1 printf '%s\n' 2>/dev/null); then
    if [[ $seg == *commit* ]]; then
      add_target "$PROJECT" 0
      add_target "$cur" 0
    fi
    continue
  fi
  words=()
  while IFS= read -r w; do words+=("$w"); done <<<"$toks"
  i=0
  waived=0
  while [ $i -lt ${#words[@]} ] && [[ ${words[$i]} == [A-Za-z_]*=* ]]; do
    [ "${words[$i]}" = "KB_COMPILE_OK=1" ] && waived=1
    i=$((i + 1))
  done
  [ $i -lt ${#words[@]} ] || continue
  case "${words[$i]}" in
    cd|pushd)
      if [ $((i + 1)) -lt ${#words[@]} ]; then
        cur=$(abspath "${words[$((i + 1))]}" "$cur")
      else
        cur=$HOME
      fi
      ;;
    git)
      dir=$cur
      j=$((i + 1))
      while [ $j -lt ${#words[@]} ]; do
        case "${words[$j]}" in
          -C) j=$((j + 1)); dir=$(abspath "${words[$j]:-.}" "$dir") ;;
          -c|--git-dir|--work-tree|--namespace) j=$((j + 1)) ;;
          -*) ;;
          commit) add_target "$dir" "$waived"; break ;;
          *) break ;;
        esac
        j=$((j + 1))
      done
      ;;
  esac
done <<<"$SEGMENTS"

# The substring matched but nothing parsed as a commit: `git` behind a wrapper
# (`env git commit`, `command git commit`, a subshell), or `git commit` only
# inside a message. Judge the old way, and the shell's directory as well.
if [ -z "$TARGETS" ]; then
  # Exactly the old test, so this path denies no more than the old hook did.
  [[ $COMMAND == *"git commit"* ]] || exit 0
  add_target "$PROJECT" 0
  add_target "$SHELL_CWD" 0
fi

DENIALS=""
seen=" "
while IFS=$'\t' read -r dir waived; do
  [ -n "$dir" ] || continue
  # A directory that is not a repository has nothing to commit; git will say so.
  root=$(git -C "$dir" rev-parse --show-toplevel 2>/dev/null) || continue
  [[ $seen == *" $root "* ]] && continue
  seen+="$root "

  # No config means this repo does not use kb-compile. Not our business.
  #
  # All three of config.SearchPaths, not just one: the default is
  # `.kb/config.yaml` and that is what kb-init writes, so testing only for
  # `.kb/config.json` made this hook exit 0 without ever running `kb fresh` —
  # a gate that silently stops gating, in a repo that ships it as an example.
  has_config "$root" || continue

  # Past this line the repo demonstrably uses kb-compile, so a missing tool is
  # a broken installation rather than a reason to stand down.
  if ! command -v kb >/dev/null 2>&1; then
    # `kb install` records the build that wrote this hook, because whoever hits
    # this got the hook from a clone and has never heard of the project.
    version=$(cat "$root/.claude/hooks/kb-version" 2>/dev/null || true)
    install="Install it: https://github.com/fabianvf/kb-compile#installing"
    [ -z "$version" ] || install="Install the version this repo pinned: go install github.com/fabianvf/kb-compile/cmd/kb@$version (or a prebuilt binary: https://github.com/fabianvf/kb-compile#installing)"
    deny "$(printf '%s\n\n%s\n\n%s' \
      "This repo uses kb-compile, but \`kb\` is not on PATH, so the commit gate cannot run." \
      "$install" \
      "Removing this hook is the other option. Exiting quietly instead would make every commit here look gated when none of them are, which is the failure this tool exists to prevent.")"
  fi

  env_waive=()
  [ "$waived" = 1 ] && env_waive=(KB_COMPILE_OK=1)
  if OUT=$(cd "$root" && env ${env_waive[@]+"${env_waive[@]}"} kb fresh 2>&1); then
    # Passing, but `kb fresh` also reports production source git cannot see and
    # no article claims - the state where a whole new subsystem is about to be
    # committed outside the KB's view. Discarding that here wasted the one
    # moment it is most actionable.
    #
    # stderr, and never a deny. Plain stdout from a PreToolUse hook is NOT added
    # to the model's context (see arch-gates), so there is no way to hand this
    # to the agent from here and pretending otherwise would be worse than
    # silence. The human running the commit is the one who can `git add`, and
    # they see stderr. Blocking on it is wrong: nothing is stale, and a gate
    # that stops a correct commit over an advisory is one people disable.
    case "$OUT" in
      *"no article claims"*)
        printf '%s\n' "$OUT" | sed -n '/^Also:/,$p' >&2
        ;;
    esac
    continue
  fi
  label=""
  [ "$root" = "$(cd "$PROJECT" 2>/dev/null && pwd -P)" ] || label="In $root:"$'\n\n'
  DENIALS+="$label$OUT"$'\n\n'
done <<<"$TARGETS"

[ -z "$DENIALS" ] || deny "$(printf '%s\n\n%s' \
  "The knowledge base is stale for source in this commit." "${DENIALS%$'\n\n'}")"
exit 0
