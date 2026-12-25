#!/bin/sh
# Records the getting-started film and the page screenshots against throwaway AID instances.
# Usage: site/film/record.sh [vX.Y.Z]   (default: the version in the page's install command)
# Writes site/media/aid-getting-started.{mp4,jpg} and site/assets/*.png. Never touches an installed AID:
# it uses its own release bundle, state folder, home folder and ports 43150, 43160 and 4310.
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
film="$root/site/film"
work="$root/.agent-runtime/film"
version=${1:-$(grep -o 'version v[0-9][^<" ]*' "$root/site/index.html" | head -1 | cut -d' ' -f2)}
samples="$HOME/Developer"
bin="$work/bundle/bin"
state="$work/state"

mkdir -p "$work" && chmod 700 "$work"
for port in 43150 43160 4310; do
  if lsof -nP -iTCP:$port -sTCP:LISTEN >/dev/null 2>&1; then echo "port $port is in use; stop it first" >&2; exit 1; fi
done
if [ ! -x "$bin/aid" ] || [ "$(cat "$work/bundle.version" 2>/dev/null)" != "$version" ]; then
  rm -rf "$work/bundle"
  curl -fsSL https://raw.githubusercontent.com/jochenrieger/aid/main/scripts/install.sh | sh -s -- --version "$version" --download-only "$work/bundle"
  echo "$version" > "$work/bundle.version"
fi

# The walkthrough suggests ~/Developer first, so the sample projects go there for the take and are removed after it.
sh "$film/sample-projects.sh" "$samples" >/dev/null
rm -rf "$state" "$work/home"; mkdir -p "$state" "$work/home"; chmod 700 "$state" "$work/home"
pids=''
cleanup() {
  # The supervisor keeps running while it owns a server, so end the sample server first.
  pkill -f "http.server 4310 --bind 127.0.0.1" 2>/dev/null || true
  sleep 1
  for pid in $pids; do kill "$pid" 2>/dev/null || true; done
  # Stop both by their arguments too, and look again for a few seconds until they are gone.
  for _ in 1 2 3 4 5 6; do
    pkill -f "$bin/aid-control serve --state-dir $state" 2>/dev/null || true
    pkill -f "$bin/dashboard serve --port 43160" 2>/dev/null || true
    pgrep -f "$bin/(aid-control|dashboard) serve" >/dev/null 2>&1 || break
    sleep 1
  done
  [ -e "$samples/.aid-film-sample" ] && rm -rf "$samples"
}
trap cleanup EXIT INT TERM
# A separate HOME keeps Artifacts presets away from real agent folders.
HOME="$work/home" "$bin/dashboard" serve --port 43160 --state-dir "$state" --history off > "$work/dashboard.log" 2>&1 & pids="$pids $!"
sleep 3
HOME="$work/home" "$bin/aid-control" serve --state-dir "$state" > "$work/control.log" 2>&1 & pids="$pids $!"
sleep 3
signin() { HOME="$work/home" "$bin/aid" open --port 43160 --state-dir "$state" --no-open 2>&1 | grep -o 'http://127.0.0.1:43160/auth/bootstrap?code=[A-Za-z0-9_-]*'; }

node "$film/film.mjs" "$(signin)" "$work/bundle" "$work/out"
mkdir -p "$root/site/media"
cp "$work/out/aid-getting-started.mp4" "$root/site/media/"
ffmpeg -loglevel error -y -ss 2.5 -i "$work/out/aid-getting-started.mp4" -frames:v 1 -q:v 3 "$root/site/media/aid-getting-started.jpg"
node "$film/shots.mjs" "$(signin)" "$work/bundle"
echo "Done: site/media and site/assets"
