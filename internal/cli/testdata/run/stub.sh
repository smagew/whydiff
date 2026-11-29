#!/bin/sh
# A stand-in for `claude -p` in the Go tests of `whydiff run` (internal/cli/run_test.go; the
# goldens in golden.json were first captured with it against scripts/run.mjs). Its mode is the
# first word of its own file name (good.sh → good); the runner calls it with claude's arguments.
# It checks the runner's contract, writes a map from $WHYDIFF_STUB_DIR and emits the event
# shapes claude -p does.
mode=$(basename "$0" .sh)
prompt=""; plugin=""; sj=""
while [ $# -gt 0 ]; do
  case "$1" in
    -p) prompt=$2; shift ;;
    --plugin-dir) plugin=1; plugin_dir=$2 ;;
    stream-json) sj=1 ;;
  esac
  shift
done
say() { printf '%s\n' "$1"; }
map() { mkdir -p .whydiff && cp "$WHYDIFF_STUB_DIR/$1" .whydiff/review-map.json; }
has() { case " $prompt " in *" $1 "*) return 0 ;; esac; return 1; }

case "$mode" in
  good)
    case "$prompt" in "/whydiff" | "/whydiff "*) ;; *) echo "bad prompt: $prompt" >&2; exit 3 ;; esac
    [ -n "$plugin" ] || { echo "no --plugin-dir" >&2; exit 4; }
    # The runner delivers the map itself; without 'headless' the skill serves it and claude -p
    # blocks on a server that never exits.
    has headless || { echo "prompt not headless: $prompt" >&2; exit 5; }
    [ -n "$sj" ] || { echo "no stream-json" >&2; exit 5; }
    map map.json
    say '{"t":1,"event":"run_start","meta":{}}' > .whydiff/timing.jsonl
    say '{"type":"system","subtype":"init"}'
    say 'not json at all'
    say '{"type":"assistant","message":{"content":[{"type":"text","text":"reading"},{"type":"tool_use","id":"u1","name":"Bash","input":{"command":"git   diff\n  --stat"}}]}}'
    say '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Task","input":{"subagent_type":"whydiff:classifier","description":"classify"}},{"type":"tool_use","id":"t2","name":"Task","input":{"subagent_type":"whydiff:diagrammer"}}]}}'
    say '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t2"}]}}'
    say '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1"},{"type":"tool_result","tool_use_id":"u1"}]}}'
    say '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"m1","name":"Bash","input":{"command":"node /p/scripts/merge.mjs --repo ."}},{"type":"tool_use","name":"Write","input":{"file_path":"/r/.whydiff/narrative.json"}},{"type":"tool_use","name":"Read","input":{}}]}}'
    say '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"m1"}]}}'
    say '{"type":"result","subtype":"success","result":"Built the map."}'
    ;;
  full)
    has full || { echo "prompt not full: $prompt" >&2; exit 7; }
    map map.json
    say '{"type":"result","subtype":"success","result":"full"}'
    ;;
  lang)
    has lang:de || { echo "prompt has no lang:de: $prompt" >&2; exit 8; }
    map map.json
    say '{"type":"result","subtype":"success","result":"lang"}'
    ;;
  sections)
    has sections:story,standards || { echo "prompt lacks sections: $prompt" >&2; exit 9; }
    map map.json
    say '{"type":"result","subtype":"success","result":"sections"}'
    ;;
  empty)
    say '{"type":"result","subtype":"success","result":"did nothing"}'
    ;;
  bad)
    map map-bad.json
    say '{"type":"result","subtype":"success","result":"wrong map"}'
    ;;
  fail)
    echo "bad things happened" >&2
    say '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"boom"}'
    exit 3
    ;;
  crash)
    echo "segfault" >&2
    exit 7
    ;;
  spy)
    : > "$WHYDIFF_STUB_DIR/claude-was-called"
    ;;
  binmerge)
    # The merge step in the form the migrated skill issues it.
    map map.json
    say '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"m1","name":"Bash","input":{"command":"\"/p/bin/whydiff\" merge --repo ."}}]}}'
    say '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"m1"}]}}'
    say '{"type":"result","subtype":"success","result":"ok"}'
    ;;
  agent)
    # Subagents as current Claude Code names the tool (Agent; older versions called it Task).
    map map.json
    say '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"a1","name":"Agent","input":{"subagent_type":"whydiff:classifier","description":"classify"}}]}}'
    say '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"a1"}]}}'
    say '{"type":"result","subtype":"success","result":"ok"}'
    ;;
  plugin)
    # Records which plugin the runner handed to claude.
    map map.json
    printf '%s' "$plugin_dir" > "$WHYDIFF_STUB_DIR/plugin-dir"
    say '{"type":"result","subtype":"success","result":"ok"}'
    ;;
  sleep)
    echo $$ > "$WHYDIFF_STUB_PIDFILE"
    say '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Task","input":{"subagent_type":"whydiff:classifier"}}]}}'
    sleep 30
    ;;
esac
