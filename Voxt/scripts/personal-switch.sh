#!/usr/bin/env bash
# Puts this fork's Voxt.app in place of the installed one, and back
# (docs/personal-build.md). Nothing is deleted: the app and the data that
# were in use are kept in a new folder of ~/Voxt Backups each time.
#
#   scripts/personal-switch.sh install [APP]           # default: build/darwin-arm64/Voxt.app
#   scripts/personal-switch.sh restore BACKUP          # the app of BACKUP, with today's data
#   scripts/personal-switch.sh restore BACKUP --data   # the app and the data of BACKUP
#
# It stops, with nothing changed, while Voxt runs. For tests: --installed APP
# (default /Applications/Voxt.app), --library DIR (default
# ~/Library/Application Support/VoxtNew) and --backups DIR.
set -euo pipefail

usage() { sed -n '2,/^set -euo/{/^set -euo/d;p;}' "$0"; }
die() { echo "personal-switch.sh: $1" >&2; exit 1; }

INSTALLED=/Applications/Voxt.app
LIBRARY="$HOME/Library/Application Support/VoxtNew"
BACKUPS="$HOME/Voxt Backups"
WITH_DATA=0 args=()
while (($#)); do
  case "$1" in
    --installed) INSTALLED="${2:?--installed needs an app}"; shift 2 ;;
    --library) LIBRARY="${2:?--library needs a folder}"; shift 2 ;;
    --backups) BACKUPS="${2:?--backups needs a folder}"; shift 2 ;;
    --data) WITH_DATA=1; shift ;;
    -h | --help) usage; exit 0 ;;
    -*) die "unknown argument $1 (see --help)" ;;
    *) args+=("$1"); shift ;;
  esac
done
command="${args[0]:-}"
case "$command" in
  install)
    ((WITH_DATA == 0)) || die "--data goes with restore"
    new_app="${args[1]:-$(cd "$(dirname "$0")/.." && pwd)/build/darwin-arm64/Voxt.app}" ;;
  restore) new_app="${args[1]:?restore needs a backup folder}/Voxt.app" ;;
  *) usage >&2; exit 2 ;;
esac
((${#args[@]} <= 2)) || die "too many arguments (see --help)"
new_data=""
if ((WITH_DATA)); then
  new_data="${args[1]}/VoxtNew"
  [[ -d "$new_data" ]] || die "no data in ${args[1]}"
fi

# running: an app at either place, or any program with the database open.
running() {
  local app processes
  processes="$(ps -axwwo command=)" || return 0
  for app in "$INSTALLED" "$new_app"; do
    if grep -qF "$app/Contents/" <<<"$processes"; then return 0; fi
  done
  if [[ -f "$LIBRARY/voxtnew.db" ]]; then
    command -v lsof >/dev/null || return 0
    [[ -z "$(lsof -t "$LIBRARY/voxtnew.db" 2>/dev/null)" ]] || return 0
  fi
  return 1
}
stop_if_running() { if running; then die "Voxt is running: quit it from its menu bar icon, then run this again. Nothing was changed"; fi; }

[[ -d "$new_app" ]] || die "no app at $new_app"
new_app="$(cd "$new_app" && pwd)"
codesign --verify --deep --strict "$new_app" 2>/dev/null || die "$new_app has no valid signature"
[[ -d "$INSTALLED" ]] || die "no app at $INSTALLED"
[[ "$new_app" != "$INSTALLED" ]] || die "$new_app is the installed app"
[[ -d "$LIBRARY" ]] || die "no data folder at $LIBRARY"
# Settings → Storage can move the data; this backup would then miss it.
if [[ -f "$LIBRARY/location.json" ]] && [[ -n "$(plutil -extract dir raw -o - "$LIBRARY/location.json" 2>/dev/null || true)" ]]; then
  die "the data was moved in Settings → Storage ($LIBRARY/location.json): back that folder up by hand"
fi
stop_if_running

mkdir -p "$BACKUPS"
# mv inside one volume is a rename: it never leaves half an app or folder.
for path in "$INSTALLED" "$LIBRARY"; do
  [[ "$(stat -f %d "$(dirname "$path")")" == "$(stat -f %d "$BACKUPS")" ]] || die "$BACKUPS and $path are on different volumes"
done
backup="$(mktemp -d "$BACKUPS/$(date +%Y-%m-%d-%H%M%S).XXXX")"
backup="$(cd "$backup" && pwd)"

# copy FROM TO: an APFS clone, which takes no space until a file changes. A
# socket that a crash left in the data cannot be copied; Voxt makes a new one.
copy() {
  cp -Rcp "$1" "$2"
  diff -rq --no-dereference -x '*.sock' "$1" "$2" >/dev/null || die "the copy of $1 in $2 differs"
}
staged="$(mktemp -d "$(dirname "$INSTALLED")/.voxt-switch.XXXXXX")"
staged_data="" app_moved=0 data_moved=0
# undo puts back what was moved when a step fails; it only deletes copies.
undo() {
  local status=$?
  if ((status != 0)); then
    if ((app_moved)); then
      if [[ -e "$INSTALLED" ]]; then mv "$INSTALLED" "$staged/unused.app"; fi
      mv "$backup/Voxt.app" "$INSTALLED"
    fi
    if ((data_moved)); then
      if [[ -e "$LIBRARY" ]]; then mv "$LIBRARY" "$staged_data/unused"; fi
      mv "$backup/VoxtNew" "$LIBRARY"
    fi
    echo "personal-switch.sh: stopped; the app and the data in use are the ones from before" >&2
  fi
  rm -rf "$staged" ${staged_data:+"$staged_data"}
}
trap undo EXIT
copy "$new_app" "$staged/Voxt.app"
echo "keeping the app and the data in use in $backup"
if ((WITH_DATA)); then
  staged_data="$(mktemp -d "$(dirname "$LIBRARY")/.voxt-switch.XXXXXX")"
  copy "$new_data" "$staged_data/VoxtNew"
else
  copy "$LIBRARY" "$backup/VoxtNew"
fi

stop_if_running
mv "$INSTALLED" "$backup/Voxt.app"
app_moved=1
if ((WITH_DATA)); then
  mv "$LIBRARY" "$backup/VoxtNew"
  data_moved=1
  mv "$staged_data/VoxtNew" "$LIBRARY"
fi
mv "$staged/Voxt.app" "$INSTALLED"

version() { /usr/libexec/PlistBuddy -c 'Print :CFBundleShortVersionString' "$1/Contents/Info.plist"; }
echo "installed Voxt $(version "$INSTALLED") (before: $(version "$backup/Voxt.app"))"
echo "to go back: scripts/personal-switch.sh restore '$backup'"
