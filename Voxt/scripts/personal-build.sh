#!/usr/bin/env bash
# This fork's own Voxt.app for daily use (docs/personal-build.md):
# scripts/release.sh with the three things a personal build needs.
#
#   scripts/personal-build.sh      # → build/darwin-arm64/Voxt.app
#
# - The version is X.Y.Z-personal.DATE.COMMIT. Voxt looks for official
#   releases only when its version looks like one (checksReleases,
#   app/updates_github.go), so this build never offers to replace itself.
# - The Omni runtime comes from an official release whose runtime sources are
#   this branch's: building it needs the Metal toolchain. Without such a
#   release it is built here. build/personal/ keeps it for the next build.
# - The cue sounds come from the installed Voxt; they cannot be in this
#   public repository (scripts/sync-sounds.sh).
#
# It signs with VOXTNEW_SIGN_IDENTITY, else with the Mac's only Apple
# Development certificate, else ad hoc (also with VOXTNEW_SIGN_IDENTITY=-).
# At the end mygo.json and the helper's Info.plist are put back, and the
# sounds it copied are removed.
set -euo pipefail

case "${1:-}" in
  "") ;;
  -h | --help) sed -n '2,/^set -euo/{/^set -euo/d;p;}' "$0"; exit 0 ;;
  *) echo "personal-build.sh: unknown argument $1 (see --help)" >&2; exit 2 ;;
esac
cd "$(dirname "$0")/.."
command -v jq >/dev/null || { echo "personal-build.sh needs jq" >&2; exit 1; }
UPSTREAM=https://github.com/sgl-project/sglang-omni
OFFICIAL='=anchor apple generic and certificate leaf[subject.OU] = "RY2TQTYSKQ"'

identity="${VOXTNEW_SIGN_IDENTITY:-}"
if [[ -z "$identity" ]]; then
  found="$(security find-identity -v -p codesigning | sed -nE 's/^ *[0-9]+\) ([0-9A-F]{40}) "Apple Development: .*/\1/p' | sort -u)"
  if [[ "$found" == *$'\n'* ]]; then
    echo "several Apple Development certificates: set VOXTNEW_SIGN_IDENTITY to the SHA-1 of one (security find-identity -v -p codesigning)" >&2
    exit 2
  fi
  identity="$found"
elif [[ "$identity" == - ]]; then
  identity=""
fi

# sources REV: the runtime's sources and what build-omni.sh stages of them.
sources() {
  git rev-parse -q --verify "$1:sglang_omni_mlx/native" && git rev-parse -q --verify "$1:Voxt/scripts/build-omni.sh"
}
want="$(sources HEAD)"
# official_runtime DIR: DIR/omni from the newest release built from $want.
official_runtime() {
  local tag version tmp
  for tag in $(git for-each-ref --sort=-creatordate --format='%(refname:short)' 'refs/tags/voxt-v*'); do
    [[ "$(sources "$tag")" == "$want" ]] || continue
    version="${tag#voxt-v}"
    tmp="$(mktemp -d "$PWD/build/personal/download.XXXXXX")"
    echo "   downloading the runtime of Voxt $version"
    if curl -fsSL --retry 2 -o "$tmp/app.tar.gz" "$UPSTREAM/releases/download/$tag/voxt-$version-darwin-arm64.tar.gz" &&
      mkdir "$tmp/app" && tar -xzf "$tmp/app.tar.gz" -C "$tmp/app" &&
      codesign --verify --deep --strict -R "$OFFICIAL" "$tmp/app/Voxt.app" &&
      [[ "$(/usr/libexec/PlistBuddy -c 'Print :CFBundleShortVersionString' "$tmp/app/Voxt.app/Contents/Info.plist")" == "$version" ]]; then
      mkdir -p "$1"
      mv "$tmp/app/Voxt.app/Contents/Resources/omni" "$1/omni"
      rm -rf "$tmp"
      return 0
    fi
    rm -rf "$tmp"
    echo "   $tag cannot be used, trying an older one" >&2
  done
  return 1
}

echo "== Omni runtime"
mkdir -p build/personal
if [[ -n "$(git status --porcelain -- ../sglang_omni_mlx/native scripts/build-omni.sh)" ]]; then
  echo "   its sources have uncommitted changes: building it"
  runtime="$PWD/build/personal/uncommitted"
  scripts/build-omni.sh --out "$runtime/omni"
else
  runtime="$PWD/build/personal/$(git hash-object --stdin <<<"$want")"
  if [[ -x "$runtime/omni/bin/qwen3_asr_server" ]]; then
    echo "   kept from an earlier build"
  elif official_runtime "$runtime" ||
    { git fetch -q "$UPSTREAM.git" 'refs/tags/voxt-v*:refs/tags/voxt-v*' && official_runtime "$runtime"; }; then
    :
  elif xcrun metal --version >/dev/null 2>&1; then
    scripts/build-omni.sh --out "$runtime/omni"
  else
    echo "No official release has this branch's runtime sources, and building them needs Apple's Metal toolchain:" >&2
    echo "  xcodebuild -downloadComponent MetalToolchain" >&2
    exit 1
  fi
fi

plist=helper/Support/Info.plist
saved="$(mktemp -d)" copied_sounds=0
cp mygo.json "$saved/mygo.json"
cp "$plist" "$saved/Info.plist"
restore() {
  cp "$saved/mygo.json" mygo.json
  cp "$saved/Info.plist" "$plist"
  rm -rf "$saved"
  # Left here, the Go tests would play them.
  if ((copied_sounds)); then rm -rf resources/sounds; fi
}
trap restore EXIT
if [[ ! -e resources/sounds && -f /Applications/Voxt.app/Contents/Resources/sounds/catalog.json ]]; then
  copied_sounds=1
  cp -R /Applications/Voxt.app/Contents/Resources/sounds resources/sounds
fi
version="$(jq -r .version mygo.json)-personal.$(date +%Y%m%d).g$(git rev-parse --short=9 HEAD)"
jq --arg v "$version" '.version = $v' "$saved/mygo.json" >mygo.json
/usr/libexec/PlistBuddy -c "Set :CFBundleShortVersionString $version" "$plist"

VOXTNEW_SIGN_IDENTITY="$identity" scripts/release.sh --runtimes "$runtime"
echo "Voxt $version: $PWD/build/darwin-arm64/Voxt.app"
if [[ -z "$identity" ]]; then
  echo "signed ad hoc: macOS asks for every permission again after each new build (docs/personal-build.md)"
fi
