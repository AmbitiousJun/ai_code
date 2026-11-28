#!/bin/bash
set -euo pipefail

root="$(cd "$(dirname "$0")" && pwd)"
build_dir="$root/.build"
app="$root/dist/X23Pro.app"
stage="$(mktemp -d "$root/.package.XXXXXX")"
trap 'rm -rf "$stage"' EXIT
stage_app="$stage/X23Pro.app"

mkdir -p "$build_dir/module-cache" "$stage_app/Contents/MacOS" "$root/dist"
export CLANG_MODULE_CACHE_PATH="$build_dir/module-cache"
export SWIFTPM_MODULECACHE_OVERRIDE="$build_dir/module-cache"

build_arch() {
    local triple="$1-apple-macosx13.0"
    local arguments=(--package-path "$root" --configuration release --triple "$triple" --manifest-cache none)
    if [[ "${X23PRO_SWIFTPM_DISABLE_SANDBOX:-0}" == 1 ]]; then
        arguments+=(--disable-sandbox)
    fi
    xcrun swift build "${arguments[@]}" --product X23Pro >&2
    xcrun swift build "${arguments[@]}" --show-bin-path
}

arm_dir="$(build_arch arm64)"
intel_dir="$(build_arch x86_64)"
xcrun lipo -create "$arm_dir/X23Pro" "$intel_dir/X23Pro" -output "$stage_app/Contents/MacOS/X23Pro"
cp "$root/Info.plist" "$stage_app/Contents/Info.plist"
codesign --force --sign - "$stage_app"
codesign --verify --strict "$stage_app"

if [[ -e "$app" ]]; then
    mv "$app" "$stage/previous.app"
fi
if ! mv "$stage_app" "$app"; then
    if [[ -e "$stage/previous.app" ]]; then
        mv "$stage/previous.app" "$app"
    fi
    exit 1
fi
echo "$app"
