#!/bin/bash
# tui.sh PROMPT STORY COMMAND...: opens an agent's terminal interface in tmux (a pseudo-terminal of the sandbox), types the
# prompt as a person would and waits for the story's end on the screen. Prints the screens.
prompt=$1 story=$2; shift 2
s=t$$ last=
export LANG=C.UTF-8
screen() { tmux capture-pane -p -t "$s" 2>/dev/null; }
show() { echo "--- $1"; screen | grep -v '^ *$'; }
settle() { # until the screen has not changed for two seconds; a spinner may keep it busy, so not for ever
  last=
  for _ in $(seq 30); do
    sleep 2; now=$(screen) || return 1
    [ -n "${now//[[:space:]]/}" ] && [ "$now" = "$last" ] && return 0
    last=$now
  done
}
tmux new-session -d -s "$s" -x 130 -y 45 "$(printf '%q ' "$@")" || exit 1
pid=$(tmux display-message -p -t "$s" '#{pane_pid}')
settle; show start
# dsh-tui shows its first screen before its harness runs, and opens a guide after that, which takes the keys.
quiet=0
for _ in $(seq 40); do
  now=$(screen)
  if grep -q 'Esc skip the guide' <<<"$now"; then tmux send-keys -t "$s" Escape; quiet=0
  elif grep -q 'Starting DSH' <<<"$now"; then quiet=0
  else quiet=$((quiet + 1)); fi
  [ "$quiet" -ge 3 ] && break
  sleep 2
done
tmux send-keys -t "$s" -l "$prompt"; sleep 1; tmux send-keys -t "$s" Enter
result=1
for _ in $(seq 90); do
  if screen | grep -q "STORY-OK $story"; then result=0; break; fi
  if screen | grep -q "STORY-FAILED $story"; then break; fi
  sleep 1
done
show end
tmux kill-session -t "$s" 2>/dev/null
# One writer at a time: the next turn may only start when the terminal's processes are gone.
for _ in $(seq 30); do pgrep -s "$pid" >/dev/null || break; sleep 1; done
if pgrep -a -s "$pid"; then echo "still running 30 s after the terminal was closed"; result=1; fi
exit $result
